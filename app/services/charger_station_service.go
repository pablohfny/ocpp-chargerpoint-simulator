package services

import (
	"EV-Client-Simulator/app/domain/entities"
	"EV-Client-Simulator/app/domain/factories"
	"fmt"
	"math"
	"math/rand/v2"
	"strconv"
	"strings"
	"sync"
	"time"
)

type ChargerStationService struct {
	station           *entities.ChargerStation
	messageChannel    chan entities.Message
	errorsChannel     chan error
	recentMessages    map[string]entities.Message
	mu                *sync.Mutex
	configService     *ConfigurationService
	simulationService *SimulationService
	bootStatus        string
	resetPending      bool
	done              chan struct{}
	closeOnce         sync.Once
}

func NewChargerStationSerice(station *entities.ChargerStation, messageChannel chan entities.Message, errorsChannel chan error) *ChargerStationService {
	service := &ChargerStationService{
		station:           station,
		done:              make(chan struct{}),
		messageChannel:    messageChannel,
		errorsChannel:     errorsChannel,
		mu:                &sync.Mutex{},
		recentMessages:    make(map[string]entities.Message),
		configService:     NewConfigurationService(),
		simulationService: NewSimulationService(),
	}

	service.configService.Override("NumberOfConnectors", strconv.Itoa(len(station.ChargerPoints)))
	for _, point := range station.ChargerPoints {
		point := point
		point.OnAutoPause(func() { service.sendStatus(point) })
		point.SetBehaviorProvider(service.simulationService.GetChargingBehavior)
	}

	return service
}

// Close stops every goroutine the service and its connectors own.
func (service *ChargerStationService) Close() {
	service.closeOnce.Do(func() {
		close(service.done)
		for _, point := range service.station.ChargerPoints {
			point.Shutdown()
		}
	})
}

// sleep waits unless the service is closed first.
func (service *ChargerStationService) sleep(d time.Duration) bool {
	select {
	case <-time.After(d):
		return true
	case <-service.done:
		return false
	}
}

func (service *ChargerStationService) reportError(err error) {
	select {
	case service.errorsChannel <- err:
	default:
		fmt.Printf("Charger %s: %v\n", service.station.ID, err)
	}
}

// GetConfigService returns the configuration service
func (service *ChargerStationService) GetConfigService() *ConfigurationService {
	return service.configService
}

// GetSimulationService returns the simulation service
func (service *ChargerStationService) GetSimulationService() *SimulationService {
	return service.simulationService
}

// GetStation returns the charger station
func (service *ChargerStationService) GetStation() *entities.ChargerStation {
	return service.station
}

// getMeterValueInterval returns the configured meter value sample interval
func (service *ChargerStationService) getMeterValueInterval() time.Duration {
	if key, exists := service.configService.GetKey("MeterValueSampleInterval"); exists {
		if interval, err := strconv.Atoi(key.Value); err == nil && interval > 0 {
			return time.Duration(interval) * time.Second
		}
	}
	return 5 * time.Second // default
}

// getHeartbeatInterval returns the configured heartbeat interval
func (service *ChargerStationService) getHeartbeatInterval() time.Duration {
	if key, exists := service.configService.GetKey("HeartbeatInterval"); exists {
		if interval, err := strconv.Atoi(key.Value); err == nil && interval > 0 {
			return time.Duration(interval) * time.Second
		}
	}
	return 30 * time.Second // default
}

func (service *ChargerStationService) ProcessCall(call entities.Message) {
	switch call.Action {
	case "RemoteStartTransaction":
		service.processStartRemoteTransactionCall(call)
	case "RemoteStopTransaction":
		service.processStopRemoteTransactionCall(call)
	case "GetConfiguration":
		service.processGetConfigurationCall(call)
	case "ChangeConfiguration":
		service.processChangeConfigurationCall(call)
	case "Reset":
		service.processResetCall(call)
	case "UnlockConnector":
		service.processUnlockConnectorCall(call)
	case "DataTransfer":
		service.processDataTransferCall(call)
	case "ClearCache":
		service.processClearCacheCall(call)
	case "TriggerMessage":
		service.processTriggerMessageCall(call)
	case "ReserveNow":
		service.processReserveNowCall(call)
	case "CancelReservation":
		service.processCancelReservationCall(call)
	default:
		service.sendCallError(call.ID, "NotImplemented", "action is not supported")
	}
}

