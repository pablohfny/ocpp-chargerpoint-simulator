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
		// A valid credential is served whatever others behind the same address
		// did. Only failures are counted and limited.
		if a.ValidBearer(r) || a.validBasic(r) {
			next.ServeHTTP(w, r)
			return
		}

		if r.Header.Get("Authorization") != "" {
			if a.Limiter.Blocked(r) {
				w.Header().Set("Retry-After", "60")
				WriteError(w, http.StatusTooManyRequests, "RATE_LIMITED", "too many failed authentication attempts")
				return
			}
			a.Limiter.Fail(r)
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
// their own, so the origin has to match; bearer tokens are never ambient.
func (a *Authenticator) CSRF(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet || r.Method == http.MethodHead || a.ValidBearer(r) {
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

// FailureLimiter counts failed authentications per remote address.
type FailureLimiter struct {
	mu         sync.Mutex
	failures   map[string][]time.Time
	limit      int
	window     time.Duration
	trustProxy bool
}

const maxTrackedAddresses = 10000

// NewFailureLimiter blocks an address after limit failures within window.
func NewFailureLimiter(limit int, window time.Duration, trustProxy bool) *FailureLimiter {
	return &FailureLimiter{failures: make(map[string][]time.Time), limit: limit, window: window, trustProxy: trustProxy}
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

// Blocked reports whether the address used up its attempts.
func (l *FailureLimiter) Blocked(r *http.Request) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.recent(l.address(r), time.Now())) >= l.limit
}

// Fail records one failed attempt.
func (l *FailureLimiter) Fail(r *http.Request) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	address := l.address(r)
	if len(l.failures) >= maxTrackedAddresses {
		for other := range l.failures {
			l.recent(other, now)
		}
		if len(l.failures) >= maxTrackedAddresses {
			clear(l.failures)
		}
	}
	l.failures[address] = append(l.recent(address, now), now)
}
