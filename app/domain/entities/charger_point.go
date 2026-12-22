package entities

import (
	"encoding/json"
	"errors"
	"math"
	"math/rand/v2"
	"sync"
	"time"

	"EV-Client-Simulator/utils"
)

// MeterQueueEntry represents a queued meter value snapshot
type MeterQueueEntry struct {
	MeterValue float64   `json:"meterValue"`
	Soc        int16     `json:"soc"`
	Timestamp  time.Time `json:"timestamp"`
}

// Charge engine timing. Variables so tests can shrink them.
var (
	// MeterResolution is how often the engine looks at a running charge.
	MeterResolution = time.Second
	// LegacyMeterPeriod is how often MeterStepWh is added when no power is set.
	LegacyMeterPeriod = 10 * time.Second
)

var (
	// ErrNoTransaction refuses an action that needs a running transaction.
	ErrNoTransaction = errors.New("no active transaction on this connector")
	// ErrTransactionActive refuses an action that would orphan a transaction.
	ErrTransactionActive = errors.New("a transaction is active on this connector")
)

// ChargerPoint represents an OCPP 1.6 connector with full state support.
//
// Every method is safe for concurrent use. Code running next to a charge must
// read the fields through Snapshot; the exported fields exist for JSON.
type ChargerPoint struct {
	ID                 int                  `json:"id"`
	Status             ConnectorStatus      `json:"status"`
	ErrorCode          ChargePointErrorCode `json:"errorCode"`
	ErrorInfo          string               `json:"errorInfo,omitempty"`
	VendorErrorCode    string               `json:"vendorErrorCode,omitempty"`
	CurrentTransaction int                  `json:"currentTransaction"`
	CurrentIdTag       string               `json:"currentIdTag,omitempty"`
	MeterValue         float64              `json:"meterValue"`
	Soc                int16                `json:"soc"`
	ReservationID      int                  `json:"reservationId,omitempty"`
	ReservationIdTag   string               `json:"reservationIdTag,omitempty"`
	ReservationExpiry  time.Time            `json:"reservationExpiry,omitempty"`
	CablePlugged       bool                 `json:"cablePlugged"`
	MeterQueue         []MeterQueueEntry    `json:"meterQueue,omitempty"`

	profile      ChargingProfile
	capacityKWh  func() float64
	onAutoPause  func()
	behavior     func() ChargingBehaviorSettings
	stalledUntil time.Time
	stopReason   string
	stopSent     bool
	// beforeFault is the status a fault interrupted.
	beforeFault ConnectorStatus
	// evGone is set while the car is unplugged in the middle of a transaction,
	// and locked while the connector keeps hold of its cable.
	evGone         bool
	locked         bool
	profileChanged chan struct{}
	session        uint64
	stop           chan struct{}
	meterQueueStop chan struct{}
	mu             *sync.Mutex
}

func NewChargerPoint(id int) *ChargerPoint {
	return &ChargerPoint{
		ID:             id,
		Status:         StatusAvailable,
		ErrorCode:      ErrorNoError,
		profileChanged: make(chan struct{}, 1),
		mu:             &sync.Mutex{},
	}
}

func (point *ChargerPoint) lock() func() {
	if point.mu == nil {
		return func() {}
	}
	point.mu.Lock()
	return point.mu.Unlock
}

// Snapshot returns a consistent, detached copy of the connector.
func (point *ChargerPoint) Snapshot() ChargerPoint {
	defer point.lock()()
	copied := *point
	copied.MeterQueue = append([]MeterQueueEntry(nil), point.MeterQueue...)
	copied.mu = nil
	copied.stop = nil
	copied.meterQueueStop = nil
	copied.profileChanged = nil
	copied.onAutoPause = nil
	copied.behavior = nil
	return copied
}

// MarshalJSON encodes a consistent snapshot.
func (point *ChargerPoint) MarshalJSON() ([]byte, error) {
	type plain ChargerPoint
	snapshot := point.Snapshot()
	return json.Marshal((*plain)(&snapshot))
}

// Session identifies the current charge run; it changes on every start and stop.
func (point *ChargerPoint) Session() uint64 {
	defer point.lock()()
	return point.session
}