func (service *ChargerStationService) ProcessResult(result entities.Message) {
	// recentMessages is written by sendMessage from other goroutines (meter
	// tickers, the Preparing->Charging transition), so every access must hold
	// the mutex. Without it Go's runtime aborts the whole process with a
	// "concurrent map read and map write" fatal error, which no recover() can
	// catch. The lock is released before dispatching, because the handlers
	// below call sendMessage and would deadlock on this non-reentrant mutex.
	call, ok := service.takeCall(result.ID)
	if !ok {
		return
	}

	switch call.Action {
	case "BootNotification":
		switch status, _ := result.Payload["status"].(string); status {
		case "Accepted", "Pending", "Rejected":
			service.setBootStatus(status)
		}
	case "Authorize":
		service.processAuthorizeResult(call, result)
	case "StartTransaction":
		service.processStartTransactionResult(call, result)
	}
}

// CallFailed forgets a call that will never be answered (timeout, CALLERROR or
// a dropped connection).
func (service *ChargerStationService) CallFailed(call entities.Message) {
	service.takeCall(call.ID)
}

func (service *ChargerStationService) takeCall(id string) (entities.Message, bool) {
	service.mu.Lock()
	defer service.mu.Unlock()
	call, ok := service.recentMessages[id]
	if ok {
		delete(service.recentMessages, id)
	}
	return call, ok
}

func (service *ChargerStationService) remember(call entities.Message) {
	service.mu.Lock()
	defer service.mu.Unlock()
	service.recentMessages[call.ID] = call
}

// BootStatus is the status of the last BootNotification.conf, empty before it.
func (service *ChargerStationService) BootStatus() string {
	service.mu.Lock()
	defer service.mu.Unlock()
	return service.bootStatus
}

func (service *ChargerStationService) setBootStatus(status string) {
	service.mu.Lock()
	defer service.mu.Unlock()
	service.bootStatus = status
}

func (service *ChargerStationService) sendCallError(id, code, description string) {
	service.sendMessage(entities.Message{
		Type:             entities.MessageTypeCallError,
		ID:               id,
		ErrorCode:        code,
		ErrorDescription: description,
	})
}

// intField reads a required integer. The second result is false after a
// CALLERROR has already been sent.
func (service *ChargerStationService) intField(call entities.Message, name string) (int, bool) {
	raw, present := call.Payload[name]
	if !present {
		service.sendCallError(call.ID, "ProtocolError", name+" is required")
		return 0, false
	}
	value, ok := raw.(float64)
	if !ok || value != math.Trunc(value) || math.Abs(value) > math.MaxInt32 {
		service.sendCallError(call.ID, "TypeConstraintViolation", name+" must be an integer")
		return 0, false
	}
	return int(value), true
}

// stringField reads a required string of at most limit characters, like intField.
func (service *ChargerStationService) stringField(call entities.Message, name string, limit int) (string, bool) {
	raw, present := call.Payload[name]
	if !present {
		service.sendCallError(call.ID, "ProtocolError", name+" is required")
		return "", false
	}
	value, ok := raw.(string)
	if !ok {
		service.sendCallError(call.ID, "TypeConstraintViolation", name+" must be a string")
		return "", false
	}
	if entities.TooLong(value, limit) {
		service.sendCallError(call.ID, "PropertyConstraintViolation", fmt.Sprintf("%s is limited to %d characters", name, limit))
		return "", false
	}
	return value, true
}

func (service *ChargerStationService) processStartRemoteTransactionCall(message entities.Message) {
	idTag, ok := service.stringField(message, "idTag", entities.MaxIdTagLength)
	if !ok {
		return
	}

	connectorId := 0
	if _, present := message.Payload["connectorId"]; present {
		if connectorId, ok = service.intField(message, "connectorId"); !ok {
			return
		}
	}

	delay := service.simulationService.GetDelays().RemoteStartDelayMs
	if delay > 0 && !service.sleep(time.Duration(delay)*time.Millisecond) {
		return
	}

	var point *entities.ChargerPoint
	if connectorId == 0 {
		// connectorId is optional: the charger picks a free one.
		for _, candidate := range service.station.ChargerPoints {
			if candidate.GetStatus() == entities.StatusAvailable {
				point = candidate
				connectorId = candidate.ID
				break
			}
		}
	} else {
		point = service.station.GetPoint(connectorId)
	}

	reject := func() {
		service.sendMessage(factories.CreateRemoteStartTransactionResult(connectorId, message.ID, map[string]interface{}{"status": "Rejected"}))
	}
	if point == nil {
		reject()
		return
	}

	if err := point.StartRemoteTransaction(); err != nil {
		reject()
		// A session the charger started itself (auto-charge: the server still
		// sends a RemoteStartTransaction once it accepts the transaction) keeps
		// running when that command is refused, as on a real charger. A faulted
		// or unavailable connector stays that way too.
		status := point.GetStatus()
		if point.Transaction() != 0 || status == entities.StatusFaulted || status == entities.StatusUnavailable {
			return
		}
		if !service.sleep(1 * time.Second) {
			return
		}
		point.SetStatus(entities.StatusAvailable)
		service.sendStatus(point)
		service.reportError(err)
		return
	}

	if err := point.Authorize(idTag); err != nil {
		service.reportError(err)
		return
	}

	service.sendMessage(factories.CreateRemoteStartTransactionResult(connectorId, message.ID, map[string]interface{}{"status": "Accepted"}))
	service.sendStatus(point)
	service.sendMessage(factories.CreateAuthorizationCall(connectorId, idTag))
}

