package http

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"EV-Client-Simulator/app/domain/entities"
	"EV-Client-Simulator/app/services"
	"EV-Client-Simulator/infrastructure/persistence"
	"EV-Client-Simulator/interface/http/middleware"

	"github.com/go-chi/chi/v5"
)

func TestReceiverFailuresDoNotLockTheOperator(t *testing.T) {
	dir := t.TempDir()
	partners := services.NewOCPIPartnerService(persistence.NewOCPIPartnerStore(filepath.Join(dir, "partners.json")))
	events := services.NewOCPIEventService(nil)
	auth := middleware.NewAuthenticator(middleware.AuthConfig{User: "admin", Pass: "a-long-password"})
	router := chi.NewRouter()
	RegisterOCPIRoutes(router, OCPIDependencies{
		Partners:  partners,
		Events:    events,
		Commands:  services.NewOCPICommandService(partners, events, &mockCommandClient{}),
		Settings:  services.NewAppSettingsService(entities.AppSettings{}, nil),
		BasicAuth: auth.Require,
	})
	if _, err := partners.Create(entities.OCPIPartner{Slug: "p", Name: "P", PartyID: "PPP", CountryCode: "BR",
		TokenExpected: "right", OCPIBaseURL: "http://x", PublicBaseURL: "http://y"}); err != nil {
		t.Fatal(err)
	}
	serve := func(method, path, authorization, body string) int {
		request := httptest.NewRequest(method, path, strings.NewReader(body))
		request.Header.Set("Authorization", authorization)
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		return recorder.Code
	}

	last := 0
	for i := 0; i < 12; i++ {
		last = serve(http.MethodPost, "/ocpi/p/p/receiver/2.2.1/cdrs", "Token wrong", `{}`)
	}

	// Over the limit the answer stays 401: only slower.
	if last != http.StatusUnauthorized {
		t.Errorf("guessing the OCPI token = %d, expected 401", last)
	}
	started := time.Now()
	if actual := serve(http.MethodPost, "/ocpi/p/p/receiver/2.2.1/cdrs", "Token wrong", `{}`); actual != http.StatusUnauthorized || time.Since(started) < time.Second {
		t.Errorf("over the limit = %d after %v", actual, time.Since(started))
	}
	if actual := serve(http.MethodGet, "/ocpi/api/partners", "Basic d3Jvbmc6d3Jvbmc=", ""); actual != http.StatusUnauthorized {
		t.Errorf("control API shares the receiver limiter: %d", actual)
	}
	if actual := serve(http.MethodPost, "/ocpi/p/p/receiver/2.2.1/cdrs", "Token right", `{}`); actual != http.StatusOK {
		t.Errorf("the right token = %d, expected 200", actual)
	}
	big := `{"x":"` + strings.Repeat("a", 2<<20) + `"}`
	if actual := serve(http.MethodPost, "/ocpi/p/p/receiver/2.2.1/cdrs", "Token right", big); actual != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized push = %d, expected 413", actual)
	}
}

func TestOCPPFieldLengthsAreEnforcedByTheAPI(t *testing.T) {
	env := newAPIEnv(t, newAutoCSMS(t), filepath.Join(t.TempDir(), "fleet.json"), true, 1)
	env.expect(t, "POST", "/api/v2/chargers", `{"id":"CP1"}`, 201)
	long := func(n int) string { return strings.Repeat("x", n) }
	base := "/api/v2/chargers/CP1"

	for _, request := range []struct{ method, path, body string }{
		{"POST", "/connectors/1/authorize", `{"idTag":"` + long(21) + `"}`},
		{"POST", "/connectors/1/start", `{"idTag":"` + long(21) + `"}`},
		{"POST", "/connectors/1/reserve", `{"reservationId":1,"idTag":"` + long(21) + `","expiryMinutes":5}`},
		{"POST", "/connectors/1/fault", `{"errorCode":"OtherError","info":"` + long(51) + `"}`},
		{"POST", "/connectors/1/fault", `{"errorCode":"OtherError","vendorErrorCode":"` + long(51) + `"}`},
		{"POST", "/ocpp/trigger/authorize", `{"idTag":"` + long(21) + `"}`},
		{"POST", "/ocpp/trigger/start-transaction", `{"idTag":"` + long(21) + `"}`},
		{"PUT", "/ocpp-config", `{"key":"HeartbeatInterval","value":"` + long(501) + `"}`},
		{"PUT", "/simulation", `{"transaction":{"finalSOCBehavior":"` + long(21) + `"}}`},
	} {
		if status, content := env.do(t, request.method, base+request.path, request.body); status != 400 {
			t.Errorf("%s %s = %d %.200s", request.method, request.path, status, content)
		}
	}
	env.expect(t, "POST", base+"/connectors/1/authorize", `{"idTag":"`+long(20)+`"}`, 200)
}

func TestFleetModeHidesConnectionDetails(t *testing.T) {
	env := newAPIEnv(t, newAutoCSMS(t), filepath.Join(t.TempDir(), "fleet.json"), true, 1)
	env.csms.server.Close()
	env.expect(t, "POST", "/api/v2/chargers", `{"id":"CP1"}`, 201)

	waitForView(t, env, `"lastError":"refused"`)

	if content := env.expect(t, "GET", "/api/v2/health", "", 200); strings.Contains(content, "127.0.0.1") {
		t.Errorf("health leaks the address: %s", content)
	}
}