// SetCapacityProvider sets where the battery size comes from when the charging
// profile does not override it.
func (point *ChargerPoint) SetCapacityProvider(provider func() float64) {
	defer point.lock()()
	point.capacityKWh = provider
}

// OnAutoPause registers the callback fired when the pause-at-SoC point is hit.
func (point *ChargerPoint) OnAutoPause(callback func()) {
	defer point.lock()()
	point.onAutoPause = callback
}

// SetBehaviorProvider sets where the charging behaviour settings come from.
func (point *ChargerPoint) SetBehaviorProvider(provider func() ChargingBehaviorSettings) {
	defer point.lock()()
	point.behavior = provider
}

// StallMeter freezes the meter register until the given time.
func (point *ChargerPoint) StallMeter(until time.Time) {
	defer point.lock()()
	point.stalledUntil = until
}

// StopReason is why the current run ended, when the charger has a reason to give.
func (point *ChargerPoint) StopReason() string {
	defer point.lock()()
	return point.stopReason
}

// PowerW is the power being delivered, known only when a power is configured.
func (point *ChargerPoint) PowerW() (float64, bool) {
	defer point.lock()()
	if point.profile.PowerKW == nil {
		return 0, false
	}
	if point.Status != StatusCharging || time.Now().Before(point.stalledUntil) {
		return 0, true
	}
	return *point.profile.PowerKW * 1000, true
}

// Profile returns the charging profile.
func (point *ChargerPoint) Profile() ChargingProfile {
	defer point.lock()()
	return point.profile
}

// SetProfile replaces the charging profile; it applies to a running charge.
func (point *ChargerPoint) SetProfile(profile ChargingProfile) {
	unlock := point.lock()
	point.profile = profile
	unlock()
	select {
	case point.profileChanged <- struct{}{}:
	default:
	}
}

// ProfileChanged signals that the profile was replaced.
func (point *ChargerPoint) ProfileChanged() <-chan struct{} {
	return point.profileChanged
}

func (point *ChargerPoint) SetStatus(status ConnectorStatus) error {
	defer point.lock()()
	point.setStatusLocked(status)
	return nil
}

func (point *ChargerPoint) setStatusLocked(status ConnectorStatus) {
	if status == StatusFaulted && point.Status != StatusFaulted {
		point.beforeFault = point.Status
	}
	point.Status = status

	if status == StatusAvailable {
		point.removeTransactionLocked()
		point.ErrorCode = ErrorNoError
		point.ErrorInfo = ""
		point.VendorErrorCode = ""
		point.evGone = false
		point.locked = false
		if !point.CablePlugged {
			// The battery left with the car.
			point.Soc = 0
		}
	}
}

// SetStatusString sets the status from a string value (for compatibility)
func (point *ChargerPoint) SetStatusString(status string) error {
	if !ConnectorStatus(status).Valid() {
		return errors.New("unknown connector status")
	}
	return point.SetStatus(ConnectorStatus(status))
}

// GetStatus returns the connector status.
func (point *ChargerPoint) GetStatus() ConnectorStatus {
	defer point.lock()()
	return point.Status
}

// GetStatusString returns the status as a string
func (point *ChargerPoint) GetStatusString() string {
	return string(point.GetStatus())
}

// Transaction returns the running transaction id, zero when idle.
func (point *ChargerPoint) Transaction() int {
	defer point.lock()()
	return point.CurrentTransaction
}

func (point *ChargerPoint) SetCurrentTransaction(transactionId int) error {
	defer point.lock()()
	return point.setTransactionLocked(transactionId)
}

func (point *ChargerPoint) setTransactionLocked(transactionId int) error {
	if point.CurrentTransaction != 0 {
		return errors.New("point already has current transaction")
	}

	point.CurrentTransaction = transactionId
	point.stopSent = false
	point.evGone = false
	return nil
}

func (point *ChargerPoint) RemoveCurrentTransaction() error {
	defer point.lock()()
	point.removeTransactionLocked()
	return nil
}

func (point *ChargerPoint) removeTransactionLocked() {
	point.CurrentTransaction = 0
	point.stopSent = false
	point.MeterValue = 0
	point.MeterQueue = nil
}