// idTagStatus reads idTagInfo.status from an Authorize or StartTransaction result.
func idTagStatus(result entities.Message) string {
	info, _ := result.Payload["idTagInfo"].(map[string]interface{})
	status, _ := info["status"].(string)
	return status
}

func (service *ChargerStationService) processAuthorizeResult(call entities.Message, result entities.Message) {
	point := service.station.GetPoint(call.ConnectorId)
	if point == nil {
		return
	}

	if idTagStatus(result) != "Accepted" {
		point.RemoveCurrentTransaction()
		point.SetStatus(entities.StatusFinishing)
		service.sendStatus(point)
		return
	}

	idTag, _ := call.Payload["idTag"].(string)
	start := factories.CreateStartTransactionCall(call.ConnectorId, idTag)
	start.Payload["timestamp"] = time.Now().UTC().Format(time.RFC3339)
	service.sendMessage(start)
}

func (service *ChargerStationService) processStartTransactionResult(call entities.Message, result entities.Message) {
	point := service.station.GetPoint(call.ConnectorId)
	if point == nil {
		return
	}

	rawTransactionId, hasTransaction := result.Payload["transactionId"].(float64)
	if idTagStatus(result) != "Accepted" || !hasTransaction {
		point.RemoveCurrentTransaction()
		point.SetStatus(entities.StatusFinishing)
		service.sendStatus(point)
		if !service.sleep(5 * time.Second) {
			return
		}
		point.SetStatus(entities.StatusAvailable)
		service.sendStatus(point)
		return
	}

	transactionId := int(rawTransactionId)
	txSettings := service.simulationService.GetTransactionSettings()

	// Set transaction ID before preparing delay
	if err := point.SetCurrentTransaction(transactionId); err != nil {
		service.reportError(err)
		point.SetStatus(entities.StatusFinishing)
		service.sendStatus(point)
		return
	}

	if service.simulationService.IsManualMode() {
		fmt.Printf("[MANUAL] Transaction %d accepted on connector %d — waiting for manual control\n", transactionId, point.ID)
	} else {
		go service.runCharge(point, transactionId, txSettings)
	}

	service.sendStatus(point)
}

// runCharge takes an accepted transaction from Preparing to its end.
func (service *ChargerStationService) runCharge(point *entities.ChargerPoint, transactionId int, txSettings entities.TransactionSettings) {
	prepared := point.Session()
	// Stay in Preparing for configured duration before transitioning to Charging
	if txSettings.PreparingDurationSec > 0 {
		if !service.sleep(time.Duration(txSettings.PreparingDurationSec) * time.Second) {
			return
		}
	}

	// A power loss or a hard reset ended this run while it was preparing.
	if point.Session() != prepared || point.Transaction() != transactionId {
		return
	}

	// A stop received while preparing stands: the loop below closes the
	// transaction instead of charging.
	stopped := point.GetStatus() == entities.StatusFinishing
	if !stopped {
		if err := point.StartChargingWithSettings(txSettings); err != nil {
			service.reportError(err)
			point.RemoveCurrentTransaction()
			point.SetStatus(entities.StatusFinishing)
			service.sendStatus(point)
			return
		}
	}
	session := point.Session()

	if !stopped {
		service.sendStatus(point)
		if snapshot := point.Snapshot(); snapshot.Status == entities.StatusCharging {
			service.sendMessage(service.meterCall(point, transactionId, snapshot.MeterValue, snapshot.Soc, factories.ContextPeriodic))
		}
	}

	service.everyMeterInterval(point, service.done, func() bool {
		if point.Session() != session {
			return false
		}
		snapshot := point.Snapshot()
		switch {
		case snapshot.Status == entities.StatusCharging:
			if chance := service.simulationService.GetChargingBehavior().EVDisconnectProbability; chance > 0 && rand.Float64() < chance {
				if service.Unplug(point) == nil {
					service.sendStatus(point)
				}
				return true
			}
			service.sendMessage(service.meterCall(point, transactionId, snapshot.MeterValue, snapshot.Soc, factories.ContextPeriodic))
			return true
		case snapshot.Status == entities.StatusFaulted && snapshot.CurrentTransaction == transactionId:
			// The transaction outlives the fault.
			return true
		case snapshot.Status == entities.StatusSuspendedEV || snapshot.Status == entities.StatusSuspendedEVSE:
			// Keep loop alive but skip sending MeterValues while suspended
			return true
		case snapshot.Status == entities.StatusFinishing && snapshot.CurrentTransaction == transactionId:
			service.sendMessage(service.meterCall(point, transactionId, snapshot.MeterValue, snapshot.Soc, factories.ContextPeriodic))
			service.sendStatus(point)
			if !service.sleep(3 * time.Second) {
				return false
			}
			service.sendStop(point.ID, transactionId, snapshot.MeterValue, point.StopReason())
			if !service.sleep(5*time.Second) || point.Session() != session {
				return false
			}
			if point.Locked() {
				// Finishing until someone releases the cable.
				point.RemoveCurrentTransaction()
				return false
			}
			point.SetStatus(entities.StatusAvailable)
			service.sendStatus(point)
			point.RemoveCurrentTransaction()
			return false
		default:
			service.sendStatus(point)
			return false
		}
	})
}

