package services

import (
	"strings"
	"testing"

	"EV-Client-Simulator/app/domain/entities"
)

func call(action string, payload map[string]any) entities.Message {
	return entities.Message{Type: 2, ID: "c1", Action: action, Payload: payload}
}

func TestOverlongCSMSFieldsGetCallError(t *testing.T) {
	long := func(n int) string { return strings.Repeat("x", n) }
	tests := []entities.Message{
		call("RemoteStartTransaction", map[string]any{"idTag": long(21)}),
		call("ChangeConfiguration", map[string]any{"key": long(51), "value": "1"}),
		call("ChangeConfiguration", map[string]any{"key": "HeartbeatInterval", "value": long(501)}),
		call("ReserveNow", map[string]any{"connectorId": 1.0, "reservationId": 1.0, "idTag": long(21), "expiryDate": "2030-01-01T00:00:00Z"}),
		call("DataTransfer", map[string]any{"vendorId": long(256)}),
		call("GetConfiguration", map[string]any{"key": []any{long(51)}}),
	}
	for _, input := range tests {
		service, messages := newStopTestService()

		service.ProcessCall(input)

		if reply := <-messages; reply.Type != entities.MessageTypeCallError || reply.ErrorCode != "PropertyConstraintViolation" {
			t.Errorf("%s: %+v", input.Action, reply)
		}
	}
}

func TestOnlyOneResetIsPending(t *testing.T) {
	service, messages := newStopTestService()
	defer service.Close()

	service.ProcessCall(call("Reset", map[string]any{"type": "Hard"}))
	first := <-messages
	service.ProcessCall(call("Reset", map[string]any{"type": "Soft"}))
	second := <-messages

	if first.Payload["status"] != "Accepted" || second.Payload["status"] != "Rejected" {
		t.Errorf("first %v, second %v", first.Payload, second.Payload)
	}
}
