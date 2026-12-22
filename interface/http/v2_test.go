package http

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"EV-Client-Simulator/app/domain/entities"
	"EV-Client-Simulator/app/fleet"
	"EV-Client-Simulator/app/services"
	"EV-Client-Simulator/infrastructure/persistence"
	"EV-Client-Simulator/interface/http/middleware"

	"github.com/gorilla/websocket"
)

var apiToken = strings.Repeat("s", 32)

// autoCSMS answers every charger call and lets the test send its own.
type autoCSMS struct {
	server *httptest.Server
	mu     sync.Mutex
	conns  map[string]*websocket.Conn
	calls  chan []any
}

func newAutoCSMS(t *testing.T) *autoCSMS {
	t.Helper()
	csms := &autoCSMS{conns: map[string]*websocket.Conn{}, calls: make(chan []any, 1000)}
	csms.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upgrader := websocket.Upgrader{Subprotocols: []string{"ocpp1.6"}}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		id := strings.TrimPrefix(r.URL.Path, "/")
		csms.mu.Lock()
		csms.conns[id] = conn
		csms.mu.Unlock()
		for {
			var frame []any
			if err := conn.ReadJSON(&frame); err != nil {
				return
			}
			select {
			case csms.calls <- frame:
			default:
			}
			if frame[0] != float64(2) {
				continue
			}
			answer := map[string]any{}
			switch frame[2] {
			case "BootNotification":
				answer["status"] = "Accepted"
			case "Authorize":
				answer["idTagInfo"] = map[string]any{"status": "Accepted"}
			case "StartTransaction":
				answer["idTagInfo"] = map[string]any{"status": "Accepted"}
				answer["transactionId"] = 77
			}
			csms.write(id, []any{3, frame[1], answer})
		}
	}))
	t.Cleanup(csms.server.Close)
	return csms
}

func (c *autoCSMS) write(id string, frame []any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if conn := c.conns[id]; conn != nil {
		conn.WriteJSON(frame)
	}
}

func (c *autoCSMS) waitFor(t *testing.T, action string) map[string]any {
	t.Helper()
	deadline := time.After(20 * time.Second)
	for {
		select {
		case frame := <-c.calls:
			if frame[0] == float64(2) && frame[2] == action {
				return frame[3].(map[string]any)
			}
		case <-deadline:
			t.Fatalf("the CSMS never received %s", action)
		}
	}
}

type apiEnv struct {
	server *httptest.Server
	fleet  *fleet.Fleet
	csms   *autoCSMS
	store  string
}

func newAPIEnv(t *testing.T, csms *autoCSMS, store string, fleetMode bool, maxChargers int) *apiEnv {
	t.Helper()
	chargers := fleet.New(fleet.Options{
		ServerAddr:    strings.TrimPrefix(csms.server.URL, "http://"),
		MaxChargers:   maxChargers,
		Store:         persistence.NewFleetStore(store),
		WatchInterval: 20 * time.Millisecond,
		GenericErrors: fleetMode,
	})
	if err := chargers.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(chargers.Close)

	auth := middleware.NewAuthenticator(middleware.AuthConfig{Token: apiToken})
	router := NewRouter(auth)
	RegisterRoutes(router, RouteDependencies{
		Fleet:     chargers,
		Settings:  services.NewAppSettingsService(entities.AppSettings{}, nil),
		Auth:      auth,
		FleetMode: fleetMode,
		Version:   "test",
	})

	server := httptest.NewUnstartedServer(router)
	// Shorter than the stream lives, to prove it lifts the deadline.
	server.Config.WriteTimeout = 300 * time.Millisecond
	server.Start()
	t.Cleanup(server.Close)
	return &apiEnv{server: server, fleet: chargers, csms: csms, store: store}
}

func (e *apiEnv) do(t *testing.T, method, path, body string) (int, string) {
	t.Helper()
	request, _ := http.NewRequest(method, e.server.URL+path, strings.NewReader(body))
	request.Header.Set("Authorization", "Bearer "+apiToken)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer response.Body.Close()
	var content strings.Builder
	bufio.NewReader(response.Body).WriteTo(&content)
	return response.StatusCode, content.String()
}

func (e *apiEnv) expect(t *testing.T, method, path, body string, status int) string {
	t.Helper()
	actual, content := e.do(t, method, path, body)
	if actual != status {
		t.Fatalf("%s %s = %d, expected %d: %s", method, path, actual, status, content)
	}
	return content
}

