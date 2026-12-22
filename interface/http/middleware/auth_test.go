package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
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

const testDelay = 100 * time.Millisecond

// overLimit returns a protected handler whose test address used up its attempts.
func overLimit(t *testing.T) (*Authenticator, http.Handler) {
	t.Helper()
	auth := newAuth()
	auth.Limiter.delay = testDelay
	handler := auth.Require(okHandler)
	for i := 0; i < 10; i++ {
		// Forging X-Forwarded-For must not reset the count.
		status := serve(handler, http.MethodGet, func(r *http.Request) {
			r.SetBasicAuth("admin", "guess")
			r.Header.Set("X-Forwarded-For", strings.Repeat("1", i+1))
		})
		if status != http.StatusUnauthorized {
			t.Fatalf("failure %d = %d", i, status)
		}
	}
	return auth, handler
}

func timed(handler http.Handler, change func(*http.Request)) (int, time.Duration) {
	started := time.Now()
	status := serve(handler, http.MethodGet, change)
	return status, time.Since(started)
}

func TestOverLimitAddressIsSlowedNotRefused(t *testing.T) {
	_, handler := overLimit(t)

	for name, test := range map[string]struct {
		change   func(*http.Request)
		expected int
	}{
		"wrong password": {basic("admin", "guess"), 401},
		"valid password": {basic("admin", "a-long-password"), 200},
		"valid token":    {header("Authorization", "Bearer "+testToken), 200},
	} {
		status, took := timed(handler, test.change)
		if status != test.expected || took < testDelay {
			t.Errorf("%s = %d after %v", name, status, took)
		}
	}

	other := func(r *http.Request) {
		r.RemoteAddr = "198.51.100.7:1000"
		r.SetBasicAuth("admin", "a-long-password")
	}
	if status, took := timed(handler, other); status != 200 || took >= testDelay {
		t.Errorf("another address = %d after %v", status, took)
	}
}

// burst sends concurrent wrong guesses and counts the answers.
func burst(handler http.Handler, count int) map[int]int {
	var mu sync.Mutex
	var group sync.WaitGroup
	answers := map[int]int{}
	for i := 0; i < count; i++ {
		group.Add(1)
		go func() {
			defer group.Done()
			status := serve(handler, http.MethodGet, basic("admin", "guess"))
			mu.Lock()
			defer mu.Unlock()
			answers[status]++
		}()
	}
	group.Wait()
	return answers
}

func TestOverLimitEvaluationsAreSerialized(t *testing.T) {
	_, handler := overLimit(t)
	started := time.Now()

	answers := burst(handler, 5)

	if took := time.Since(started); answers[401] != 5 || took < 5*testDelay {
		t.Errorf("%v in %v", answers, took)
	}
}

func TestTheQueueIsBounded(t *testing.T) {
	_, handler := overLimit(t)

	answers := burst(handler, maxQueuedPerAddress+15)

	if answers[401] != maxQueuedPerAddress || answers[429] != 15 {
		t.Errorf("answers = %v", answers)
	}
}

func TestABurstCannotOutrunTheCount(t *testing.T) {
	auth := newAuth()
	auth.Limiter.delay = testDelay
	handler := auth.Require(okHandler)
	started := time.Now()

	answers := burst(handler, 10+maxQueuedPerAddress+20)

	// Ten answered at once, the queue one per delay, the rest not evaluated.
	if answers[401] != 10+maxQueuedPerAddress || answers[429] != 20 || time.Since(started) < maxQueuedPerAddress*testDelay {
		t.Errorf("%v in %v", answers, time.Since(started))
	}
}

func TestACancelledRequestLeavesTheQueue(t *testing.T) {
	auth, handler := overLimit(t)
	auth.Limiter.delay = time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int)
	go func() {
		done <- serve(handler, http.MethodGet, func(r *http.Request) {
			r.SetBasicAuth("admin", "a-long-password")
			*r = *r.WithContext(ctx)
		})
	}()

	cancel()

	select {
	case status := <-done:
		if status == 200 {
			t.Error("a cancelled request must not be served")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the request stayed in the queue")
	}
	auth.Limiter.mu.Lock()
	defer auth.Limiter.mu.Unlock()
	if auth.Limiter.queued != 0 || len(auth.Limiter.queues) != 0 {
		t.Errorf("queue not released: %d", auth.Limiter.queued)
	}
}

// The origin check must not tell a right token from a wrong one for free.
func TestOriginCheckIsNoTokenOracle(t *testing.T) {
	auth := newAuth()
	handler := auth.CSRF(auth.Require(okHandler))

	wrong := serve(handler, http.MethodPost, func(r *http.Request) {
		r.Header.Set("Origin", "https://evil.example")
		r.Header.Set("Authorization", "Bearer guess")
	})

	if wrong != http.StatusUnauthorized {
		t.Errorf("wrong token from a foreign origin = %d, expected the limited 401", wrong)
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
