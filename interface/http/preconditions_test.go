package http

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"EV-Client-Simulator/app/domain/entities"
)

// TestConnectorActionPreconditions walks every guarded action through every
// status, with and without a transaction. A refused action changes nothing.
func TestConnectorActionPreconditions(t *testing.T) {
	env := newAPIEnv(t, newAutoCSMS(t), filepath.Join(t.TempDir(), "fleet.json"), true, 1)
	env.expect(t, "POST", "/api/v2/chargers", `{"id":"CP1","connectors":1,"autoConnect":false}`, 201)
	charger, err := env.fleet.Get("CP1")
	if err != nil {
		t.Fatal(err)
	}
	point := charger.Service().GetStation().GetPoint(1)

	statuses := []entities.ConnectorStatus{
		entities.StatusAvailable, entities.StatusPreparing, entities.StatusCharging, entities.StatusSuspendedEV,
		entities.StatusSuspendedEVSE, entities.StatusFinishing, entities.StatusReserved,
		entities.StatusUnavailable, entities.StatusFaulted,
	}
	only := func(allowed ...entities.ConnectorStatus) func(entities.ConnectorStatus) bool {
		return func(s entities.ConnectorStatus) bool { return slices.Contains(allowed, s) }
	}
	except := func(refused ...entities.ConnectorStatus) func(entities.ConnectorStatus) bool {
		return func(s entities.ConnectorStatus) bool { return !slices.Contains(refused, s) }
	}
	never := only()
	always := except()

	actions := []struct {
		name, body string
		// allowed tells whether the action applies in a status.
		idle, busy func(entities.ConnectorStatus) bool
		// idleStatus and busyStatus are the answers of a refusal.
		idleStatus, busyStatus int
		idleCode, busyCode     string
		// plugged runs the action with the cable in.
		plugged bool
	}{
		{"stop", "", never, always, 409, 0, "NO_ACTIVE_TRANSACTION", "", false},
		{"stop-transaction", "", never, always, 400, 0, "STOP_TRANSACTION_FAILED", "", false},
		{"send-meter", "", never, always, 400, 0, "SEND_METER_FAILED", "", false},
		{"set-status", `{"status":"Finishing"}`, never, always, 409, 0, "NO_ACTIVE_TRANSACTION", "", false},
		{"available", "", except(entities.StatusCharging), never, 400, 409, "SET_AVAILABLE_FAILED", "TRANSACTION_ACTIVE", false},
		{"unavailable", "", except(entities.StatusCharging), never, 400, 409, "SET_UNAVAILABLE_FAILED", "TRANSACTION_ACTIVE", false},
		{"suspend-ev", "", only(entities.StatusCharging, entities.StatusSuspendedEVSE), only(entities.StatusCharging, entities.StatusSuspendedEVSE), 400, 400, "SUSPEND_EV_FAILED", "SUSPEND_EV_FAILED", false},
		{"suspend-evse", "", only(entities.StatusCharging, entities.StatusSuspendedEV), only(entities.StatusCharging, entities.StatusSuspendedEV), 400, 400, "SUSPEND_EVSE_FAILED", "SUSPEND_EVSE_FAILED", false},
		{"resume", "", only(entities.StatusSuspendedEV, entities.StatusSuspendedEVSE), only(entities.StatusSuspendedEV, entities.StatusSuspendedEVSE), 400, 400, "RESUME_FAILED", "RESUME_FAILED", false},
		{"unplug", "", never, never, 400, 400, "UNPLUG_FAILED", "UNPLUG_FAILED", false},
		{"clear-fault", "", only(entities.StatusFaulted), only(entities.StatusFaulted), 400, 400, "CLEAR_FAULT_FAILED", "CLEAR_FAULT_FAILED", false},
		{"cancel-reservation", "", only(entities.StatusReserved), only(entities.StatusReserved), 400, 400, "CANCEL_RESERVATION_FAILED", "CANCEL_RESERVATION_FAILED", false},
		{"unplug", "", always, always, 0, 0, "", "", true},
	}

	for _, action := range actions {
		for _, status := range statuses {
			for _, transaction := range []int{0, 42} {
				point.Shutdown()
				point.RemoveCurrentTransaction()
				point.UnplugCable()
				if action.plugged {
					point.PlugCable()
				}
				if transaction != 0 {
					point.SetCurrentTransaction(transaction)
				}
				// No path leads to Available with a transaction attached.
				if status == entities.StatusAvailable && transaction != 0 {
					continue
				}
				point.SetStatus(status)

				applies, refusal, code := action.idle, action.idleStatus, action.idleCode
				if transaction != 0 {
					applies, refusal, code = action.busy, action.busyStatus, action.busyCode
				}
				actual, content := env.do(t, "POST", "/api/v2/chargers/CP1/connectors/1/"+action.name, action.body)

				label := action.name + " in " + string(status)
				if transaction != 0 {
					label += " with a transaction"
				}
				if applies(status) {
					if actual != 200 {
						t.Errorf("%s = %d %s", label, actual, content)
					}
					result := point.Snapshot()
					if status != entities.StatusReserved && result.CurrentTransaction != 0 && result.Status == entities.StatusAvailable {
						t.Errorf("%s left the connector Available with a transaction", label)
					}
					// Unplugging under a transaction ends it.
					if action.plugged && transaction != 0 &&
						(result.Status != entities.StatusFinishing || result.CablePlugged || result.CurrentTransaction != transaction) {
						t.Errorf("%s gave %s, plugged %v", label, result.Status, result.CablePlugged)
					}
					continue
				}
				after := point.Snapshot()
				if actual != refusal || !strings.Contains(content, code) {
					t.Errorf("%s = %d %s, expected %d %s", label, actual, strings.TrimSpace(content), refusal, code)
				}
				if after.Status != status || after.CurrentTransaction != transaction {
					t.Errorf("%s changed the connector to %s, transaction %d", label, after.Status, after.CurrentTransaction)
				}
			}
		}
	}
}

func TestStopOnAnIdleConnectorDoesNotBlockTheNextRemoteStart(t *testing.T) {
	env := newAPIEnv(t, newAutoCSMS(t), filepath.Join(t.TempDir(), "fleet.json"), true, 1)
	env.expect(t, "POST", "/api/v2/chargers", `{"id":"CP1","connectors":1}`, 201)
	env.csms.waitFor(t, "StatusNotification")

	env.expect(t, "POST", "/api/v2/chargers/CP1/connectors/1/stop", "", 409)
	env.csms.write("CP1", []any{2, "rs", "RemoteStartTransaction", map[string]any{"connectorId": 1, "idTag": "TAG"}})

	env.csms.waitFor(t, "StartTransaction")
}
