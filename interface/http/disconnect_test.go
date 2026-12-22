package http

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"EV-Client-Simulator/app/domain/entities"
)

const connector1 = "/api/v2/chargers/CP1/connectors/1"

// chargingEnv is a one-connector charger in the middle of a transaction.
func chargingEnv(t *testing.T) (*apiEnv, *entities.ChargerPoint) {
	t.Helper()
	previous := entities.MeterResolution
	entities.MeterResolution = 50 * time.Millisecond
	t.Cleanup(func() { entities.MeterResolution = previous })

	env := newAPIEnv(t, newAutoCSMS(t), filepath.Join(t.TempDir(), "fleet.json"), true, 1)
	env.expect(t, "POST", "/api/v2/chargers", `{"id":"CP1","connectors":1}`, 201)
	env.csms.waitFor(t, "StatusNotification")
	env.expect(t, "POST", connector1+"/plug", "", 200)
	startCharge(t, env)
	env.csms.waitFor(t, "MeterValues")

	charger, err := env.fleet.Get("CP1")
	if err != nil {
		t.Fatal(err)
	}
	return env, charger.Service().GetStation().GetPoint(1)
}

func setKey(t *testing.T, env *apiEnv, key, value string) {
	t.Helper()
	env.expect(t, "PUT", "/api/v2/chargers/CP1/ocpp-config", `{"key":"`+key+`","value":"`+value+`"}`, 200)
}

func TestClearFaultRestoresTheTransactionStatus(t *testing.T) {
	for _, before := range []entities.ConnectorStatus{
		entities.StatusCharging, entities.StatusSuspendedEV, entities.StatusSuspendedEVSE,
	} {
		t.Run(string(before), func(t *testing.T) {
			env, point := chargingEnv(t)
			point.SetStatus(before)
			env.expect(t, "POST", connector1+"/fault", `{"errorCode":"GroundFailure"}`, 200)
			env.expect(t, "POST", connector1+"/fault", `{"errorCode":"OtherError"}`, 200)
			// Long enough for the meter loop to see the fault.
			time.Sleep(1500 * time.Millisecond)

			env.expect(t, "POST", connector1+"/clear-fault", "", 200)

			if snapshot := point.Snapshot(); snapshot.Status != before || snapshot.CurrentTransaction != 77 {
				t.Fatalf("after clear-fault: %s, transaction %d", snapshot.Status, snapshot.CurrentTransaction)
			}
			// The transaction still ends properly.
			env.expect(t, "POST", connector1+"/stop", "", 200)
			env.csms.waitFor(t, "StopTransaction")
		})
	}
}

func TestUnplugDuringChargeStopsTheTransaction(t *testing.T) {
	env, point := chargingEnv(t)
	// The first MeterValues carries 0 Wh: unplug only once energy has flowed.
	for deadline := time.Now().Add(5 * time.Second); point.Snapshot().MeterValue == 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the meter never advanced")
		}
	}

	env.expect(t, "POST", connector1+"/unplug", "", 200)

	stop := env.csms.waitFor(t, "StopTransaction")
	if stop["reason"] != "EVDisconnected" || stop["transactionId"] != float64(77) || stop["meterStop"].(float64) <= 0 {
		t.Errorf("stop = %v", stop)
	}
	waitForView(t, env, `"status":"Available"`)
	if snapshot := point.Snapshot(); snapshot.CablePlugged || snapshot.CurrentTransaction != 0 || snapshot.Soc != 0 {
		t.Errorf("after unplug: %+v", snapshot)
	}
}

func TestUnplugWithoutStopOnDisconnectSuspends(t *testing.T) {
	env, point := chargingEnv(t)
	setKey(t, env, "StopTransactionOnEVSideDisconnect", "false")

	env.expect(t, "POST", connector1+"/unplug", "", 200)

	if snapshot := point.Snapshot(); snapshot.Status != entities.StatusSuspendedEV || snapshot.CurrentTransaction != 77 {
		t.Fatalf("after unplug: %s, transaction %d", snapshot.Status, snapshot.CurrentTransaction)
	}
	// Nothing to charge until the car is back.
	env.expect(t, "POST", connector1+"/resume", "", 400)
	env.expect(t, "POST", connector1+"/plug", "", 200)
	if status := point.GetStatus(); status != entities.StatusCharging {
		t.Errorf("after replug: %s", status)
	}
}

func TestUnplugWithTheCableLockedStaysFinishing(t *testing.T) {
	env, point := chargingEnv(t)
	setKey(t, env, "UnlockConnectorOnEVSideDisconnect", "false")

	env.expect(t, "POST", connector1+"/unplug", "", 200)
	env.csms.waitFor(t, "StopTransaction")

	deadline := time.Now().Add(10 * time.Second)
	for point.Transaction() != 0 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond)
	if snapshot := point.Snapshot(); snapshot.Status != entities.StatusFinishing || !snapshot.CablePlugged || snapshot.CurrentTransaction != 0 {
		t.Fatalf("locked connector: %s, plugged %v, transaction %d", snapshot.Status, snapshot.CablePlugged, snapshot.CurrentTransaction)
	}
	env.expect(t, "POST", connector1+"/unplug", "", 200)
	if snapshot := point.Snapshot(); snapshot.Status != entities.StatusAvailable || snapshot.CablePlugged {
		t.Errorf("after release: %s, plugged %v", snapshot.Status, snapshot.CablePlugged)
	}
}

// With both keys off the cable stays in, so only the view can tell that the car
// is gone.
func TestViewSaysTheCarIsGoneWhileTheCableIsLocked(t *testing.T) {
	env, _ := chargingEnv(t)
	setKey(t, env, "StopTransactionOnEVSideDisconnect", "false")
	setKey(t, env, "UnlockConnectorOnEVSideDisconnect", "false")
	view := func() string { return env.expect(t, "GET", "/api/v2/chargers/CP1", "", 200) }
	if !strings.Contains(view(), `"evDisconnected":false`) {
		t.Errorf("while charging: %s", view())
	}

	env.expect(t, "POST", connector1+"/unplug", "", 200)

	if content := view(); !strings.Contains(content, `"evDisconnected":true`) || !strings.Contains(content, `"cablePlugged":true`) {
		t.Errorf("after unplug: %s", content)
	}
	env.expect(t, "POST", connector1+"/plug", "", 200)
	if !strings.Contains(view(), `"evDisconnected":false`) {
		t.Errorf("after replug: %s", view())
	}
}
