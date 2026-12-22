package entities

import (
	"strings"
	"time"
)

// OCPIVersionNumber is the only OCPI version the partner simulator speaks.
const OCPIVersionNumber = "2.2.1"

// OCPIVersion is one entry of a versions list.
type OCPIVersion struct {
	Version string `json:"version"`
	URL     string `json:"url"`
}

// OCPIEndpoint is one module endpoint of a version.
type OCPIEndpoint struct {
	Identifier string `json:"identifier"`
	Role       string `json:"role"`
	URL        string `json:"url"`
}

// OCPIHandshake is what was learnt from a platform. It holds no tokens.
type OCPIHandshake struct {
	Registered     bool           `json:"registered"`
	Version        string         `json:"version"`
	RegisteredAt   *time.Time     `json:"registeredAt,omitempty"`
	CPOCountryCode string         `json:"cpoCountryCode,omitempty"`
	CPOPartyID     string         `json:"cpoPartyId,omitempty"`
	Versions       []OCPIVersion  `json:"versions"`
	Endpoints      []OCPIEndpoint `json:"endpoints"`
}

// Endpoint finds a module endpoint, preferring the given role.
func (h *OCPIHandshake) Endpoint(identifier, role string) (string, bool) {
	if h == nil {
		return "", false
	}
	found := ""
	for _, endpoint := range h.Endpoints {
		if endpoint.Identifier != identifier {
			continue
		}
		if endpoint.Role == role {
			return endpoint.URL, true
		}
		found = endpoint.URL
	}
	return found, found != ""
}

const tokenMask = "****"

// MaskToken keeps only the last four characters.
func MaskToken(token string) string {
	switch {
	case token == "":
		return ""
	case len(token) <= 4:
		return tokenMask
	default:
		return tokenMask + token[len(token)-4:]
	}
}

// IsMaskedToken reports a value that came from MaskToken.
func IsMaskedToken(token string) bool {
	return strings.HasPrefix(token, tokenMask)
}