// EnqueueMeter snapshots the current meter value and SoC into the queue
func (point *ChargerPoint) EnqueueMeter() {
	defer point.lock()()
	point.MeterQueue = append(point.MeterQueue, MeterQueueEntry{
		MeterValue: point.MeterValue,
		Soc:        point.Soc,
		Timestamp:  time.Now(),
	})
	if len(point.MeterQueue) > maxMeterQueue {
		point.MeterQueue = point.MeterQueue[len(point.MeterQueue)-maxMeterQueue:]
	}
}

const maxMeterQueue = 1000

// DequeueMeter pops the first meter value from the queue
func (point *ChargerPoint) DequeueMeter() *MeterQueueEntry {
	defer point.lock()()
	if len(point.MeterQueue) == 0 {
		return nil
	}
	entry := point.MeterQueue[0]
	point.MeterQueue = point.MeterQueue[1:]
	return &entry
}

// GetMeterQueueSnapshot returns a copy of the meter queue
func (point *ChargerPoint) GetMeterQueueSnapshot() []MeterQueueEntry {
	defer point.lock()()
	result := make([]MeterQueueEntry, len(point.MeterQueue))
	copy(result, point.MeterQueue)
	return result
}

// FlushMeterQueue clears all entries from the meter queue and returns the count
func (point *ChargerPoint) FlushMeterQueue() int {
	defer point.lock()()
	count := len(point.MeterQueue)
	point.MeterQueue = nil
	return count
}

// StartMeterQueuing initializes the meter queue stop channel and returns it
func (point *ChargerPoint) StartMeterQueuing() <-chan struct{} {
	defer point.lock()()
	point.stopMeterQueueLocked()
	point.meterQueueStop = make(chan struct{})
	return point.meterQueueStop
}

// StopMeterQueue stops the meter queuing goroutine if running
func (point *ChargerPoint) StopMeterQueue() {
	defer point.lock()()
	point.stopMeterQueueLocked()
}

func (point *ChargerPoint) stopMeterQueueLocked() {
	if point.meterQueueStop != nil {
		close(point.meterQueueStop)
		point.meterQueueStop = nil
	}
}

func (point *ChargerPoint) StartRemoteTransaction() error {
	defer point.lock()()
	if point.Status != StatusAvailable && point.Status != StatusReserved {
		return errors.New("point is not available")
	}

	point.setStatusLocked(StatusPreparing)
	return nil
}

func (point *ChargerPoint) Authorize(idTag string) error {
	defer point.lock()()
	if point.Status == StatusAvailable || point.Status == StatusPreparing || point.Status == StatusReserved {
		point.CurrentIdTag = idTag
		return nil
	}

	return errors.New("point is not available or not preparing")
}

func (point *ChargerPoint) StartTransaction(transactionId int, txSettings TransactionSettings) error {
	defer point.lock()()
	if err := point.setTransactionLocked(transactionId); err != nil {
		return err
	}
	point.startChargingLocked(txSettings)
	return nil
}

// StartChargingWithSettings transitions from Preparing to Charging and starts meter increment.
// Expects SetCurrentTransaction to have been called already.
func (point *ChargerPoint) StartChargingWithSettings(txSettings TransactionSettings) error {
	defer point.lock()()
	if point.CurrentTransaction == 0 {
		return errors.New("no current transaction set")
	}
	point.startChargingLocked(txSettings)
	return nil
}

func (point *ChargerPoint) startChargingLocked(tx TransactionSettings) {
	// A new charge clears any reservation.
	point.ReservationID = 0
	point.ReservationIdTag = ""
	point.ReservationExpiry = time.Time{}

	faulted := point.Status == StatusFaulted
	point.setStatusLocked(StatusCharging)
	if point.evGone {
		point.Status = StatusSuspendedEV
	}
	if faulted {
		point.setStatusLocked(StatusFaulted)
	}
	point.stopReason = ""
	point.stopEngineLocked()
	point.session++
	point.stop = make(chan struct{})

	startSoc := tx.StartSOC
	if point.profile.StartSoc != nil {
		startSoc = *point.profile.StartSoc
	}
	point.Soc = clampSoc(float64(startSoc))

	engine := &chargeEngine{
		point:   point,
		tx:      tx,
		session: point.session,
		stop:    point.stop,
		// Without a configured power the battery "fills" at 10-11 kWh.
		legacyFullWh: 10000 + rand.Float64()*1000,
	}
	go engine.run()
}

