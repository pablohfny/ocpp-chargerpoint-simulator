package fleet

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"EV-Client-Simulator/app/domain/entities"
	"EV-Client-Simulator/app/services"
	"EV-Client-Simulator/infrastructure/messaging"
)

const (
	messageLogSize = 1000
	heartbeatEvery = 30 * time.Second
	maxTrackedIDs  = 500
)

// Charger is the running side of one definition: station, transport,
// controller, services and message log.
type Charger struct {
	options Options

	station entities.ChargerStation
	service *services.ChargerStationService
	logs    *services.MessageLogService
	client  *messaging.Client

	inbound  chan entities.Message
	outbound chan entities.Message
	errors   chan error
	done     chan struct{}
	workers  sync.WaitGroup
	closing  sync.Once

	mu           sync.Mutex
	definition   entities.ChargerDefinition
	lastActivity time.Time
	// actions maps the unique ids of open calls to their action.
	actions map[string]string
	faults  faults
}

// ConnectorView is one connector as the fleet API shows it.
type ConnectorView struct {
	ID                 int        `json:"id"`
	Status             string     `json:"status"`
	ErrorCode          string     `json:"errorCode"`
	ErrorInfo          string     `json:"errorInfo,omitempty"`
	VendorErrorCode    string     `json:"vendorErrorCode,omitempty"`
	CurrentTransaction int        `json:"currentTransaction"`
	CurrentIdTag       string     `json:"currentIdTag,omitempty"`
	MeterValue         float64    `json:"meterValue"`
	Soc                int16      `json:"soc"`
	BatteryPercent     int        `json:"batteryPercent"`
	ReservationID      int        `json:"reservationId,omitempty"`
	ReservationIdTag   string     `json:"reservationIdTag,omitempty"`
	ReservationExpiry  *time.Time `json:"reservationExpiry,omitempty"`
	CablePlugged       bool       `json:"cablePlugged"`
	// EVDisconnected is true when the car left mid transaction, even if the
	// connector still holds the cable.
	EVDisconnected bool                     `json:"evDisconnected"`
	MeterQueueSize int                      `json:"meterQueueSize"`
	Charging       entities.ChargingProfile `json:"charging"`
}

// ConnectionView is the state of the OCPP link.
type ConnectionView struct {
	State                  string `json:"state"`
	LastError              string `json:"lastError,omitempty"`
	BootNotificationStatus string `json:"bootNotificationStatus,omitempty"`
	ReconnectAttempts      int    `json:"reconnectAttempts"`
}

// View is the full public snapshot of a charger. It never holds the password.
type View struct {
	ID              string          `json:"id"`
	Vendor          string          `json:"vendor"`
	Model           string          `json:"model"`
	HasOCPPPassword bool            `json:"hasOcppPassword"`
	IsDefault       bool            `json:"isDefault"`
	AutoConnect     bool            `json:"autoConnect"`
	ManualMode      bool            `json:"manualMode"`
	CreatedAt       time.Time       `json:"createdAt"`
	LastActivityAt  time.Time       `json:"lastActivityAt"`
	Connection      ConnectionView  `json:"connection"`
	Connectors      []ConnectorView `json:"connectors"`
}

// LogView is one OCPP message as the fleet API shows it.
type LogView struct {
	Seq       int64                     `json:"seq"`
	ChargerID string                    `json:"chargerId"`
	Direction entities.MessageDirection `json:"direction"`
	Action    string                    `json:"action"`
	MessageID string                    `json:"messageId"`
	Timestamp time.Time                 `json:"timestamp"`
	Raw       string                    `json:"raw"`
}

func newCharger(definition entities.ChargerDefinition, options Options) *Charger {
	charger := &Charger{
		options:      options,
		definition:   definition,
		station:      entities.NewChargerStationWithConnectors(definition.ID, definition.Connectors),
		logs:         services.NewMessageLogService(messageLogSize),
		inbound:      make(chan entities.Message, 256),
		outbound:     make(chan entities.Message, 64),
		errors:       make(chan error, 16),
		done:         make(chan struct{}),
		lastActivity: definition.CreatedAt,
		actions:      make(map[string]string),
	}
	for _, point := range charger.station.ChargerPoints {
		point.SetCapacityProvider(options.BatteryCapacity)
		if profile, ok := definition.Charging[point.ID]; ok {
			point.SetProfile(profile)
		}
	}

	charger.service = services.NewChargerStationSerice(&charger.station, charger.outbound, charger.errors)
	configuration := charger.service.GetConfigService()
	configuration.Override("ChargePointVendor", definition.Vendor)
	configuration.Override("ChargePointModel", definition.Model)
	if definition.Simulation != nil {
		charger.service.GetSimulationService().GetSettings().Apply(*definition.Simulation)
	}

	charger.client = messaging.NewClient(messaging.Options{
		ChargerID:      definition.ID,
		ServerAddr:     options.ServerAddr,
		Password:       definition.OCPPPassword,
		AllowPlaintext: options.AllowPlaintext,
		CallTimeout:    options.CallTimeout,
		PingInterval:   options.PingInterval,
		Hooks: messaging.Hooks{
			Receive:    charger.receive,
			Sent:       charger.sent,
			OnConnect:  charger.service.ConnectionMessages,
			CallFailed: func(call entities.Message, _ error) { charger.service.CallFailed(call) },
			Outgoing:   charger.shape,
		},
	})

	charger.workers.Add(3)
	go charger.send()
	go charger.dispatch()
	go charger.watch()
	charger.service.InitHeartbeat(heartbeatEvery)

	return charger
}

