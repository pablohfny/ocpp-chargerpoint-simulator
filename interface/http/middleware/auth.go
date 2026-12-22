// Package middleware protects the control plane.
package middleware

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"EV-Client-Simulator/infrastructure/messaging"
)

// AuthConfig lists the accepted credentials. An empty value disables a method.
type AuthConfig struct {
	Realm      string
	User       string
	Pass       string
	Token      string
	TrustProxy bool
}

// Authenticator checks basic and bearer credentials and slows down guessing.
type Authenticator struct {
	config  AuthConfig
	Limiter *FailureLimiter
}

// NewAuthenticator builds the authenticator.
func NewAuthenticator(config AuthConfig) *Authenticator {
	return &Authenticator{
		config:  config,
		Limiter: NewFailureLimiter(10, time.Minute, config.TrustProxy),
	}
}

// Enabled reports whether any credential is required.
func (a *Authenticator) Enabled() bool { return a.config.User != "" || a.config.Token != "" }

// Kinds names the enabled methods.
func (a *Authenticator) Kinds() []string {
	kinds := []string{}
	if a.config.User != "" {
		kinds = append(kinds, "basic")
	}
	if a.config.Token != "" {
		kinds = append(kinds, "bearer")
	}
	return kinds
}

// equal compares secrets in constant time, their lengths included.
func equal(given, want string) bool {
	a, b := sha256.Sum256([]byte(given)), sha256.Sum256([]byte(want))
	return subtle.ConstantTimeCompare(a[:], b[:]) == 1
}

func hasBearer(r *http.Request) bool {
	scheme, _, found := strings.Cut(r.Header.Get("Authorization"), " ")
	return found && strings.EqualFold(scheme, "Bearer")
}

// ValidBearer reports whether the request carries the service token.
func (a *Authenticator) ValidBearer(r *http.Request) bool {
	if a.config.Token == "" {
		return false
	}
	scheme, token, found := strings.Cut(r.Header.Get("Authorization"), " ")
	return found && strings.EqualFold(scheme, "Bearer") && equal(token, a.config.Token)
}

func (a *Authenticator) validBasic(r *http.Request) bool {
	if a.config.User == "" {
		return false
	}
	user, pass, ok := r.BasicAuth()
	if !ok {
		return false
	}
	userMatch, passMatch := equal(user, a.config.User), equal(pass, a.config.Pass)
	return userMatch && passMatch
}

// Require rejects requests without a valid credential.
func (a *Authenticator) Require(next http.Handler) http.Handler {
	if !a.Enabled() {
		return next
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Only a presented credential is an attempt. A valid one is always
		// served, though slowed when others behind its address keep failing.
		if r.Header.Get("Authorization") != "" {
			ok, evaluated := a.Limiter.Evaluate(r, func() bool { return a.ValidBearer(r) || a.validBasic(r) })
			if !evaluated {
				w.Header().Set("Retry-After", "1")
				WriteError(w, http.StatusTooManyRequests, "RATE_LIMITED", "too many authentication attempts waiting")
				return
			}
			if ok {
				next.ServeHTTP(w, r)
				return
			}
		}

		if a.config.User != "" {
			w.Header().Set("WWW-Authenticate", `Basic realm="`+a.config.Realm+`", charset="UTF-8"`)
		} else {
			w.Header().Set("WWW-Authenticate", "Bearer")
		}
		// The v1 API and the UI have always answered plain text.
		if strings.HasPrefix(r.URL.Path, "/api/v2") {
			WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required")
			return
		}
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
	})
}

