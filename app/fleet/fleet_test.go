package fleet

import (
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"EV-Client-Simulator/app/domain/entities"
)

type memoryStore struct {
	mu          sync.Mutex
	definitions []entities.ChargerDefinition
	fail        error
}

func (s *memoryStore) Load() ([]entities.ChargerDefinition, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]entities.ChargerDefinition(nil), s.definitions...), nil
}

func (s *memoryStore) Save(definitions []entities.ChargerDefinition) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fail != nil {
		return s.fail
	}
	s.definitions = append([]entities.ChargerDefinition(nil), definitions...)
	return nil
}

func start(t *testing.T, store *memoryStore, change func(*Options)) *Fleet {
	t.Helper()
	options := Options{ServerAddr: "127.0.0.1:1", Store: store}
	if change != nil {
		change(&options)
	}
	chargers := New(options)
	if err := chargers.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(chargers.Close)
	return chargers
}

func create(t *testing.T, chargers *Fleet, id string) *Charger {
	t.Helper()
	charger, err := chargers.Create(entities.ChargerDefinition{ID: id})
	if err != nil {
		t.Fatalf("create %s: %v", id, err)
	}
	return charger
}

func TestCreateValidatesAndCaps(t *testing.T) {
	chargers := start(t, &memoryStore{}, func(o *Options) { o.MaxChargers = 2 })
	create(t, chargers, "A1")

	tests := []struct {
		input    entities.ChargerDefinition
		expected error
	}{
		{entities.ChargerDefinition{ID: "A1"}, ErrExists},
		{entities.ChargerDefinition{ID: "a-b"}, ErrInvalid},
		{entities.ChargerDefinition{ID: strings.Repeat("x", 31)}, ErrInvalid},
		{entities.ChargerDefinition{ID: "B1", Connectors: 5}, ErrInvalid},
		{entities.ChargerDefinition{ID: "B1", OCPPPassword: "a\nb"}, ErrInvalid},
		{entities.ChargerDefinition{ID: "B1", Vendor: strings.Repeat("v", 21)}, ErrInvalid},
	}
	for _, test := range tests {
		if _, err := chargers.Create(test.input); !errors.Is(err, test.expected) {
			t.Errorf("Create(%+v) = %v, expected %v", test.input, err, test.expected)
		}
	}

	create(t, chargers, "B1")
	if _, err := chargers.Create(entities.ChargerDefinition{ID: "C1"}); !errors.Is(err, ErrLimit) {
		t.Errorf("expected the cap, got %v", err)
	}
}

func TestDefaultChargerIsProtectedAndSurvivesAClientIDChange(t *testing.T) {
	store := &memoryStore{}
	first := start(t, store, func(o *Options) { o.DefaultID = "old" })
	if err := first.Delete("old"); !errors.Is(err, ErrDefaultProtected) {
		t.Errorf("delete default: %v", err)
	}
	first.Close()

	second := start(t, store, func(o *Options) { o.DefaultID = "new" })

	previous, err := second.Get("old")
	if err != nil || previous.Definition().Default {
		t.Fatalf("the previous default must stay as an ordinary charger: %v", err)
	}
	if current, err := second.Default(); err != nil || current.ID() != "new" {
		t.Errorf("default = %v", err)
	}
	if err := second.Delete("old"); err != nil {
		t.Errorf("an ordinary charger can be deleted: %v", err)
	}
}

func TestDefinitionIsRestored(t *testing.T) {
	store := &memoryStore{}
	first := start(t, store, nil)
	if _, err := first.Create(entities.ChargerDefinition{ID: "A1", Connectors: 3, OCPPPassword: "secret"}); err != nil {
		t.Fatal(err)
	}
	settings := entities.NewSimulationSettings().Snapshot()
	settings.ManualMode = true
	if _, err := first.SetSimulation("A1", settings); err != nil {
		t.Fatal(err)
	}
	power := 11.0
	if _, err := first.SetCharging("A1", 2, entities.ChargingProfile{PowerKW: &power}); err != nil {
		t.Fatal(err)
	}
	first.Close()

	restored, err := start(t, store, nil).Get("A1")
	if err != nil {
		t.Fatal(err)
	}

	view := restored.View()
	if len(view.Connectors) != 3 || !view.HasOCPPPassword || !view.ManualMode || view.Connectors[1].Charging.PowerKW == nil {
		t.Errorf("view = %+v", view)
	}
	encoded, _ := json.Marshal(view)
	if strings.Contains(string(encoded), "secret") {
		t.Error("the view leaks the password")
	}
}