func (service *ChargerStationService) meterCall(point *entities.ChargerPoint, transactionId int, energyWh float64, soc int16, context string) entities.Message {
	reading := factories.MeterReading{EnergyWh: energyWh, Soc: soc, Context: context}
	if power, known := point.PowerW(); known {
		reading.PowerW = &power
	}
	return factories.CreateMeterValuesCall(point.ID, transactionId, reading)
}

// Unplug is the car leaving a connector, as the OCPP keys say to treat it.
func (service *ChargerStationService) Unplug(point *entities.ChargerPoint) error {
	enabled := func(key string) bool {
		configKey, exists := service.configService.GetKey(key)
		return !exists || !strings.EqualFold(configKey.Value, "false")
	}
	return point.Unplug(enabled("StopTransactionOnEVSideDisconnect"), enabled("UnlockConnectorOnEVSideDisconnect"))
}

// meterInterval is the connector's own sample interval or the OCPP setting.
func (service *ChargerStationService) meterInterval(point *entities.ChargerPoint) time.Duration {
	if seconds := point.Profile().MeterIntervalSec; seconds != nil && *seconds > 0 {
		return time.Duration(*seconds) * time.Second
	}
	return service.getMeterValueInterval()
}

// everyMeterInterval calls tick until it returns false or stop closes, picking
// up interval changes made while charging.
func (service *ChargerStationService) everyMeterInterval(point *entities.ChargerPoint, stop <-chan struct{}, tick func() bool) {
	timer := time.NewTimer(service.meterInterval(point))
	defer timer.Stop()

	for {
		select {
		case <-stop:
			return
		case <-service.done:
			return
		case <-point.ProfileChanged():
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(service.meterInterval(point))
		case <-timer.C:
			if !tick() {
				return
			}
			timer.Reset(service.meterInterval(point))
		}
	}
}

func (service *ChargerStationService) sendStop(connectorId, transactionId int, meterWh float64, reason string) {
	service.sendMessage(stopCall(connectorId, transactionId, meterWh, reason))
}

func stopCall(connectorId, transactionId int, meterWh float64, reason string) entities.Message {
	// meterStop is an integer number of Wh in OCPP 1.6.
	message := factories.CreateStopTransactionCall(connectorId, transactionId, math.Round(meterWh))
	message.Payload["timestamp"] = time.Now().UTC().Format(time.RFC3339)
	if reason != "" {
		message.Payload["reason"] = reason
	}
	return message
}

// PowerLoss ends every transaction on the spot and returns the StopTransaction
// calls, reason PowerLoss, to be sent once the charger is back.
func (service *ChargerStationService) PowerLoss() []entities.Message {
	var stops []entities.Message
	for _, point := range service.station.ChargerPoints {
		snapshot := point.Snapshot()
		point.Shutdown()
		if snapshot.CurrentTransaction == 0 {
			continue
		}
		point.SetStatus(entities.StatusAvailable)
		stop := stopCall(point.ID, snapshot.CurrentTransaction, snapshot.MeterValue, "PowerLoss")
		service.remember(stop)
		stops = append(stops, stop)
	}
	return stops
}

// statusCall builds the StatusNotification for a connector's current state.
func (service *ChargerStationService) statusCall(point *entities.ChargerPoint) entities.Message {
	snapshot := point.Snapshot()
	message := factories.CreateStatusNotificationCall(point.ID, string(snapshot.Status))
	errorCode := snapshot.ErrorCode
	if errorCode == "" {
		errorCode = entities.ErrorNoError
	}
	message.Payload["errorCode"] = string(errorCode)
	if snapshot.ErrorInfo != "" {
		message.Payload["info"] = truncate(snapshot.ErrorInfo, 50)
	}
	if snapshot.VendorErrorCode != "" {
		message.Payload["vendorErrorCode"] = truncate(snapshot.VendorErrorCode, 50)
	}
	return message
}