// chargeEngine advances the meter of one charge run.
type chargeEngine struct {
	point        *ChargerPoint
	tx           TransactionSettings
	session      uint64
	stop         chan struct{}
	legacyFullWh float64

	accumulated    time.Duration
	targetReached  bool
	pauseTriggered bool
}

func (engine *chargeEngine) run() {
	resolution := MeterResolution
	ticker := time.NewTicker(resolution)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			paused, finished := engine.advance(resolution)
			if paused != nil {
				paused()
			}
			if finished {
				return
			}
		case <-engine.stop:
			return
		}
	}
}

// advance applies one tick. It returns the auto-pause callback to run outside
// the lock, and whether the engine is done.
func (engine *chargeEngine) advance(elapsed time.Duration) (func(), bool) {
	point := engine.point
	defer point.lock()()

	if point.session != engine.session {
		return nil, true
	}
	if point.Status == StatusSuspendedEV || point.Status == StatusSuspendedEVSE || point.Status == StatusFaulted {
		return nil, false
	}
	if time.Now().Before(point.stalledUntil) {
		return nil, false
	}

	profile := point.profile
	if profile.PowerKW != nil && *profile.PowerKW > 0 {
		added := *profile.PowerKW * 1000 * elapsed.Hours()
		point.MeterValue = utils.RoundFloat(point.MeterValue+added, 3)
	} else {
		engine.accumulated += elapsed
		period := LegacyMeterPeriod
		if point.behavior != nil {
			if seconds := point.behavior().MeterIncrementIntervalSec; seconds > 0 && seconds != 10 {
				period = time.Duration(seconds) * time.Second
			}
		}
		if engine.accumulated < period {
			return nil, false
		}
		engine.accumulated = 0
		point.MeterValue = utils.RoundFloat(point.MeterValue+engine.tx.MeterStepWh, 2)
	}

	startSoc := engine.tx.StartSOC
	if profile.StartSoc != nil {
		startSoc = *profile.StartSoc
	}
	point.Soc = clampSoc(float64(startSoc) + point.MeterValue/engine.fullWhLocked()*100)

	var paused func()
	if profile.PauseAtSoc != nil && !engine.pauseTriggered && int(point.Soc) >= *profile.PauseAtSoc {
		engine.pauseTriggered = true
		point.Status = StatusSuspendedEV
		paused = point.onAutoPause
	}

	target := engine.tx.FinalSOC
	if profile.TargetSoc != nil {
		target = *profile.TargetSoc
	}
	if target > 0 && int(point.Soc) >= target {
		if !engine.targetReached {
			engine.targetReached = true
			if engine.tx.FinalSOCBehavior == "SuspendedEV" {
				point.Status = StatusSuspendedEV
			}
			go point.finishAfter(time.Duration(engine.tx.StopDelaySec)*time.Second, engine.session, engine.stop)
		}
		return paused, false
	}
	if point.Soc >= 100 {
		point.finishLocked()
		return paused, true
	}
	return paused, false
}

// fullWhLocked is the energy that takes the battery from empty to full.
func (engine *chargeEngine) fullWhLocked() float64 {
	profile := engine.point.profile
	if profile.BatteryCapacityKWh != nil && *profile.BatteryCapacityKWh > 0 {
		return *profile.BatteryCapacityKWh * 1000
	}
	if profile.PowerKW == nil || *profile.PowerKW <= 0 {
		return engine.legacyFullWh
	}
	if engine.point.capacityKWh != nil {
		if capacity := engine.point.capacityKWh(); capacity > 0 {
			return capacity * 1000
		}
	}
	return DefaultBatteryCapacityKWh * 1000
}

// finishAfter stops the charge run after a delay, unless another run replaced it.
func (point *ChargerPoint) finishAfter(delay time.Duration, session uint64, stop <-chan struct{}) {
	select {
	case <-time.After(delay):
	case <-stop:
		return
	}
	defer point.lock()()
	if point.session == session {
		point.finishLocked()
	}
}

