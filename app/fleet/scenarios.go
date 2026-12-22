package fleet

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"time"

	"EV-Client-Simulator/app/domain/entities"
)

// ErrUnknownScenario is returned for a scenario name that does not exist.
var ErrUnknownScenario = errors.New("unknown scenario")

// Scenario names.
const (
	ScenarioDropConnection   = "drop-connection"
	ScenarioDropDuringCharge = "drop-during-charge"
	ScenarioNoResponse       = "no-response"
	ScenarioRejectNext       = "reject-next"
	ScenarioSlowResponse     = "slow-response"
	ScenarioMeterStall       = "meter-stall"
	ScenarioPowerLoss        = "power-loss"
)

// ScenarioParam describes one parameter of a scenario.
type ScenarioParam struct {
	Name        string   `json:"name"`
	Type        string   `json:"type"` // "integer" or "string"
	Default     any      `json:"default"`
	Min         *int     `json:"min,omitempty"`
	Max         *int     `json:"max,omitempty"`
	Options     []string `json:"options,omitempty"`
	Description string   `json:"description"`
}

// Scenario is one ready-made failure.
type Scenario struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Params      []ScenarioParam `json:"params"`
}

func integer(name string, fallback, low, high int, description string) ScenarioParam {
	return ScenarioParam{Name: name, Type: "integer", Default: fallback, Min: &low, Max: &high, Description: description}
}

func text(name, description string, options ...string) ScenarioParam {
	return ScenarioParam{Name: name, Type: "string", Default: "", Options: options, Description: description}
}

var offlineSeconds = integer("seconds", 10, 1, 3600, "Time offline before reconnecting")

// Scenarios lists what can be triggered on a charger.
func Scenarios() []Scenario {
	count := integer("count", 1, 1, 10, "How many calls are affected")
	return []Scenario{
		{ScenarioDropConnection, "Close the socket without a handshake, stay offline, reconnect.", []ScenarioParam{offlineSeconds}},
		{ScenarioDropDuringCharge, "Drop the connection while a connector is charging; armed until one is.", []ScenarioParam{
			offlineSeconds,
			integer("afterSeconds", 0, 0, 3600, "Wait after charging starts"),
			integer("connectorId", 1, 1, MaxConnectors, "Connector to watch"),
		}},
		{ScenarioNoResponse, "Ignore the next CSMS call so it times out.", []ScenarioParam{
			text("action", "Only this OCPP action; empty means any"), count,
		}},
		{ScenarioRejectNext, "Answer the next remote start or stop with Rejected.", []ScenarioParam{
			text("action", "Which call to reject; empty means either", "", "RemoteStartTransaction", "RemoteStopTransaction"), count,
		}},
		{ScenarioSlowResponse, "Answer the next CSMS call late.", []ScenarioParam{
			integer("delayMs", 10000, 1, 600000, "Delay before handling the call"),
			text("action", "Only this OCPP action; empty means any"), count,
		}},
		{ScenarioMeterStall, "Freeze the meter register while charging goes on.", []ScenarioParam{
			integer("seconds", 60, 1, 3600, "How long the register is frozen"),
			integer("connectorId", 0, 0, MaxConnectors, "Connector; 0 means all"),
		}},
		{ScenarioPowerLoss, "Cut the power; on return boot and send StopTransaction with reason PowerLoss.", []ScenarioParam{offlineSeconds}},
	}
}

type scenarioValues map[string]any

func (v scenarioValues) number(name string) int  { n, _ := v[name].(int); return n }
func (v scenarioValues) text(name string) string { s, _ := v[name].(string); return s }
func (v scenarioValues) seconds(n string) time.Duration {
	return time.Duration(v.number(n)) * time.Second
}

