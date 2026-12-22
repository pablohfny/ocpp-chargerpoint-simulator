package fleet

import (
	"strings"
	"testing"

	"EV-Client-Simulator/app/domain/entities"
)

func TestDeletePurgesEventsAndStreams(t *testing.T) {
	chargers := start(t, &memoryStore{}, nil)
	hub := chargers.Hub()
	create(t, chargers, "A1")
	hub.Publish(EventOCPPMessage, "A1", "first owner secret")
	_, scoped, cancel, err := hub.Subscribe("A1", 0, false)
	if err != nil {
		t.Fatal(err)
	}
	defer cancel()

	if err := chargers.Delete("A1"); err != nil {
		t.Fatal(err)
	}
	create(t, chargers, "A1")

	for range scoped { // closes, or this test times out
	}
	for _, id := range []string{"A1", ""} {
		replay, _, cancelReplay, _ := hub.Subscribe(id, 0, true)
		cancelReplay()
		for _, event := range replay {
			if strings.Contains(string(event.Data), "first owner secret") || (id == "A1" && event.Type == EventChargerDeleted) {
				t.Errorf("subscriber %q replayed %s %s", id, event.Type, event.Data)
			}
		}
	}
}

func TestHubKeepsAByteBudget(t *testing.T) {
	hub := NewHub()
	big := strings.Repeat("a", 16<<10)
	for i := 0; i < hubRingSize; i++ {
		hub.Publish(EventOCPPMessage, "A1", big)
	}

	replay, _, cancel, _ := hub.Subscribe("", 0, true)
	defer cancel()

	total := 0
	for _, event := range replay {
		total += len(event.Data)
	}
	if total > hubRingBytes || len(replay) == 0 {
		t.Errorf("%d events, %d bytes", len(replay), total)
	}
}

func TestAuthorizationKeyIsRedactedWhateverItsCase(t *testing.T) {
	charger := create(t, start(t, &memoryStore{}, nil), "A1")
	message := entities.Message{Type: 2, ID: "1", Action: "ChangeConfiguration",
		Payload: map[string]any{"key": "authorizationKEY", "value": "hunter2"}}
	raw, _ := message.ConvertToRawMessage()

	charger.record(entities.DirectionIncoming, message, raw)

	for _, entry := range charger.Logs().GetAllEntries() {
		if strings.Contains(entry.Wire+entry.RawMessage, "hunter2") || entry.Payload["value"] == "hunter2" {
			t.Errorf("leaked: %s", entry.Wire)
		}
	}
}