// ID returns the charger identity.
func (c *Charger) ID() string { return c.station.ID }

// Service drives the simulated station.
func (c *Charger) Service() *services.ChargerStationService { return c.service }

// Logs is the OCPP message log.
func (c *Charger) Logs() *services.MessageLogService { return c.logs }

// Connected reports whether the OCPP socket is up.
func (c *Charger) Connected() bool { return c.client.Connected() }

// Connect starts the link; it keeps retrying until Disconnect.
func (c *Charger) Connect() { c.client.Connect() }

// Disconnect drops the link and stops retrying.
func (c *Charger) Disconnect() error {
	c.client.Disconnect()
	return nil
}

// Reconnect drops and dials again, reporting how the first dial went. The
// client keeps retrying after a failure.
func (c *Charger) Reconnect() error {
	c.client.Disconnect()
	err := <-c.client.Connect()
	if err != nil && c.options.GenericErrors {
		return errors.New(messaging.Category(err))
	}
	return err
}

// reportable is the last connection error as callers may see it.
func (c *Charger) reportable(state messaging.State) string {
	if c.options.GenericErrors && state.Category != "" {
		return state.Category
	}
	return state.LastError
}

// Touch records control-plane or CSMS activity.
func (c *Charger) Touch() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.lastActivity = time.Now().UTC()
}

// Definition returns a copy of the persisted definition.
func (c *Charger) Definition() entities.ChargerDefinition {
	c.mu.Lock()
	defer c.mu.Unlock()
	definition := c.definition
	if definition.Charging != nil {
		charging := make(map[int]entities.ChargingProfile, len(definition.Charging))
		for id, profile := range definition.Charging {
			charging[id] = profile
		}
		definition.Charging = charging
	}
	return definition
}

func (c *Charger) setDefinition(definition entities.ChargerDefinition) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.definition = definition
}

// View builds the public snapshot.
func (c *Charger) View() View {
	definition := c.Definition()
	state := c.client.State()

	c.mu.Lock()
	lastActivity := c.lastActivity
	c.mu.Unlock()

	capacity := entities.DefaultBatteryCapacityKWh
	if c.options.BatteryCapacity != nil {
		capacity = c.options.BatteryCapacity()
	}

	connectors := make([]ConnectorView, len(c.station.ChargerPoints))
	for i, live := range c.station.ChargerPoints {
		point := live.Snapshot()
		profile := live.Profile()
		battery := capacity
		if profile.BatteryCapacityKWh != nil {
			battery = *profile.BatteryCapacityKWh
		}
		view := ConnectorView{
			ID:                 point.ID,
			Status:             string(point.Status),
			ErrorCode:          string(point.ErrorCode),
			ErrorInfo:          point.ErrorInfo,
			VendorErrorCode:    point.VendorErrorCode,
			CurrentTransaction: point.CurrentTransaction,
			CurrentIdTag:       point.CurrentIdTag,
			MeterValue:         point.MeterValue,
			Soc:                point.Soc,
			BatteryPercent:     entities.DeriveBatteryPercent(point.Soc, point.MeterValue, battery),
			ReservationID:      point.ReservationID,
			ReservationIdTag:   point.ReservationIdTag,
			CablePlugged:       point.CablePlugged,
			EVDisconnected:     point.EVDisconnected(),
			MeterQueueSize:     len(point.MeterQueue),
			Charging:           profile,
		}
		if !point.ReservationExpiry.IsZero() {
			expiry := point.ReservationExpiry
			view.ReservationExpiry = &expiry
		}
		connectors[i] = view
	}

	return View{
		ID:              definition.ID,
		Vendor:          definition.Vendor,
		Model:           definition.Model,
		HasOCPPPassword: definition.OCPPPassword != "",
		IsDefault:       definition.Default,
		AutoConnect:     definition.AutoConnect,
		ManualMode:      c.service.GetSimulationService().IsManualMode(),
		CreatedAt:       definition.CreatedAt,
		LastActivityAt:  lastActivity,
		Connection: ConnectionView{
			State:                  state.Status,
			LastError:              c.reportable(state),
			BootNotificationStatus: c.service.BootStatus(),
			ReconnectAttempts:      state.Attempts,
		},
		Connectors: connectors,
	}
}

