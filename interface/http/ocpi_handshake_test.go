package http

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"EV-Client-Simulator/app/domain/abstracts"
	"EV-Client-Simulator/app/domain/entities"
	"EV-Client-Simulator/app/services"
	infrastructure_http "EV-Client-Simulator/infrastructure/http"
	"EV-Client-Simulator/infrastructure/persistence"

	"github.com/go-chi/chi/v5"
)

const (
	mockTokenA = "token-a-preapproved"
	mockTokenC = "token-c-issued-by-cpo"
)

// fakeCPO behaves like a platform during registration and pulls.
type fakeCPO struct {
	server *httptest.Server
	// simulator is where the callbacks of the registration go.
	simulator      http.Handler
	tokenB         string
	callbackStatus int
	authorizations []string
}

func newFakeCPO(t *testing.T) *fakeCPO {
	t.Helper()
	cpo := &fakeCPO{}
	envelope := func(w http.ResponseWriter, data any) {
		writeJSON(w, http.StatusOK, map[string]any{"data": data, "status_code": 1000, "timestamp": "2026-01-01T00:00:00Z"})
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/ocpi/versions", func(w http.ResponseWriter, _ *http.Request) {
		envelope(w, []map[string]string{{"version": "2.2.1", "url": cpo.server.URL + "/ocpi/2.2.1"}})
	})
	mux.HandleFunc("/ocpi/2.2.1", func(w http.ResponseWriter, _ *http.Request) {
		endpoint := func(identifier, role string) map[string]string {
			return map[string]string{"identifier": identifier, "role": role, "url": cpo.server.URL + "/ocpi/2.2.1/" + identifier}
		}
		envelope(w, map[string]any{"version": "2.2.1", "endpoints": []any{
			endpoint("credentials", "RECEIVER"), endpoint("locations", "SENDER"), endpoint("commands", "RECEIVER"),
		}})
	})
	mux.HandleFunc("/ocpi/2.2.1/credentials", func(w http.ResponseWriter, r *http.Request) {
		cpo.authorizations = append(cpo.authorizations, r.Method+" "+r.Header.Get("Authorization"))
		if r.Method != http.MethodDelete {
			var body struct {
				Token string `json:"token"`
				URL   string `json:"url"`
			}
			raw, _ := io.ReadAll(r.Body)
			json.Unmarshal(raw, &body)
			cpo.tokenB = body.Token

			// Call the eMSP back before answering, as platforms do.
			callback := httptest.NewRequest(http.MethodGet, strings.TrimPrefix(body.URL, "http://sim.example.com"), nil)
			callback.Header.Set("Authorization", "Token "+base64.StdEncoding.EncodeToString([]byte(body.Token)))
			recorder := httptest.NewRecorder()
			cpo.simulator.ServeHTTP(recorder, callback)
			cpo.callbackStatus = recorder.Code
		}
		envelope(w, map[string]any{"token": mockTokenC, "url": cpo.server.URL + "/ocpi/versions",
			"roles": []map[string]any{{"role": "CPO", "country_code": "BR", "party_id": "CPO"}}})
	})
	mux.HandleFunc("/ocpi/2.2.1/locations", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("offset") == "" {
			w.Header().Set("Link", "<"+cpo.server.URL+"/ocpi/2.2.1/locations?offset=1>; rel=\"next\"")
			envelope(w, []map[string]string{{"id": "LOC1"}})
			return
		}
		// A link to another host must not receive the token.
		w.Header().Set("Link", `<http://elsewhere.example/x>; rel="next"`)
		envelope(w, []map[string]string{{"id": "LOC2"}})
	})
	cpo.server = httptest.NewServer(mux)
	t.Cleanup(cpo.server.Close)
	return cpo
}

func newHandshakeEnv(t *testing.T) (*ocpiTestEnv, *fakeCPO) {
	t.Helper()
	cpo := newFakeCPO(t)
	dir := t.TempDir()
	partners := services.NewOCPIPartnerService(persistence.NewOCPIPartnerStore(filepath.Join(dir, "partners.json")))
	events := services.NewOCPIEventService(persistence.NewOCPIEventLog(filepath.Join(dir, "events.jsonl")))
	client := infrastructure_http.NewOCPIClient()
	router := chi.NewRouter()
	RegisterOCPIRoutes(router, OCPIDependencies{
		Partners:  partners,
		Events:    events,
		Commands:  services.NewOCPICommandService(partners, events, client),
		Handshake: services.NewOCPIHandshakeService(partners, events, client),
		Settings:  services.NewAppSettingsService(entities.AppSettings{PublicBaseURL: "http://sim.example.com"}, nil),
	})
	cpo.simulator = router
	return &ocpiTestEnv{router: router, partners: partners, events: events}, cpo
}