func truncate(value string, max int) string {
	runes := []rune(value)
	if len(runes) > max {
		return string(runes[:max])
	}
	return value
}

func (service *ChargerStationService) sendStatus(point *entities.ChargerPoint) {
	service.sendMessage(service.statusCall(point))
}

func (service *ChargerStationService) processStopRemoteTransactionCall(message entities.Message) {
	// A CSMS may ask us to stop a transaction we know nothing about (stale id,
	// restarted simulator, a charge that never actually started). OCPP 1.6 says
	// answer Rejected; before this guard both the type assertion and the nil
	// point crashed the whole process with a SIGSEGV, taking every subsequent
	// test down with it.
	rejected := func() {
		service.sendMessage(factories.CreateRemoteStopTransactionResult(0, message.ID, map[string]interface{}{"status": "Rejected"}))
	}

	rawTransactionId, ok := message.Payload["transactionId"].(float64)
	if !ok {
		rejected()
		return
	}

	delay := service.simulationService.GetDelays().RemoteStopDelayMs
	if delay > 0 && !service.sleep(time.Duration(delay)*time.Millisecond) {
		return
	}

	point := service.station.GetPointByTransaction(int(rawTransactionId))
	if point == nil {
		rejected()
		return
	}

	service.sendMessage(factories.CreateRemoteStopTransactionResult(point.ID, message.ID, map[string]interface{}{"status": "Accepted"}))

	if err := point.StopTransaction(); err != nil {
		service.reportError(err)
	}
}

// InitHeartbeat sends a Heartbeat at the configured interval until Close. The
// interval is read again each time so ChangeConfiguration takes effect.
func (service *ChargerStationService) InitHeartbeat(fallback time.Duration) {
	go func() {
		for {
			interval := fallback
			if key, exists := service.configService.GetKey("HeartbeatInterval"); exists {
				if seconds, err := strconv.Atoi(key.Value); err == nil && seconds > 0 && seconds <= 86400 {
					interval = time.Duration(seconds) * time.Second
				}
			}
			if !service.sleep(interval) {
				return
			}
			service.TriggerHeartbeat()
		}
	}()
}

func (service *ChargerStationService) NotifyStatuses() {
	for _, point := range service.station.ChargerPoints {
		service.sendStatus(point)
	}
}

func (service *ChargerStationService) bootCall() entities.Message {
	payload := map[string]interface{}{}
	for field, key := range map[string]string{
		"chargePointVendor": "ChargePointVendor",
		"chargePointModel":  "ChargePointModel",
		"firmwareVersion":   "FirmwareVersion",
	} {
		if configKey, exists := service.configService.GetKey(key); exists && configKey.Value != "" {
			payload[field] = configKey.Value
		}
	}
	return factories.CreateBootNotificationCall(payload)
}

func (service *ChargerStationService) NotifyBoot() {
	service.sendMessage(service.bootCall())
}

// ConnectionMessages are the calls that must open every connection:
// BootNotification, then one StatusNotification per connector.
func (service *ChargerStationService) ConnectionMessages() []entities.Message {
	service.setBootStatus("")
	messages := []entities.Message{service.bootCall()}
	for _, point := range service.station.ChargerPoints {
		messages = append(messages, service.statusCall(point))
	}
	for _, message := range messages {
		service.remember(message)
	}
	return messages
}

func (service *ChargerStationService) sendMessage(message entities.Message) {
	// Only our own calls are answered later.
	if message.Type == entities.MessageTypeCall {
		service.remember(message)
	}

	select {
	case service.messageChannel <- message:
	case <-service.done:
	}
}

// processGetConfigurationCall handles GetConfiguration requests
func (service *ChargerStationService) processGetConfigurationCall(message entities.Message) {
	var keys []string
	if raw, present := message.Payload["key"]; present {
		keyList, ok := raw.([]interface{})
		if !ok {
			service.sendCallError(message.ID, "TypeConstraintViolation", "key must be an array")
			return
		}
		for _, k := range keyList {
			value, ok := k.(string)
			if !ok {
				service.sendCallError(message.ID, "TypeConstraintViolation", "key must hold strings")
				return
			}
			if entities.TooLong(value, entities.MaxConfigKeyLength) || len(keys) >= 100 {
				service.sendCallError(message.ID, "PropertyConstraintViolation", "key holds at most 100 keys of 50 characters")
				return
			}
			keys = append(keys, value)
		}
	}

	configKeys, unknownKeys := service.configService.GetConfiguration(keys)
	service.sendMessage(factories.CreateGetConfigurationResult(message.ID, configKeys, unknownKeys))
}

