package middleware

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

var (
	testToken = strings.Repeat("k", 32)
	okHandler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
)

func newAuth() *Authenticator {
	return NewAuthenticator(AuthConfig{Realm: "r", User: "admin", Pass: "a-long-password", Token: testToken})
}

func serve(handler http.Handler, method string, change func(*http.Request)) int {
	request := httptest.NewRequest(method, "http://sim.example.com/api/v2/chargers", nil)
	if change != nil {
		change(request)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder.Code
}

func basic(user, pass string) func(*http.Request) {
	return func(r *http.Request) { r.SetBasicAuth(user, pass) }
}

func header(name, value string) func(*http.Request) {
	return func(r *http.Request) { r.Header.Set(name, value) }
}

func TestRequire(t *testing.T) {
	tests := []struct {
		name     string
		change   func(*http.Request)
		expected int
	}{
		{"no credential", nil, 401},
		{"basic", basic("admin", "a-long-password"), 200},
		{"wrong password", basic("admin", "nope"), 401},
		{"wrong user", basic("root", "a-long-password"), 401},
		{"bearer", header("Authorization", "Bearer "+testToken), 200},
		{"wrong bearer", header("Authorization", "Bearer "+testToken+"x"), 401},
		{"token as password scheme", header("Authorization", "Token "+testToken), 401},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if actual := serve(newAuth().Require(okHandler), http.MethodGet, test.change); actual != test.expected {
				t.Errorf("status = %d, expected %d", actual, test.expected)
			}
		})
	}
}

func TestFailuresAreRateLimitedPerAddress(t *testing.T) {
	handler := newAuth().Require(okHandler)

	// Forging X-Forwarded-For must not reset the count.
	for i := 0; i < 10; i++ {
		serve(handler, http.MethodGet, func(r *http.Request) {
			r.SetBasicAuth("admin", "guess")
			r.Header.Set("X-Forwarded-For", strings.Repeat("1", i+1))
		})
	}

	if actual := serve(handler, http.MethodGet, basic("admin", "guess")); actual != http.StatusTooManyRequests {
		t.Errorf("the next failure = %d, expected 429", actual)
	}
	// A valid credential is never throttled: others share the address.
	if actual := serve(handler, http.MethodGet, basic("admin", "a-long-password")); actual != http.StatusOK {
		t.Errorf("valid password = %d, expected 200", actual)
	}
	if actual := serve(handler, http.MethodGet, header("Authorization", "Bearer "+testToken)); actual != http.StatusOK {
		t.Errorf("valid token = %d, expected 200", actual)
	}
	other := serve(handler, http.MethodGet, func(r *http.Request) {
		r.RemoteAddr = "198.51.100.7:1000"
		r.SetBasicAuth("admin", "a-long-password")
	})
	if other != http.StatusOK {
		t.Errorf("another address got %d", other)
	}
}

func TestCSRF(t *testing.T) {
	tests := []struct {
		name     string
		method   string
		change   func(*http.Request)
		expected int
	}{
		{"read from anywhere", http.MethodGet, header("Origin", "https://evil.example"), 200},
		{"same origin", http.MethodPost, header("Origin", "http://sim.example.com"), 200},
		{"no origin (curl)", http.MethodPost, nil, 200},
		{"other origin", http.MethodPost, header("Origin", "https://evil.example"), 403},
		{"opaque origin", http.MethodPost, header("Origin", "null"), 403},
		{"other referer", http.MethodDelete, header("Referer", "https://evil.example/page"), 403},
		{"bearer is exempt", http.MethodPost, func(r *http.Request) {
			r.Header.Set("Origin", "https://evil.example")
			r.Header.Set("Authorization", "Bearer "+testToken)
		}, 200},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if actual := serve(newAuth().CSRF(okHandler), test.method, test.change); actual != test.expected {
				t.Errorf("status = %d, expected %d", actual, test.expected)
			}
		})
	}
}

func TestWithoutAuthOnlyLoopbackHostsAreServed(t *testing.T) {
	handler := NewAuthenticator(AuthConfig{}).LoopbackHostOnly("/ocpi/p/")(okHandler)

	for host, expected := range map[string]int{
		"localhost:8080": 200, "127.0.0.1": 200, "[::1]:8080": 200,
		"attacker.example:8080": 403,
	} {
		if actual := serve(handler, http.MethodGet, func(r *http.Request) { r.Host = host }); actual != expected {
			t.Errorf("host %s: status = %d, expected %d", host, actual, expected)
		}
	}
}

func TestSecurityHeaders(t *testing.T) {
	recorder := httptest.NewRecorder()
	SecurityHeaders(okHandler).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/v2/info", nil))

	for name, expected := range map[string]string{
		"X-Content-Type-Options": "nosniff",
		"X-Frame-Options":        "DENY",
		"Referrer-Policy":        "no-referrer",
		"Cache-Control":          "no-store",
	} {
		if actual := recorder.Header().Get(name); actual != expected {
			t.Errorf("%s = %q", name, actual)
		}
	}
	if csp := recorder.Header().Get("Content-Security-Policy"); strings.Contains(csp, "unsafe-inline") {
		t.Errorf("csp = %q", csp)
	}
	if recorder.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Error("CORS headers must be gone")
	}
}