func TestHandshakeRegisterPullAndUnregister(t *testing.T) {
	env, cpo := newHandshakeEnv(t)
	expect := func(method, path, body string, status int) string {
		t.Helper()
		response := env.do(t, method, "/ocpi/api/partners"+path, "", body)
		if response.Code != status {
			t.Fatalf("%s %s = %d, expected %d: %s", method, path, response.Code, status, response.Body)
		}
		return response.Body.String()
	}

	created := expect("POST", "", `{"slug":"emsp","name":"EMSP","partyId":"EMS","countryCode":"BR","ocpiBaseUrl":"`+cpo.server.URL+`"}`, 201)
	if !strings.Contains(created, `"tokenExpected":"****`) {
		t.Errorf("create must mask: %s", created)
	}
	expect("POST", "/emsp/pull/locations", "", 409)
	expect("PUT", "/emsp/handshake/register", "", 409)
	expect("POST", "/emsp/handshake/versions", "", 400) // no token yet
	expect("POST", "/emsp/handshake/register", `{}`, 400)

	registered := expect("POST", "/emsp/handshake/register", `{"tokenA":"`+mockTokenA+`"}`, 200)
	if !strings.Contains(registered, `"status":"registered"`) || !strings.Contains(registered, "locations") {
		t.Errorf("register = %s", registered)
	}
	if cpo.callbackStatus != http.StatusOK {
		t.Errorf("token B was not accepted during registration: %d", cpo.callbackStatus)
	}
	expected := "POST Token " + base64.StdEncoding.EncodeToString([]byte(mockTokenA))
	if cpo.authorizations[0] != expected {
		t.Errorf("authorization = %q", cpo.authorizations[0])
	}

	stored, _ := env.partners.Get("emsp")
	if stored.TokenToCallUs != mockTokenC || stored.TokenExpected != cpo.tokenB || len(cpo.tokenB) != 64 {
		t.Fatal("tokens C and B were not stored")
	}

	for _, path := range []string{"", "/emsp", "/emsp/events"} {
		body := expect("GET", path, "", 200)
		if strings.Contains(body, mockTokenC) || strings.Contains(body, cpo.tokenB) || strings.Contains(body, mockTokenA) {
			t.Errorf("GET %s leaks a token", path)
		}
	}
	revealed := env.do(t, "POST", "/ocpi/api/partners/emsp/reveal-tokens", "", "")
	if !strings.Contains(revealed.Body.String(), mockTokenC) || revealed.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("reveal = %s %v", revealed.Body, revealed.Header())
	}

	// Saving the masked form back keeps the tokens and the handshake.
	expect("PUT", "/emsp", expect("GET", "/emsp", "", 200), 200)
	if after, _ := env.partners.Get("emsp"); after.TokenToCallUs != mockTokenC || after.Handshake == nil {
		t.Error("a masked update lost data")
	}

	pulled := expect("POST", "/emsp/pull/locations", `{"limit":1}`, 200)
	if !strings.Contains(pulled, `"count":2`) || !strings.Contains(pulled, "LOC2") || !strings.Contains(pulled, `"truncated":false`) {
		t.Errorf("pull = %s", pulled)
	}
	expect("POST", "/emsp/pull/tokens", "", 404)

	// Callbacks need the current token B, not the control API credentials.
	if response := env.do(t, "GET", "/ocpi/p/emsp/2.2.1", "Token wrong", ""); response.Code != 401 {
		t.Errorf("callback with a wrong token = %d", response.Code)
	}
	details := env.do(t, "GET", "/ocpi/p/emsp/2.2.1", "Token "+cpo.tokenB, "")
	if details.Code != 200 || !strings.Contains(details.Body.String(), "/ocpi/p/emsp/receiver/2.2.1/cdrs") {
		t.Errorf("details = %d %s", details.Code, details.Body)
	}

	oldTokenB := cpo.tokenB
	expect("PUT", "/emsp/handshake/register", "", 200)
	if cpo.tokenB == oldTokenB {
		t.Error("PUT must rotate token B")
	}
	expect("DELETE", "/emsp/handshake", "", 200)
	if after, _ := env.partners.Get("emsp"); after.TokenToCallUs != "" || after.Handshake != nil || after.TokenExpected == cpo.tokenB {
		t.Error("tokens survived the unregistration")
	}
}

func TestOCPIClientIsBounded(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redirect":
			http.Redirect(w, r, "/elsewhere", http.StatusFound)
		case "/elsewhere":
			t.Error("the redirect was followed")
		case "/big":
			w.Write(make([]byte, 3<<20))
		case "/raw":
			if r.Header.Get("Authorization") != "Token plain" || r.Header.Get("X-Request-ID") == "" ||
				r.Header.Get("OCPI-from-party-id") != "EMS" {
				t.Errorf("headers %v", r.Header)
			}
		}
	}))
	defer server.Close()
	client := infrastructure_http.NewOCPIClient()

	redirected, err := client.Do(abstracts.OCPIRequest{Method: "GET", URL: server.URL + "/redirect"})
	if err != nil || redirected.StatusCode != http.StatusFound {
		t.Errorf("redirect: %v %v", redirected, err)
	}
	if _, err := client.Do(abstracts.OCPIRequest{Method: "GET", URL: server.URL + "/big"}); err == nil {
		t.Error("an oversized response must fail")
	}
	if _, err := client.Do(abstracts.OCPIRequest{Method: "GET", URL: server.URL + "/raw",
		Token: "plain", RawToken: true, FromParty: "EMS"}); err != nil {
		t.Error(err)
	}
}