// processChangeConfigurationCall handles ChangeConfiguration requests
func (service *ChargerStationService) processChangeConfigurationCall(message entities.Message) {
	key, ok := service.stringField(message, "key", entities.MaxConfigKeyLength)
	if !ok {
		return
	}
	value, ok := service.stringField(message, "value", entities.MaxConfigValueLength)
	if !ok {
		return
	}

	status := service.configService.ChangeConfiguration(key, value)
	service.sendMessage(factories.CreateChangeConfigurationResult(message.ID, status))
}

// processResetCall handles Reset requests
func (service *ChargerStationService) processResetCall(message entities.Message) {
	rawType, ok := service.stringField(message, "type", entities.MaxEnumLength)
	if !ok {
		return
	}
	resetType := entities.ResetType(rawType)
	if resetType != entities.ResetTypeSoft && resetType != entities.ResetTypeHard {
		service.sendCallError(message.ID, "PropertyConstraintViolation", "type must be Soft or Hard")
		return
	}

	// One reset waits at a time, so a stream of them cannot pile up.
	if !service.claimReset() {
		service.sendMessage(factories.CreateResetResult(message.ID, entities.ResetStatusRejected))
		return
	}

	// A soft reset waits for transactions to complete.
	wait, deferred := time.Second, false
	if resetType == entities.ResetTypeSoft && len(service.station.GetActiveTransactions()) > 0 {
		wait, deferred = 30*time.Second, true
	} else {
		service.station.Reset(resetType)
	}
	service.sendMessage(factories.CreateResetResult(message.ID, entities.ResetStatusAccepted))

	// After reset, send boot notification and status
	go func() {
		if !service.sleep(wait) {
			return
		}
		if deferred {
			service.station.Reset(resetType)
		}
		service.releaseReset()
		service.NotifyBoot()
		service.NotifyStatuses()
	}()
}

func (service *ChargerStationService) claimReset() bool {
	service.mu.Lock()
	defer service.mu.Unlock()
	if service.resetPending {
		return false
	}
	service.resetPending = true
	return true
}

func (service *ChargerStationService) releaseReset() {
	service.mu.Lock()
	defer service.mu.Unlock()
	service.resetPending = false
}

// processUnlockConnectorCall handles UnlockConnector requests
func (service *ChargerStationService) processUnlockConnectorCall(message entities.Message) {
	connectorId, ok := service.intField(message, "connectorId")
	if !ok {
		return
	}
	point := service.station.GetPoint(connectorId)

	if point == nil {
		service.sendMessage(factories.CreateUnlockConnectorResult(message.ID, entities.UnlockStatusUnlockFailed))
		return
	}

	// Simulate unlocking - if charging, stop first
	if point.GetStatus() == entities.StatusCharging && point.Transaction() != 0 {
		point.StopTransaction()
	}

	point.UnplugCable()
	service.sendMessage(factories.CreateUnlockConnectorResult(message.ID, entities.UnlockStatusUnlocked))
	service.sendStatus(point)
}

// processDataTransferCall handles DataTransfer requests
func (service *ChargerStationService) processDataTransferCall(message entities.Message) {
	if _, ok := service.stringField(message, "vendorId", entities.MaxVendorIdLength); !ok {
		return
	}

	if _, present := message.Payload["messageId"]; present {
		if _, ok := service.stringField(message, "messageId", entities.MaxMessageIdLength); !ok {
			return
		}
	}

	// Accept all vendor-specific data transfers
	service.sendMessage(factories.CreateDataTransferResult(message.ID, entities.DataTransferStatusAccepted, ""))
}

// processClearCacheCall handles ClearCache requests
func (service *ChargerStationService) processClearCacheCall(message entities.Message) {
	// Simulator doesn't have a real cache, always accept
	service.sendMessage(factories.CreateClearCacheResult(message.ID, entities.ClearCacheStatusAccepted))
}

// processTriggerMessageCall handles TriggerMessage requests
func (service *ChargerStationService) processTriggerMessageCall(message entities.Message) {
	requested, ok := service.stringField(message, "requestedMessage", entities.MaxEnumLength)
	if !ok {
		return
	}

	var point *entities.ChargerPoint
	connectorId := 0
	if _, present := message.Payload["connectorId"]; present {
		if connectorId, ok = service.intField(message, "connectorId"); !ok {
			return
		}
		point = service.station.GetPoint(connectorId)
	}

	answer := func(status entities.TriggerMessageStatus) {
		service.sendMessage(factories.CreateTriggerMessageResult(message.ID, status))
	}

	switch entities.MessageTrigger(requested) {
	case entities.TriggerBootNotification:
		answer(entities.TriggerMessageStatusAccepted)
		service.NotifyBoot()

	case entities.TriggerHeartbeat:
		answer(entities.TriggerMessageStatusAccepted)
		service.TriggerHeartbeat()

	case entities.TriggerStatusNotification:
		switch {
		case point != nil:
			answer(entities.TriggerMessageStatusAccepted)
			service.sendStatus(point)
		case connectorId == 0:
			answer(entities.TriggerMessageStatusAccepted)
			service.NotifyStatuses()
		default:
			answer(entities.TriggerMessageStatusRejected)
		}

	case entities.TriggerMeterValues:
		if point != nil && point.Transaction() != 0 {
			answer(entities.TriggerMessageStatusAccepted)
			service.TriggerMeterValues(connectorId)
			return
		}
		answer(entities.TriggerMessageStatusRejected)

	default:
		answer(entities.TriggerMessageStatusNotImplemented)
	}
}

