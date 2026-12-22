package http

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"EV-Client-Simulator/app/domain/abstracts"

	"github.com/google/uuid"
)

const maxOCPIResponseBytes = 2 << 20

// OCPIClient calls platforms. The addresses are configured by the operator, so
// private hosts are legitimate; time, size and redirects are still bounded.
type OCPIClient struct {
	client *http.Client
}

// NewOCPIClient creates a client with a sane timeout for command dispatch.
func NewOCPIClient() *OCPIClient {
	return &OCPIClient{client: &http.Client{
		Timeout: 20 * time.Second,
		// A redirect would carry the token somewhere nobody configured.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// Do sends one request with the OCPI headers.
func (c *OCPIClient) Do(request abstracts.OCPIRequest) (*abstracts.OCPIResponse, error) {
	var body io.Reader
	if request.Body != nil {
		encoded, err := json.Marshal(request.Body)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(encoded)
	}

	req, err := http.NewRequest(request.Method, request.URL, body)
	if err != nil {
		return nil, errors.New("invalid OCPI URL")
	}
	if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
		return nil, errors.New("OCPI URLs must use http or https")
	}

	token := request.Token
	if !request.RawToken {
		token = base64.StdEncoding.EncodeToString([]byte(token))
	}
	req.Header.Set("Authorization", "Token "+token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("X-Request-ID", uuid.NewString())
	req.Header.Set("X-Correlation-ID", uuid.NewString())
	for name, value := range map[string]string{
		"OCPI-from-country-code": request.FromCountry,
		"OCPI-from-party-id":     request.FromParty,
		"OCPI-to-country-code":   request.ToCountry,
		"OCPI-to-party-id":       request.ToParty,
	} {
		if value != "" {
			req.Header.Set(name, value)
		}
	}

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	responseBody, err := io.ReadAll(io.LimitReader(resp.Body, maxOCPIResponseBytes+1))
	if err != nil {
		return nil, err
	}
	if len(responseBody) > maxOCPIResponseBytes {
		return nil, errors.New("OCPI response is larger than 2 MiB")
	}

	return &abstracts.OCPIResponse{StatusCode: resp.StatusCode, Header: resp.Header, Body: responseBody}, nil
}
