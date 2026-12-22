package messaging

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"strings"
	"syscall"

	"github.com/gorilla/websocket"
)

// Categories of a connection failure. They say what went wrong without naming
// hosts or addresses.
const (
	CategoryUnreachable  = "unreachable"
	CategoryRefused      = "refused"
	CategoryTLS          = "tls"
	CategoryAuthRejected = "auth-rejected"
	CategoryTimeout      = "timeout"
	CategoryProtocol     = "protocol"
)

// categorized is an error whose category was settled where it happened.
type categorized struct {
	category string
	err      error
}

func (e *categorized) Error() string { return e.err.Error() }
func (e *categorized) Unwrap() error { return e.err }

// Category classifies a connection error.
func Category(err error) string {
	var known *categorized
	var certificate *tls.CertificateVerificationError
	var authority x509.UnknownAuthorityError
	var record tls.RecordHeaderError
	var network net.Error
	var closed *websocket.CloseError

	switch {
	case errors.As(err, &known):
		return known.category
	case errors.Is(err, ErrPlaintextPassword), errors.As(err, &certificate), errors.As(err, &authority),
		errors.As(err, &record), strings.Contains(err.Error(), "tls: "):
		return CategoryTLS
	case errors.Is(err, syscall.ECONNREFUSED):
		return CategoryRefused
	case errors.As(err, &network) && network.Timeout():
		return CategoryTimeout
	case errors.As(err, &closed), errors.Is(err, websocket.ErrReadLimit):
		return CategoryProtocol
	default:
		return CategoryUnreachable
	}
}

func statusCategory(status int) string {
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return CategoryAuthRejected
	}
	return CategoryProtocol
}
