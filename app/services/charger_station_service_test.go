package services

import (
	"testing"

	"EV-Client-Simulator/app/domain/entities"
)

// newStopTestService builds a service around a fresh two-point station with
// buffered channels so processStopRemoteTransactionCall can run synchronously.
func newStopTestService() (*ChargerStationService, chan entities.Message) {
	station := entities.NewChargerStation("virtual")
	messageChannel := make(chan entities.Message, 4)
	errorsChannel := make(chan error, 4)
	return NewChargerStationSerice(&station, messageChannel, errorsChannel), messageChannel
}

// A RemoteStopTransaction for a transaction no point holds must answer
// Rejected instead of nil-dereferencing the missing point (this crashed the
// whole process when the platform stopped a charge that never started).
func TestProcessStopRemoteTransactionCallUnknownTransactionRejects(t *testing.T) {
	service, messages := newStopTestService()

	service.processStopRemoteTransactionCall(entities.Message{
		Type:    2,
		ID:      "call-1",
		Action:  "RemoteStopTransaction",
		Payload: map[string]any{"transactionId": float64(184113355)},
	})

	result := <-messages
	if status := result.Payload["status"]; status != "Rejected" {
		t.Fatalf("expected Rejected for unknown transaction, got %v", status)
	}
}

// A payload without a numeric transactionId must also answer Rejected instead
// of panicking on the type assertion.
func TestProcessStopRemoteTransactionCallMalformedPayloadRejects(t *testing.T) {
	service, messages := newStopTestService()

	service.processStopRemoteTransactionCall(entities.Message{
		Type:    2,
		ID:      "call-2",
		Action:  "RemoteStopTransaction",
		Payload: map[string]any{"transactionId": "not-a-number"},
	})

	result := <-messages
	if status := result.Payload["status"]; status != "Rejected" {
		t.Fatalf("expected Rejected for malformed payload, got %v", status)
	}
}

// A RemoteStartTransaction that arrives while the connector already runs a
// session the charger started itself (auto-charge) is refused, and the session
// goes on: the simulator used to drop the connector back to Available.
func TestProcessStartRemoteTransactionCallKeepsRunningSession(t *testing.T) {
	service, messages := newStopTestService()
	point := service.GetStation().GetPoint(1)
	point.SetStatus(entities.StatusPreparing)
	if err := point.SetCurrentTransaction(193816439); err != nil {
		t.Fatalf("could not set the running transaction: %v", err)
	}

	service.processStartRemoteTransactionCall(entities.Message{
		Type:    2,
		ID:      "call-3",
		Action:  "RemoteStartTransaction",
		Payload: map[string]any{"connectorId": float64(1), "idTag": "VID:AABBCC112233"},
	})

	result := <-messages
	if status := result.Payload["status"]; status != "Rejected" {
		t.Fatalf("expected Rejected while a session runs, got %v", status)
	}
	if point.Status != entities.StatusPreparing {
		t.Fatalf("expected the connector to stay Preparing, got %v", point.Status)
	}
	if point.CurrentTransaction != 193816439 {
		t.Fatalf("expected the session to be kept, got %v", point.CurrentTransaction)
	}
	select {
	case extra := <-messages:
		t.Fatalf("expected no status change to be sent, got %v %v", extra.Action, extra.Payload)
	default:
	}
}