// processReserveNowCall handles ReserveNow requests
func (service *ChargerStationService) processReserveNowCall(message entities.Message) {
	connectorId, ok := service.intField(message, "connectorId")
	if !ok {
		return
	}
	expiryDateStr, ok := service.stringField(message, "expiryDate", entities.MaxEnumLength)
	if !ok {
		return
	}
	idTag, ok := service.stringField(message, "idTag", entities.MaxIdTagLength)
	if !ok {
		return
	}
	reservationId, ok := service.intField(message, "reservationId")
	if !ok {
		return
	}

	answer := func(status entities.ReservationStatus) {
		service.sendMessage(factories.CreateReserveNowResult(message.ID, status))
	}

	expiryDate, err := time.Parse(time.RFC3339, expiryDateStr)
	if err != nil {
		answer(entities.ReservationStatusRejected)
		return
	}

	point := service.station.GetPoint(connectorId)
	if point == nil {
		answer(entities.ReservationStatusRejected)
		return
	}

	// Check if connector is available
	switch point.GetStatus() {
	case entities.StatusFaulted:
		answer(entities.ReservationStatusFaulted)
		return
	case entities.StatusUnavailable:
		answer(entities.ReservationStatusUnavailable)
		return
	case entities.StatusAvailable:
	default:
		answer(entities.ReservationStatusOccupied)
		return
	}

	if err := point.SetReservation(reservationId, idTag, expiryDate); err != nil {
		answer(entities.ReservationStatusRejected)
		return
	}

	answer(entities.ReservationStatusAccepted)
	service.sendStatus(point)
}

// processCancelReservationCall handles CancelReservation requests
func (service *ChargerStationService) processCancelReservationCall(message entities.Message) {
	reservationId, ok := service.intField(message, "reservationId")
	if !ok {
		return
	}

	point := service.station.GetPointByReservation(reservationId)
	if point == nil || point.CancelReservation() != nil {
		service.sendMessage(factories.CreateCancelReservationResult(message.ID, entities.CancelReservationStatusRejected))
		return
	}

	service.sendMessage(factories.CreateCancelReservationResult(message.ID, entities.CancelReservationStatusAccepted))
	service.sendStatus(point)
}

// TriggerStatusNotification triggers a status notification for a connector
func (service *ChargerStationService) TriggerStatusNotification(connectorId int) {
	if point := service.station.GetPoint(connectorId); point != nil {
		service.sendStatus(point)
	}
}

// TriggerMeterValues triggers meter values for a connector
func (service *ChargerStationService) TriggerMeterValues(connectorId int) {
	point := service.station.GetPoint(connectorId)
	if point == nil {
		return
	}
	if snapshot := point.Snapshot(); snapshot.CurrentTransaction != 0 {
		service.sendMessage(service.meterCall(point, snapshot.CurrentTransaction, snapshot.MeterValue, snapshot.Soc, factories.ContextTrigger))
	}
}

// TriggerHeartbeat triggers a heartbeat
func (service *ChargerStationService) TriggerHeartbeat() {
	service.sendMessage(factories.CreateHeartbeatCall(make(map[string]interface{})))
}

// TriggerBootNotification triggers a boot notification
func (service *ChargerStationService) TriggerBootNotification() {
	service.NotifyBoot()
}

// SendAuthorize sends a standalone Authorize Call with the given idTag.
// Used to manually drive the auto-charge flow (charger authorizes the tag).
func (service *ChargerStationService) SendAuthorize(connectorId int, idTag string) {
	service.sendMessage(factories.CreateAuthorizationCall(connectorId, idTag))
}