// MessageLog returns the messages after a sequence number.
func (c *Charger) MessageLog(afterSeq int64, limit int) []LogView {
	entries := c.logs.After(afterSeq, limit)
	views := make([]LogView, len(entries))
	for i, entry := range entries {
		views[i] = c.logView(entry)
	}
	return views
}

func (c *Charger) logView(entry entities.MessageLogEntry) LogView {
	action := entry.Action
	if action == "" {
		action = entry.ReplyTo
	}
	return LogView{
		Seq:       entry.Seq,
		ChargerID: c.ID(),
		Direction: entry.Direction,
		Action:    action,
		MessageID: entry.MessageID,
		Timestamp: entry.Timestamp,
		Raw:       entry.Wire,
	}
}

// record logs a message, hiding the one secret a CSMS can set on a charger.
func (c *Charger) record(direction entities.MessageDirection, message entities.Message, raw []byte) {
	wire := string(raw)
	if message.Action == "ChangeConfiguration" {
		if key, _ := message.Payload["key"].(string); strings.EqualFold(key, "AuthorizationKey") {
			message.Payload = map[string]any{"key": key, "value": "REDACTED"}
			redacted, _ := message.ConvertToRawMessage()
			wire = string(redacted)
		}
	}

	replyTo := ""
	c.mu.Lock()
	if message.Type == entities.MessageTypeCall {
		if len(c.actions) >= maxTrackedIDs {
			clear(c.actions)
		}
		c.actions[string(direction)+message.ID] = message.Action
	} else {
		other := entities.DirectionIncoming
		if direction == entities.DirectionIncoming {
			other = entities.DirectionOutgoing
		}
		replyTo = c.actions[string(other)+message.ID]
		delete(c.actions, string(other)+message.ID)
	}
	c.mu.Unlock()

	// The v1 API has always shown the parsed message here, not the frame.
	parsed, _ := json.Marshal(message)
	entry := c.logs.Append(direction, message, string(parsed), wire, replyTo)
	c.options.Hub.Publish(EventOCPPMessage, c.ID(), c.logView(entry))
}

func (c *Charger) sent(message entities.Message, raw []byte) {
	c.record(entities.DirectionOutgoing, message, raw)
}

func (c *Charger) receive(ctx context.Context, message entities.Message, raw []byte) {
	c.record(entities.DirectionIncoming, message, raw)

	if message.Type == entities.MessageTypeCall {
		requested, _ := message.Payload["requestedMessage"].(string)
		if !(message.Action == "TriggerMessage" && requested == "Heartbeat") {
			c.Touch()
		}
	}

	select {
	case c.inbound <- message:
	case <-ctx.Done():
	case <-c.done:
	}
}

func (c *Charger) send() {
	defer c.workers.Done()
	for {
		select {
		case message := <-c.outbound:
			// Failures are reported through the client hooks.
			_ = c.client.Send(message)
		case <-c.done:
			return
		}
	}
}

func (c *Charger) dispatch() {
	defer c.workers.Done()
	for {
		select {
		case message := <-c.inbound:
			c.process(message)
		case err := <-c.errors:
			fmt.Printf("Charger %s: %v\n", c.ID(), err)
		case <-c.done:
			return
		}
	}
}

func (c *Charger) process(message entities.Message) {
	defer func() {
		if recovered := recover(); recovered != nil {
			fmt.Printf("Charger %s: recovered from a panic while processing %q: %v\n", c.ID(), message.Action, recovered)
		}
	}()

	switch message.Type {
	case entities.MessageTypeCall:
		if !c.misbehave(message) {
			c.service.ProcessCall(message)
		}
	case entities.MessageTypeCallResult:
		c.service.ProcessResult(message)
	case entities.MessageTypeCallError:
		c.service.CallFailed(message)
	}
}

// watch publishes a full snapshot whenever something in it changes. State moves
// from many places (timers, the CSMS, the API), so it is observed, not hooked.
func (c *Charger) watch() {
	defer c.workers.Done()
	ticker := time.NewTicker(c.options.WatchInterval)
	defer ticker.Stop()

	var last []byte
	for {
		select {
		case <-c.done:
			return
		case <-ticker.C:
			c.fireDrop()
			current, err := json.Marshal(c.View())
			if err != nil || bytes.Equal(current, last) {
				continue
			}
			last = current
			c.options.Hub.Publish(EventChargerState, c.ID(), json.RawMessage(current))
		}
	}
}

// Close stops any transaction locally, closes the socket and ends every
// goroutine of this charger.
func (c *Charger) Close() {
	c.closing.Do(func() {
		c.client.Close()
		close(c.done)
		c.service.Close()
		c.workers.Wait()
	})
}