func TestFleetLifecycle(t *testing.T) {
	store := filepath.Join(t.TempDir(), "fleet.json")
	env := newAPIEnv(t, newAutoCSMS(t), store, true, 2)

	content := env.expect(t, "POST", "/api/v2/chargers", `{"id":"CP1","ocppPassword":"charger-secret","connectors":3}`, 201)
	if strings.Contains(content, "charger-secret") || !strings.Contains(content, `"hasOcppPassword":true`) {
		t.Errorf("password handling: %s", content)
	}
	boot := env.csms.waitFor(t, "BootNotification")
	if boot["chargePointVendor"] != "NuCharge" {
		t.Errorf("boot payload %v", boot)
	}

	env.expect(t, "POST", "/api/v2/chargers", `{"id":"CP1"}`, 409)
	env.expect(t, "POST", "/api/v2/chargers", `{"id":"bad-id"}`, 400)
	env.expect(t, "POST", "/api/v2/chargers", `{"id":"CP2","connectors":5}`, 400)
	env.expect(t, "POST", "/api/v2/chargers", `{"id":"CP2","surprise":1}`, 400)
	env.expect(t, "POST", "/api/v2/chargers", `{"id":"CP2","vendor":"`+strings.Repeat("x", 2<<20)+`"}`, 413)
	env.expect(t, "POST", "/api/v2/chargers", `{"id":"CP2","autoConnect":false}`, 201)
	env.expect(t, "POST", "/api/v2/chargers", `{"id":"CP3"}`, 409)

	for _, path := range []string{"/api/v2/chargers", "/api/v2/chargers/CP1", "/api/v2/health", "/api/v2/info"} {
		if content := env.expect(t, "GET", path, "", 200); strings.Contains(content, "charger-secret") {
			t.Errorf("%s leaks the password", path)
		}
	}
	env.expect(t, "POST", "/api/v2/chargers/CP1/connectors/1/plug", "", 200)
	env.expect(t, "POST", "/api/v2/chargers/CP1/connectors/9/plug", "", 404)
	env.expect(t, "POST", "/api/v2/chargers/CP1/connectors/1/authorize", `{"idTg":"x"}`, 400)
	env.expect(t, "GET", "/api/v2/chargers/nope", "", 404)

	info, err := os.Stat(store)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("fleet.json mode: %v %v", info.Mode(), err)
	}

	// Fleet mode has no v1 default, settings, UI or OCPI routes.
	env.expect(t, "GET", "/api/v1/status", "", 404)
	env.expect(t, "GET", "/api/v1/settings", "", 404)
	env.expect(t, "GET", "/", "", 404)
	env.expect(t, "GET", "/ocpi/api/partners", "", 404)
	if health := env.expect(t, "GET", "/health", "", 200); strings.TrimSpace(health) != `{"status":"ok"}` {
		t.Errorf("health = %s", health)
	}
	response, err := http.Get(env.server.URL + "/api/v2/chargers")
	if err != nil || response.StatusCode != 401 {
		t.Fatalf("unauthenticated: %v %v", response, err)
	}

	env.fleet.Close()
	restored := newAPIEnv(t, newAutoCSMS(t), store, true, 2)
	if content := restored.expect(t, "GET", "/api/v2/chargers/CP1", "", 200); !strings.Contains(content, `"hasOcppPassword":true`) {
		t.Errorf("not restored: %s", content)
	}
	restored.expect(t, "DELETE", "/api/v2/chargers/CP2", "", 204)
	if data, _ := os.ReadFile(store); strings.Contains(string(data), "CP2") {
		t.Error("deleted charger still persisted")
	}
}

func TestChargeFromRemoteStartToStop(t *testing.T) {
	previousResolution := entities.MeterResolution
	entities.MeterResolution = 50 * time.Millisecond
	t.Cleanup(func() { entities.MeterResolution = previousResolution })

	env := newAPIEnv(t, newAutoCSMS(t), filepath.Join(t.TempDir(), "fleet.json"), true, 1)
	env.expect(t, "POST", "/api/v2/chargers", `{"id":"CP1","connectors":1}`, 201)
	env.csms.waitFor(t, "StatusNotification")

	env.expect(t, "PUT", "/api/v2/chargers/CP1/simulation", `{"transaction":{"preparingDurationSec":0}}`, 200)
	env.expect(t, "PUT", "/api/v2/chargers/CP1/simulation", `{"transaction":{"meterStepWh":-1}}`, 400)
	env.expect(t, "PUT", "/api/v2/chargers/CP1/connectors/1/charging", `{"powerKW":5000}`, 400)
	env.expect(t, "PUT", "/api/v2/chargers/CP1/connectors/1/charging",
		`{"powerKW":360,"startSoc":20,"pauseAtSoc":23,"meterIntervalSec":1,"batteryCapacityKWh":10}`, 200)

	env.csms.write("CP1", []any{2, "rs", "RemoteStartTransaction", map[string]any{"connectorId": 1, "idTag": "TAG"}})
	env.csms.waitFor(t, "StartTransaction")
	meter := env.csms.waitFor(t, "MeterValues")
	if meter["connectorId"] != float64(1) || meter["transactionId"] != float64(77) {
		t.Errorf("meter values %v", meter)
	}

	waitForView(t, env, `"status":"SuspendedEV"`)
	// Changing the profile and resuming continues the same transaction.
	env.expect(t, "PUT", "/api/v2/chargers/CP1/connectors/1/charging", `{"pauseAtSoc":0,"targetSoc":100}`, 200)
	env.expect(t, "POST", "/api/v2/chargers/CP1/connectors/1/resume", "", 200)
	waitForView(t, env, `"status":"Charging"`)

	env.csms.write("CP1", []any{2, "st", "RemoteStopTransaction", map[string]any{"transactionId": 77}})
	stop := env.csms.waitFor(t, "StopTransaction")
	if stop["meterStop"].(float64) <= 0 {
		t.Errorf("stop %v", stop)
	}

	content := env.expect(t, "GET", "/api/v2/chargers/CP1/logs?limit=1000", "", 200)
	var logs struct {
		Entries []fleet.LogView `json:"entries"`
	}
	if err := json.Unmarshal([]byte(content), &logs); err != nil || len(logs.Entries) < 5 {
		t.Fatalf("logs: %v %d", err, len(logs.Entries))
	}
	for i := 1; i < len(logs.Entries); i++ {
		if logs.Entries[i].Seq <= logs.Entries[i-1].Seq {
			t.Fatal("seq is not increasing")
		}
	}
	last := logs.Entries[len(logs.Entries)-1].Seq
	env.expect(t, "DELETE", "/api/v2/chargers/CP1/logs", "", 204)
	env.expect(t, "POST", "/api/v2/chargers/CP1/heartbeat", "", 200)
	env.csms.waitFor(t, "Heartbeat")
	content = env.expect(t, "GET", "/api/v2/chargers/CP1/logs", "", 200)
	if err := json.Unmarshal([]byte(content), &logs); err != nil || len(logs.Entries) == 0 || logs.Entries[0].Seq <= last {
		t.Errorf("seq restarted after clear: %s", content)
	}
}

