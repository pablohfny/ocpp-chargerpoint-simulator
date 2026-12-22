package http

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"EV-Client-Simulator/app/domain/entities"
	"EV-Client-Simulator/app/fleet"
	"EV-Client-Simulator/app/services"
	"EV-Client-Simulator/infrastructure/persistence"
	"EV-Client-Simulator/interface/http/middleware"

	"github.com/go-chi/chi/v5"
)

func startCharge(t *testing.T, env *apiEnv) {
	t.Helper()
	env.expect(t, "PUT", "/api/v2/chargers/CP1/simulation", `{"transaction":{"preparingDurationSec":0}}`, 200)
	env.expect(t, "PUT", "/api/v2/chargers/CP1/connectors/1/charging", `{"powerKW":50,"meterIntervalSec":1}`, 200)
	env.csms.write("CP1", []any{2, "rs", "RemoteStartTransaction", map[string]any{"connectorId": 1, "idTag": "TAG"}})
	waitForView(t, env, `"status":"Charging"`)
}

func TestScenariosAndExport(t *testing.T) {
	previous := entities.MeterResolution
	entities.MeterResolution = 50 * time.Millisecond
	t.Cleanup(func() { entities.MeterResolution = previous })

	env := newAPIEnv(t, newAutoCSMS(t), filepath.Join(t.TempDir(), "fleet.json"), true, 1)
	env.expect(t, "POST", "/api/v2/chargers", `{"id":"CP1","connectors":1}`, 201)
	env.csms.waitFor(t, "StatusNotification")

	if list := env.expect(t, "GET", "/api/v2/scenarios", "", 200); !strings.Contains(list, "power-loss") {
		t.Errorf("scenarios = %s", list)
	}
	env.expect(t, "POST", "/api/v2/chargers/CP1/scenarios/nope", "", 404)

	// reject-next answers Rejected and starts nothing.
	env.expect(t, "POST", "/api/v2/chargers/CP1/scenarios/reject-next", "", 200)
	env.csms.write("CP1", []any{2, "r1", "RemoteStartTransaction", map[string]any{"connectorId": 1, "idTag": "TAG"}})
	waitForLog(t, env, `[3,\"r1\",{\"status\":\"Rejected\"}]`)

	startCharge(t, env)
	meter := env.csms.waitFor(t, "MeterValues")
	sample := meter["meterValue"].([]any)[0].(map[string]any)
	if _, err := time.Parse(time.RFC3339Nano, sample["timestamp"].(string)); err != nil {
		t.Errorf("timestamp %v", sample["timestamp"])
	}
	energy := sample["sampledValue"].([]any)[0].(map[string]any)
	if _, isString := energy["value"].(string); !isString || energy["unit"] != "Wh" {
		t.Errorf("sample %v", energy)
	}

	env.expect(t, "POST", "/api/v2/chargers/CP1/scenarios/power-loss", `{"seconds":1}`, 200)
	boot := false
	deadline := time.After(10 * time.Second)
	for stopped := false; !stopped; {
		select {
		case frame := <-env.csms.calls:
			if frame[0] != float64(2) {
				continue
			}
			switch frame[2] {
			case "BootNotification":
				boot = true
			case "StopTransaction":
				payload := frame[3].(map[string]any)
				if !boot || payload["reason"] != "PowerLoss" || payload["transactionId"] != float64(77) {
					t.Fatalf("stop %v after boot=%v", payload, boot)
				}
				stopped = true
			}
		case <-deadline:
			t.Fatal("no StopTransaction after the power came back")
		}
	}

	export := env.expect(t, "GET", "/api/v2/chargers/CP1/logs/export", "", 200)
	lines := strings.Split(strings.TrimSpace(export), "\n")
	var first map[string]any
	if len(lines) < 5 || json.Unmarshal([]byte(lines[0]), &first) != nil || first["seq"] == nil {
		t.Errorf("export = %d lines", len(lines))
	}
}

func waitForLog(t *testing.T, env *apiEnv, fragment string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(env.expect(t, "GET", "/api/v2/chargers/CP1/logs?limit=1000", "", 200), fragment) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("log never showed %s", fragment)
}

func TestFailureRatesAndErrorInjectionAreApplied(t *testing.T) {
	env := newAPIEnv(t, newAutoCSMS(t), filepath.Join(t.TempDir(), "fleet.json"), true, 1)
	env.expect(t, "POST", "/api/v2/chargers", `{"id":"CP1"}`, 201)
	env.csms.waitFor(t, "StatusNotification")

	env.expect(t, "PUT", "/api/v2/chargers/CP1/simulation",
		`{"failureRates":{"heartbeatFailureRate":1},"errorInjection":{"enabled":true,"internalErrorRate":1}}`, 200)
	env.expect(t, "POST", "/api/v2/chargers/CP1/heartbeat", "", 200)
	env.csms.write("CP1", []any{2, "gc", "GetConfiguration", map[string]any{}})

	waitForLog(t, env, `[4,\"gc\",\"InternalError\"`)
	if strings.Contains(env.expect(t, "GET", "/api/v2/chargers/CP1/logs?limit=1000", "", 200), "Heartbeat") {
		t.Error("a failed heartbeat must not be sent")
	}
}

func TestV1SimulationChangesArePersisted(t *testing.T) {
	store := filepath.Join(t.TempDir(), "fleet.json")
	chargers := fleet.New(fleet.Options{ServerAddr: "127.0.0.1:1", DefaultID: "virtual", Store: persistence.NewFleetStore(store)})
	if err := chargers.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(chargers.Close)
	auth := middleware.NewAuthenticator(middleware.AuthConfig{})
	router := chi.NewRouter()
	RegisterRoutes(router, RouteDependencies{
		Fleet:     chargers,
		Settings:  services.NewAppSettingsService(entities.AppSettings{}, nil),
		Auth:      auth,
		FleetMode: true,
	})

	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodPut, "/api/v1/config/simulation/manual-mode",
		strings.NewReader(`{"enabled":true}`)))

	data, err := os.ReadFile(store)
	if recorder.Code != http.StatusOK || err != nil || !strings.Contains(string(data), `"manualMode": true`) {
		t.Fatalf("status %d, %v: %s", recorder.Code, err, data)
	}
}