func TestSaveFailuresRollBack(t *testing.T) {
	store := &memoryStore{}
	chargers := start(t, store, nil)
	create(t, chargers, "A1")
	store.fail = errors.New("disk full")

	if _, err := chargers.Create(entities.ChargerDefinition{ID: "B1"}); err == nil {
		t.Error("create must fail")
	}
	if err := chargers.Delete("A1"); err == nil {
		t.Error("delete must fail")
	}
	if list := chargers.List(); len(list) != 1 || list[0].ID() != "A1" {
		t.Errorf("fleet = %d chargers", len(list))
	}
}

func TestScenarioParameters(t *testing.T) {
	charger := create(t, start(t, &memoryStore{}, nil), "A1")
	raw := func(body string) map[string]json.RawMessage {
		params := map[string]json.RawMessage{}
		if err := json.Unmarshal([]byte(body), &params); err != nil {
			t.Fatal(err)
		}
		return params
	}

	tests := []struct {
		name, body, status string
		expected           error
	}{
		{"nope", `{}`, "", ErrUnknownScenario},
		{ScenarioDropConnection, `{"seconds":0}`, "", ErrInvalid},
		{ScenarioDropConnection, `{"other":1}`, "", ErrInvalid},
		{ScenarioRejectNext, `{"action":"Reset"}`, "", ErrInvalid},
		{ScenarioMeterStall, `{"connectorId":3}`, "", ErrNotFound},
		{ScenarioMeterStall, `{}`, "applied", nil},
		{ScenarioNoResponse, `{"count":2}`, "armed", nil},
		{ScenarioDropDuringCharge, `{}`, "armed", nil},
	}
	for _, test := range tests {
		status, err := charger.RunScenario(test.name, raw(test.body))
		if !errors.Is(err, test.expected) || status != test.status {
			t.Errorf("%s %s = %q, %v", test.name, test.body, status, err)
		}
	}
}

func TestArmedEffectsAreConsumed(t *testing.T) {
	effect := armed{action: "RemoteStartTransaction", count: 1}

	if effect.take("Reset") || !effect.take("RemoteStartTransaction") || effect.take("RemoteStartTransaction") {
		t.Error("an armed effect applies once, to its action only")
	}
}

func TestHubCapsAndResume(t *testing.T) {
	hub := NewHub()
	hub.Publish(EventChargerState, "A1", 1)
	hub.Publish(EventChargerState, "B1", 2)

	replay, _, cancel, err := hub.Subscribe("B1", 0, true)
	if err != nil || len(replay) != 1 || replay[0].ID != 2 {
		t.Fatalf("replay = %v %v", replay, err)
	}
	cancel()

	for i := 0; i < MaxSubscribersPerCharger; i++ {
		if _, _, _, err := hub.Subscribe("A1", 0, false); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, _, err := hub.Subscribe("A1", 0, false); !errors.Is(err, ErrTooManySubscribers) {
		t.Errorf("per charger cap: %v", err)
	}
	for i := MaxSubscribersPerCharger; i < MaxSubscribers; i++ {
		if _, _, _, err := hub.Subscribe("", 0, false); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, _, err := hub.Subscribe("B1", 0, false); !errors.Is(err, ErrTooManySubscribers) {
		t.Errorf("global cap: %v", err)
	}
}

func TestSlowSubscriberIsDropped(t *testing.T) {
	hub := NewHub()
	_, events, cancel, _ := hub.Subscribe("", 0, false)
	defer cancel()

	for i := 0; i <= hubSubscriberBuffer; i++ {
		hub.Publish(EventOCPPMessage, "A1", i)
	}

	received := 0
	for range events {
		received++
	}
	if received != hubSubscriberBuffer {
		t.Errorf("received %d before the drop", received)
	}
}
