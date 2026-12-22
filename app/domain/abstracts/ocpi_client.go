package abstracts

import "net/http"

// OCPIRequest is one call to a platform. The client adds the transport headers.
type OCPIRequest struct {
	Method string
	URL    string
	// Token is sent base64 encoded, as OCPI 2.2.1 asks, unless RawToken is set.
	Token    string
	RawToken bool
	// Routing identities; empty values are not sent.
	FromCountry, FromParty string
	ToCountry, ToParty     string
	// Body is encoded as JSON when not nil.
	Body any
}

// OCPIResponse captures what a platform replied.
type OCPIResponse struct {
	StatusCode int
	Header     http.Header
	Body       []byte
}

// OCPIClient talks to a platform's OCPI endpoints.
type OCPIClient interface {
	Do(request OCPIRequest) (*OCPIResponse, error)
}