func (point *ChargerPoint) StopTransaction() error {
	defer point.lock()()
	if point.CurrentTransaction == 0 {
		return ErrNoTransaction
	}
	point.finishLocked()
	return nil
}

func (point *ChargerPoint) finishLocked() {
	point.setStatusLocked(StatusFinishing)
	point.stopEngineLocked()
}

func (point *ChargerPoint) stopEngineLocked() {
	if point.stop != nil {
		close(point.stop)
		point.stop = nil
	}
}

// Shutdown stops every goroutine owned by the connector.
func (point *ChargerPoint) Shutdown() {
	defer point.lock()()
	point.session++
	point.stopEngineLocked()
	point.stopMeterQueueLocked()
}

// SetFault sets a fault on the connector
func (point *ChargerPoint) SetFault(errorCode ChargePointErrorCode, info string, vendorCode string) error {
	defer point.lock()()
	point.setStatusLocked(StatusFaulted)
	point.ErrorCode = errorCode
	point.ErrorInfo = info
	point.VendorErrorCode = vendorCode
	return nil
}

// ClearFault clears the fault. An idle connector becomes Available; one with a
// transaction goes back to what the fault interrupted.
func (point *ChargerPoint) ClearFault() error {
	defer point.lock()()
	if point.Status != StatusFaulted {
		return errors.New("connector is not in faulted state")
	}

	restored := StatusAvailable
	if point.CurrentTransaction != 0 {
		switch point.beforeFault {
		case StatusPreparing, StatusCharging, StatusSuspendedEV, StatusSuspendedEVSE, StatusFinishing:
			restored = point.beforeFault
		default:
			restored = StatusFinishing
			if point.stop != nil {
				restored = StatusCharging
			}
		}
	}

	point.Status = restored
	point.ErrorCode = ErrorNoError
	point.ErrorInfo = ""
	point.VendorErrorCode = ""
	return nil
}

// SetReservation sets a reservation on the connector
func (point *ChargerPoint) SetReservation(reservationID int, idTag string, expiry time.Time) error {
	defer point.lock()()
	if point.Status != StatusAvailable {
		return errors.New("connector is not available for reservation")
	}

	point.Status = StatusReserved
	point.ReservationID = reservationID
	point.ReservationIdTag = idTag
	point.ReservationExpiry = expiry
	return nil
}

// CancelReservation cancels the current reservation
func (point *ChargerPoint) CancelReservation() error {
	defer point.lock()()
	if point.Status != StatusReserved {
		return errors.New("connector has no active reservation")
	}

	point.Status = StatusAvailable
	point.ReservationID = 0
	point.ReservationIdTag = ""
	point.ReservationExpiry = time.Time{}
	return nil
}

// MarkStopSent records that the CSMS was told the transaction ended.
func (point *ChargerPoint) MarkStopSent() {
	defer point.lock()()
	point.stopSent = true
}

// openTransactionLocked reports a transaction the CSMS still believes in.
func (point *ChargerPoint) openTransactionLocked() bool {
	return point.CurrentTransaction != 0 && !point.stopSent
}

// SetUnavailable sets the connector to unavailable
func (point *ChargerPoint) SetUnavailable() error {
	defer point.lock()()
	if point.openTransactionLocked() {
		return ErrTransactionActive
	}
	if point.Status == StatusCharging {
		return errors.New("cannot set unavailable while charging")
	}

	point.Status = StatusUnavailable
	return nil
}

// SetAvailable sets the connector back to available
func (point *ChargerPoint) SetAvailable() error {
	defer point.lock()()
	if point.openTransactionLocked() {
		return ErrTransactionActive
	}
	// Preparing without a transaction is only waiting, and may be given up.
	if point.Status == StatusCharging {
		return errors.New("cannot set available during active session")
	}

	point.setStatusLocked(StatusAvailable)
	return nil
}