// parseParams applies defaults and rejects anything the scenario does not declare.
func parseParams(scenario Scenario, raw map[string]json.RawMessage) (scenarioValues, error) {
	values := scenarioValues{}
	for _, param := range scenario.Params {
		values[param.Name] = param.Default
		given, present := raw[param.Name]
		if !present {
			continue
		}
		if param.Type == "string" {
			var value string
			if err := json.Unmarshal(given, &value); err != nil || len(value) > 64 ||
				(param.Options != nil && !slices.Contains(param.Options, value)) {
				return nil, fmt.Errorf("%w: invalid %s", ErrInvalid, param.Name)
			}
			values[param.Name] = value
			continue
		}
		var value float64
		if err := json.Unmarshal(given, &value); err != nil || value != math.Trunc(value) ||
			value < float64(*param.Min) || value > float64(*param.Max) {
			return nil, fmt.Errorf("%w: %s must be an integer from %d to %d", ErrInvalid, param.Name, *param.Min, *param.Max)
		}
		values[param.Name] = int(value)
	}
	for name := range raw {
		if _, known := values[name]; !known {
			return nil, fmt.Errorf("%w: unknown parameter %q", ErrInvalid, name)
		}
	}
	return values, nil
}

// armed is a pending effect on the next inbound calls.
type armed struct {
	action string
	count  int
	delay  time.Duration
}

// take consumes one use when the call matches.
func (a *armed) take(action string) bool {
	if a.count <= 0 || (a.action != "" && a.action != action) {
		return false
	}
	a.count--
	return true
}

type pendingDrop struct {
	connectorID    int
	offline, after time.Duration
}

type faults struct {
	ignore, reject, slow armed
	drop                 *pendingDrop
}

// RunScenario triggers a scenario. It returns "armed" when the effect waits for
// something to happen and "applied" otherwise.
func (c *Charger) RunScenario(name string, raw map[string]json.RawMessage) (string, error) {
	index := slices.IndexFunc(Scenarios(), func(s Scenario) bool { return s.Name == name })
	if index < 0 {
		return "", ErrUnknownScenario
	}
	values, err := parseParams(Scenarios()[index], raw)
	if err != nil {
		return "", err
	}

	station := c.service.GetStation()
	connectorID := values.number("connectorId")
	if connectorID > len(station.ChargerPoints) {
		return "", fmt.Errorf("%w: connector %d", ErrNotFound, connectorID)
	}

	switch name {
	case ScenarioDropConnection:
		c.client.Suspend(values.seconds("seconds"))
	case ScenarioDropDuringCharge:
		drop := &pendingDrop{connectorID: connectorID, offline: values.seconds("seconds"), after: values.seconds("afterSeconds")}
		c.mu.Lock()
		c.faults.drop = drop
		c.mu.Unlock()
		if !c.fireDrop() {
			return "armed", nil
		}
	case ScenarioNoResponse, ScenarioRejectNext, ScenarioSlowResponse:
		effect := armed{action: values.text("action"), count: values.number("count"),
			delay: time.Duration(values.number("delayMs")) * time.Millisecond}
		c.mu.Lock()
		switch name {
		case ScenarioNoResponse:
			c.faults.ignore = effect
		case ScenarioRejectNext:
			c.faults.reject = effect
		default:
			c.faults.slow = effect
		}
		c.mu.Unlock()
		return "armed", nil
	case ScenarioMeterStall:
		until := time.Now().Add(values.seconds("seconds"))
		for _, point := range station.ChargerPoints {
			if connectorID == 0 || point.ID == connectorID {
				point.StallMeter(until)
			}
		}
	case ScenarioPowerLoss:
		c.client.Suspend(values.seconds("seconds"))
		for _, stop := range c.service.PowerLoss() {
			// Queued: it goes out after Boot and Status on the next connection.
			_ = c.client.Send(stop)
		}
	}
	return "applied", nil
}

// fireDrop starts an armed drop once its connector is charging.
func (c *Charger) fireDrop() bool {
	c.mu.Lock()
	drop := c.faults.drop
	if drop == nil {
		c.mu.Unlock()
		return false
	}
	point := c.station.GetPoint(drop.connectorID)
	if point == nil || point.GetStatus() != entities.StatusCharging {
		c.mu.Unlock()
		return false
	}
	c.faults.drop = nil
	c.mu.Unlock()

	if drop.after == 0 {
		c.client.Suspend(drop.offline)
		return true
	}
	go func() {
		select {
		case <-time.After(drop.after):
			c.client.Suspend(drop.offline)
		case <-c.done:
		}
	}()
	return true
}
