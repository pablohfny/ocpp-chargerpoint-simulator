package messaging

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
)

// ErrPlaintextPassword is returned when a charger password would travel over an
// unencrypted connection to a host that is not this machine.
var ErrPlaintextPassword = errors.New("refusing to send the OCPP password over ws:// to a non-loopback host; use wss:// or set OCPP_ALLOW_PLAINTEXT_AUTH=true on private networks")

// ParseEndpoint turns the configured server address and a charger id into the
// URL to dial. The address is either a full ws:// or wss:// URL, whose path is
// kept as a prefix, or a bare host:port, which means ws://.
//
// Errors never echo the address, which may carry credentials.
func ParseEndpoint(serverAddr, chargerID string) (*url.URL, error) {
	address := strings.TrimSpace(serverAddr)
	if address == "" {
		return nil, errors.New("server address is empty")
	}
	if !strings.Contains(address, "://") {
		address = "ws://" + address
	}

	parsed, err := url.Parse(address)
	if err != nil {
		return nil, errors.New("server address is not a valid URL")
	}
	if parsed.Scheme != "ws" && parsed.Scheme != "wss" {
		return nil, fmt.Errorf("server address must use ws:// or wss://")
	}
	if parsed.Host == "" {
		return nil, errors.New("server address has no host")
	}
	if parsed.User != nil {
		return nil, errors.New("server address must not embed credentials")
	}
	if chargerID == "" {
		return nil, errors.New("charger id is empty")
	}

	// Appended as one escaped segment, so an id can never change the path.
	prefix := strings.TrimRight(parsed.EscapedPath(), "/")
	raw := prefix + "/" + url.PathEscape(chargerID)
	path, err := url.PathUnescape(raw)
	if err != nil {
		return nil, errors.New("server address has an invalid path")
	}
	parsed.Path = path
	parsed.RawPath = raw
	parsed.Fragment = ""
	return parsed, nil
}

// CheckPasswordTransport refuses to expose a password on an unencrypted link.
func CheckPasswordTransport(endpoint *url.URL, password string, allowPlaintext bool) error {
	if password == "" || endpoint.Scheme == "wss" || allowPlaintext || IsLoopbackHost(endpoint.Hostname()) {
		return nil
	}
	return ErrPlaintextPassword
}

// IsLoopbackHost reports whether a host name or IP stays on this machine.
func IsLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