// ManualSetStatus sets the connector status and sends StatusNotification.
// In manual mode, if transitioning to Charging, starts meter increment and meter queuing.
func (service *ChargerStationService) ManualSetStatus(connectorId int, status string) error {
	point := service.station.GetPoint(connectorId)
	if point == nil {
		return fmt.Errorf("connector %d not found", connectorId)
	}

	previousStatus := point.GetStatusString()

	if status == "Charging" && point.GetStatus() == entities.StatusPreparing {
		txSettings := service.simulationService.GetTransactionSettings()
		if err := point.StartChargingWithSettings(txSettings); err != nil {
			return err
		}
		service.startMeterQueuing(point)
	} else if status == "Finishing" {
		if err := point.StopTransaction(); err != nil {
			return err
		}
		point.StopMeterQueue()
		// Enqueue final meter value
		point.EnqueueMeter()
	} else if status == "Available" {
		point.StopMeterQueue()
		point.SetStatus(entities.StatusAvailable)
	} else {
		if err := point.SetStatusString(status); err != nil {
			return err
		}
	}

	fmt.Printf("[MANUAL] Connector %d: %s → %s\n", connectorId, previousStatus, point.GetStatusString())
	service.sendStatus(point)
	return nil
}

// startMeterQueuing starts a goroutine that enqueues meter value snapshots at the configured interval
func (service *ChargerStationService) startMeterQueuing(point *entities.ChargerPoint) {
	stopCh := point.StartMeterQueuing()

	go service.everyMeterInterval(point, stopCh, func() bool {
		if point.GetStatus() == entities.StatusCharging {
			point.EnqueueMeter()
		}
		return true
	})
}

// ManualSendNextMeter pops the next meter value from queue and sends it.
// If overrideWh or overrideSoc are non-nil, those values are used instead.
func (service *ChargerStationService) ManualSendNextMeter(connectorId int, overrideWh *float64, overrideSoc *int16) (*entities.MeterQueueEntry, error) {
	point := service.station.GetPoint(connectorId)
	if point == nil {
		return nil, fmt.Errorf("connector %d not found", connectorId)
	}
	snapshot := point.Snapshot()
	if snapshot.CurrentTransaction == 0 {
		return nil, fmt.Errorf("no active transaction on connector %d", connectorId)
	}

	entry := point.DequeueMeter()

	var meterWh float64
	var soc int16

	if entry != nil {
		meterWh = entry.MeterValue
		soc = entry.Soc
	} else {
		// Queue empty — use current point values
		meterWh = snapshot.MeterValue
		soc = snapshot.Soc
	}

	// Apply overrides
	if overrideWh != nil {
		meterWh = *overrideWh
	}
	if overrideSoc != nil {
		soc = *overrideSoc
	}

	service.sendMessage(service.meterCall(point, snapshot.CurrentTransaction, meterWh, soc, factories.ContextPeriodic))

	sent := &entities.MeterQueueEntry{MeterValue: meterWh, Soc: soc, Timestamp: time.Now()}
	fmt.Printf("[MANUAL] Sent meter value for connector %d: %.2f Wh, %d%% SoC\n", connectorId, meterWh, soc)
	return sent, nil
}

// ManualSendStopTransaction sends a StopTransaction for the active transaction
func (service *ChargerStationService) ManualSendStopTransaction(connectorId int) error {
	point := service.station.GetPoint(connectorId)
	if point == nil {
		return fmt.Errorf("connector %d not found", connectorId)
	}
	snapshot := point.Snapshot()
	if snapshot.CurrentTransaction == 0 {
		return fmt.Errorf("no active transaction on connector %d", connectorId)
	}

	service.sendStop(connectorId, snapshot.CurrentTransaction, snapshot.MeterValue, point.StopReason())
	point.MarkStopSent()
	fmt.Printf("[MANUAL] Sent StopTransaction for connector %d, transaction %d\n", connectorId, snapshot.CurrentTransaction)
	return nil
}

// SendStartTransaction sends a StartTransaction Call with the given idTag and
// meter start, with the simulator initiating the flow (auto-charge scenario).
//
// It mirrors the lead-up of the remote-start flow so the StartTransaction.conf
// flows straight into charging: the connector is moved to Preparing and the
// idTag is associated before the Call is sent. When the server accepts the
// transaction, the existing processStartTransactionResult handler transitions
// Preparing -> Charging and begins meter values (same path as remote start).
func (service *ChargerStationService) SendStartTransaction(connectorId int, idTag string, meterStart float64) {
	point := service.station.GetPoint(connectorId)
	if point == nil {
		service.reportError(fmt.Errorf("connector %d not found", connectorId))
		return
	}

	// Put the connector into Preparing + authorize the tag, just like the
	// remote-start flow does before sending StartTransaction.
	if status := point.GetStatus(); status == entities.StatusAvailable || status == entities.StatusReserved {
		point.SetStatus(entities.StatusPreparing)
	}
	if err := point.Authorize(idTag); err != nil {
		service.reportError(err)
		return
	}
	service.sendStatus(point)

	service.sendMessage(factories.CreateCallMessage("StartTransaction", map[string]interface{}{
		"idTag":       idTag,
		"connectorId": connectorId,
		"meterStart":  math.Round(meterStart),
		"timestamp":   time.Now().UTC().Format(time.RFC3339),
	}, connectorId))
}