// PlugCable simulates plugging in the cable. Bringing the car back to a
// transaction that was waiting for it resumes the charge.
func (point *ChargerPoint) PlugCable() error {
	defer point.lock()()
	returning := point.evGone && point.CurrentTransaction != 0 && point.Status == StatusSuspendedEV
	if point.CablePlugged && !returning {
		return errors.New("cable already plugged")
	}

	point.CablePlugged = true
	if returning {
		point.evGone = false
		point.locked = false
		point.Status = StatusCharging
	}
	return nil
}

// UnplugCable takes the cable out, whatever the charger is doing.
func (point *ChargerPoint) UnplugCable() error {
	defer point.lock()()
	if !point.CablePlugged {
		return errors.New("cable not plugged")
	}
	point.removeCableLocked()
	return nil
}

func (point *ChargerPoint) removeCableLocked() {
	point.CablePlugged = false
	wasLocked := point.locked
	point.locked = false
	if point.CurrentTransaction != 0 {
		return
	}
	// The battery belongs to the EV: once the car leaves, its state of charge
	// leaves with it. Without this reset the last session's SoC (often 100%)
	// lingers on the UI with no vehicle present.
	point.Soc = 0
	point.MeterValue = 0
	if wasLocked {
		point.setStatusLocked(StatusAvailable)
	}
}

// Unplug is the car's side pulling the cable. Under a transaction it follows
// the two OCPP keys: stop ends the transaction, otherwise it waits suspended;
// unlock lets go of the cable, otherwise the connector keeps it.
func (point *ChargerPoint) Unplug(stop, unlock bool) error {
	defer point.lock()()
	open := point.openTransactionLocked()
	switch {
	case !point.CablePlugged || (open && point.evGone):
		return errors.New("cable not plugged")
	case open && point.locked:
		return errors.New("cable is locked until the transaction ends")
	case !open || point.Status == StatusFinishing:
		point.removeCableLocked()
		return nil
	}

	point.evGone = true
	if unlock {
		point.CablePlugged = false
	} else {
		point.locked = true
	}
	if stop {
		point.stopReason = "EVDisconnected"
		point.finishLocked()
		return nil
	}
	if point.Status == StatusFaulted {
		point.beforeFault = StatusSuspendedEV
		return nil
	}
	point.Status = StatusSuspendedEV
	return nil
}

// EVDisconnected reports that the car left in the middle of a transaction.
func (point *ChargerPoint) EVDisconnected() bool {
	defer point.lock()()
	return point.evGone
}

// Locked reports a cable the connector has not let go of.
func (point *ChargerPoint) Locked() bool {
	defer point.lock()()
	return point.locked
}

// IsReservationExpired checks if the current reservation has expired
func (point *ChargerPoint) IsReservationExpired() bool {
	defer point.lock()()
	if point.Status != StatusReserved {
		return false
	}

	return time.Now().After(point.ReservationExpiry)
}

// CheckReservationIdTag checks if the idTag matches the reservation
func (point *ChargerPoint) CheckReservationIdTag(idTag string) bool {
	defer point.lock()()
	if point.Status != StatusReserved {
		return true // No reservation, any tag is ok
	}

	return point.ReservationIdTag == idTag
}

// SuspendEV suspends charging from EV side
func (point *ChargerPoint) SuspendEV() error {
	defer point.lock()()
	if point.Status != StatusCharging && point.Status != StatusSuspendedEVSE {
		return errors.New("not charging or suspended")
	}

	point.Status = StatusSuspendedEV
	return nil
}

// SuspendEVSE suspends charging from EVSE side
func (point *ChargerPoint) SuspendEVSE() error {
	defer point.lock()()
	if point.Status != StatusCharging && point.Status != StatusSuspendedEV {
		return errors.New("not charging or suspended")
	}

	point.Status = StatusSuspendedEVSE
	return nil
}

// ResumeCharging resumes charging from suspended state
func (point *ChargerPoint) ResumeCharging() error {
	defer point.lock()()
	if point.Status != StatusSuspendedEV && point.Status != StatusSuspendedEVSE {
		return errors.New("not in suspended state")
	}
	if point.evGone {
		return errors.New("the car is unplugged")
	}

	point.Status = StatusCharging
	return nil
}

func clampSoc(value float64) int16 {
	return int16(math.Max(0, math.Min(100, value)))
}