// CSRF refuses cross-origin state changes. Browsers attach basic credentials on
// their own, so the origin has to match. A bearer header is never ambient and
// cannot be set across origins without a preflight we do not grant. The token is
// not checked here: that would answer guesses outside the limiter.
func (a *Authenticator) CSRF(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet || r.Method == http.MethodHead || hasBearer(r) {
			next.ServeHTTP(w, r)
			return
		}

		source := r.Header.Get("Origin")
		if source == "" {
			source = r.Header.Get("Referer")
		}
		if source != "" {
			parsed, err := url.Parse(source)
			if err != nil || !strings.EqualFold(parsed.Host, r.Host) {
				WriteError(w, http.StatusForbidden, "CROSS_ORIGIN", "cross-origin requests are not allowed")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// LoopbackHostOnly guards a server without credentials against DNS rebinding,
// where a web page points its own name at 127.0.0.1. Paths under an exempt
// prefix carry their own authentication.
func (a *Authenticator) LoopbackHostOnly(exempt ...string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		if a.Enabled() {
			return next
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			for _, prefix := range exempt {
				if strings.HasPrefix(r.URL.Path, prefix) {
					next.ServeHTTP(w, r)
					return
				}
			}
			host, _, err := net.SplitHostPort(r.Host)
			if err != nil {
				host = strings.Trim(r.Host, "[]")
			}
			if !messaging.IsLoopbackHost(host) {
				WriteError(w, http.StatusForbidden, "HOST_NOT_ALLOWED", "without authentication only loopback host names are served")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// WriteError writes the API error envelope.
func WriteError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": code, "message": message}})
}

// FailureLimiter counts failed authentications per remote address. An address
// over the limit is not refused, which would lock out whoever shares it, nor
// answered differently, which would tell a guesser what worked: its attempts
// are evaluated one at a time, each after a delay.
type FailureLimiter struct {
	mu         sync.Mutex
	failures   map[string][]time.Time
	queues     map[string]*addressQueue
	queued     int
	limit      int
	window     time.Duration
	delay      time.Duration
	trustProxy bool
}

// addressQueue holds the requests of one address over the limit.
type addressQueue struct {
	turn chan struct{}
	size int
}

const (
	maxTrackedAddresses = 10000

	tarpitDelay = time.Second
	// Ten seconds of queue stays inside the server's write timeout.
	maxQueuedPerAddress = 10
	maxQueued           = 200
)

// NewFailureLimiter slows an address down after limit failures within window.
func NewFailureLimiter(limit int, window time.Duration, trustProxy bool) *FailureLimiter {
	return &FailureLimiter{
		failures:   make(map[string][]time.Time),
		queues:     make(map[string]*addressQueue),
		limit:      limit,
		window:     window,
		delay:      tarpitDelay,
		trustProxy: trustProxy,
	}
}

func (l *FailureLimiter) address(r *http.Request) string {
	if l.trustProxy {
		// The right-most entry is the one our own proxy appended.
		values := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
		if last := strings.TrimSpace(values[len(values)-1]); last != "" {
			return last
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func (l *FailureLimiter) recent(address string, now time.Time) []time.Time {
	kept := l.failures[address][:0]
	for _, at := range l.failures[address] {
		if now.Sub(at) < l.window {
			kept = append(kept, at)
		}
	}
	if len(kept) == 0 {
		delete(l.failures, address)
		return nil
	}
	l.failures[address] = kept
	return kept
}

func (l *FailureLimiter) failLocked(address string) {
	now := time.Now()
	if len(l.failures) >= maxTrackedAddresses {
		for other := range l.failures {
			l.recent(other, now)
		}
		if len(l.failures) >= maxTrackedAddresses {
			clear(l.failures)
		}
	}
	failures := append(l.recent(address, now), now)
	// Only the last ones decide whether the address is over the limit.
	if len(failures) > l.limit {
		failures = failures[len(failures)-l.limit:]
	}
	l.failures[address] = failures
}

// Evaluate runs a credential check for the request's address and counts its
// failure. evaluated is false when the check did not run: the queue of an
// address over the limit is full, or the request was cancelled while waiting.
func (l *FailureLimiter) Evaluate(r *http.Request, check func() bool) (ok, evaluated bool) {
	address := l.address(r)

	l.mu.Lock()
	if len(l.recent(address, time.Now())) < l.limit {
		// Checked and counted in one step, so a burst cannot outrun the count.
		defer l.mu.Unlock()
		if ok = check(); !ok {
			l.failLocked(address)
		}
		return ok, true
	}
	queue := l.queues[address]
	if queue == nil {
		queue = &addressQueue{turn: make(chan struct{}, 1)}
	}
	if queue.size >= maxQueuedPerAddress || l.queued >= maxQueued {
		l.mu.Unlock()
		return false, false
	}
	l.queues[address] = queue
	queue.size++
	l.queued++
	l.mu.Unlock()

	defer func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.queued--
		if queue.size--; queue.size == 0 {
			delete(l.queues, address)
		}
	}()

	select {
	case queue.turn <- struct{}{}:
	case <-r.Context().Done():
		return false, false
	}
	defer func() { <-queue.turn }()

	select {
	case <-time.After(l.delay):
	case <-r.Context().Done():
		return false, false
	}

	if ok = check(); !ok {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.failLocked(address)
	}
	return ok, true
}