func waitForView(t *testing.T, env *apiEnv, fragment string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(env.expect(t, "GET", "/api/v2/chargers/CP1", "", 200), fragment) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("charger never showed %s", fragment)
}

// sseStream reads "event:" names and ids from a stream.
func sseStream(t *testing.T, env *apiEnv, path, lastEventID string) (<-chan string, func()) {
	t.Helper()
	request, _ := http.NewRequest("GET", env.server.URL+path, nil)
	request.Header.Set("Authorization", "Bearer "+apiToken)
	if lastEventID != "" {
		request.Header.Set("Last-Event-ID", lastEventID)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil || response.StatusCode != 200 {
		t.Fatalf("stream: %v %v", response, err)
	}
	lines := make(chan string, 1000)
	go func() {
		defer close(lines)
		scanner := bufio.NewScanner(response.Body)
		id := ""
		for scanner.Scan() {
			line := scanner.Text()
			switch {
			case strings.HasPrefix(line, "id: "):
				id = strings.TrimPrefix(line, "id: ")
			case strings.HasPrefix(line, "event: "):
				lines <- id + " " + strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, ": heartbeat"):
				lines <- "heartbeat"
			}
		}
	}()
	return lines, func() { response.Body.Close() }
}

func waitEvent(t *testing.T, lines <-chan string, name string) int {
	t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		select {
		case line, ok := <-lines:
			if !ok {
				t.Fatalf("stream closed before %s", name)
			}
			if strings.HasSuffix(line, name) {
				var id int
				fmt.Sscan(line, &id)
				return id
			}
		case <-deadline:
			t.Fatalf("no %s event", name)
		}
	}
}

func TestEventStream(t *testing.T) {
	previousHeartbeat := sseHeartbeat
	sseHeartbeat = 100 * time.Millisecond
	t.Cleanup(func() { sseHeartbeat = previousHeartbeat })

	env := newAPIEnv(t, newAutoCSMS(t), filepath.Join(t.TempDir(), "fleet.json"), true, 5)
	lines, closeStream := sseStream(t, env, "/api/v2/events", "")
	defer closeStream()

	env.expect(t, "POST", "/api/v2/chargers", `{"id":"CP1"}`, 201)
	created := waitEvent(t, lines, "charger.created")
	waitEvent(t, lines, "ocpp.message")
	waitEvent(t, lines, "charger.state")

	// Outlives the server's WriteTimeout.
	time.Sleep(600 * time.Millisecond)
	env.expect(t, "DELETE", "/api/v2/chargers/CP1", "", 204)
	waitEvent(t, lines, "charger.deleted")
	waitEvent(t, lines, "heartbeat")

	resumed, closeResumed := sseStream(t, env, "/api/v2/events", fmt.Sprint(created))
	defer closeResumed()
	waitEvent(t, resumed, "charger.deleted")

	env.expect(t, "GET", "/api/v2/chargers/CP1/events", "", 404)
}

func TestPasswordIsRefusedOverPlaintext(t *testing.T) {
	chargers := fleet.New(fleet.Options{ServerAddr: "ws://csms.example.com"})
	t.Cleanup(chargers.Close)

	_, err := chargers.Create(entities.ChargerDefinition{ID: "CP1", OCPPPassword: "secret"})

	if err == nil {
		t.Fatal("expected the password to be refused over ws://")
	}
}
