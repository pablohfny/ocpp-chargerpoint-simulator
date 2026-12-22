package services

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"EV-Client-Simulator/app/domain/abstracts"
	"EV-Client-Simulator/app/domain/entities"
)

const (
	maxPullPages = 5
	roleSender   = "SENDER"
	roleReceiver = "RECEIVER"
)

var (
	// ErrHandshakeRequired means the endpoints are not known yet.
	ErrHandshakeRequired = errors.New("run the handshake first")
	// ErrNotRegistered means there is no registration to change.
	ErrNotRegistered = errors.New("partner is not registered")
	// ErrTokenRequired means there is no token to authenticate with.
	ErrTokenRequired = errors.New("a token is required")
	// ErrUnknownModule means the module cannot be pulled.
	ErrUnknownModule = errors.New("unknown module")
)

// OCPIError is a failure talking to the platform.
type OCPIError struct{ Message string }

func (e *OCPIError) Error() string { return e.Message }

// PullOptions filter a pull.
type PullOptions struct {
	DateFrom, DateTo string
	Limit            int
}

// PullResult is what a pull brought back.
type PullResult struct {
	Module    string            `json:"module"`
	Count     int               `json:"count"`
	Pages     int               `json:"pages"`
	Truncated bool              `json:"truncated"`
	Items     []json.RawMessage `json:"items"`
}

// OCPIHandshakeService plays the eMSP side of the registration and pulls data.
type OCPIHandshakeService struct {
	partners *OCPIPartnerService
	events   *OCPIEventService
	client   abstracts.OCPIClient
	locks    sync.Map // slug -> *sync.Mutex
}

// NewOCPIHandshakeService creates the service.
func NewOCPIHandshakeService(partners *OCPIPartnerService, events *OCPIEventService, client abstracts.OCPIClient) *OCPIHandshakeService {
	return &OCPIHandshakeService{partners: partners, events: events, client: client}
}

// ocpiRequest addresses a request from a partner to its platform.
func ocpiRequest(partner entities.OCPIPartner, method, target, token string) abstracts.OCPIRequest {
	request := abstracts.OCPIRequest{
		Method:      method,
		URL:         target,
		Token:       token,
		RawToken:    partner.SendRawToken,
		FromCountry: partner.CountryCode,
		FromParty:   partner.PartyID,
	}
	if partner.Handshake != nil {
		request.ToCountry = partner.Handshake.CPOCountryCode
		request.ToParty = partner.Handshake.CPOPartyID
	}
	return request
}

// lock serializes the operations of one partner and returns its profile.
func (s *OCPIHandshakeService) lock(slug string) (entities.OCPIPartner, func(), error) {
	if _, err := s.partners.Get(slug); err != nil {
		return entities.OCPIPartner{}, nil, err
	}
	value, _ := s.locks.LoadOrStore(slug, &sync.Mutex{})
	mutex := value.(*sync.Mutex)
	mutex.Lock()
	partner, err := s.partners.Get(slug)
	if err != nil {
		mutex.Unlock()
		return entities.OCPIPartner{}, nil, err
	}
	return partner, mutex.Unlock, nil
}

// call sends a request, records it without tokens and unwraps the envelope.
func (s *OCPIHandshakeService) call(
	partner entities.OCPIPartner, kind entities.OCPIEventKind, request abstracts.OCPIRequest,
) (json.RawMessage, *abstracts.OCPIResponse, error) {
	event := entities.OCPIEvent{
		PartnerSlug: partner.Slug,
		Direction:   entities.OCPIDirectionOut,
		Kind:        kind,
		Method:      request.Method,
		Path:        request.URL,
	}
	if request.Body != nil {
		if encoded, err := json.Marshal(request.Body); err == nil {
			event.Body = redactTokens(encoded)
		}
	}

	response, err := s.client.Do(request)
	if err != nil {
		event.Error = err.Error()
		s.events.Record(event)
		return nil, nil, &OCPIError{Message: "could not reach the platform: " + err.Error()}
	}

	event.StatusCode = response.StatusCode
	event.OCPIStatusCode, event.OCPIStatusMessage = ExtractEnvelopeStatus(response.Body)
	// Pulled objects are returned to the caller, not copied into the log.
	if kind != entities.OCPIEventPull {
		event.ResponseBody = redactTokens(response.Body)
	}
	s.events.Record(event)

	if response.StatusCode < 200 || response.StatusCode > 299 || event.OCPIStatusCode < 1000 || event.OCPIStatusCode > 1999 {
		message := event.OCPIStatusMessage
		if len(message) > 200 {
			message = message[:200]
		}
		return nil, response, &OCPIError{Message: fmt.Sprintf("platform answered HTTP %d, status_code %d %s",
			response.StatusCode, event.OCPIStatusCode, message)}
	}

	var envelope struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(response.Body, &envelope); err != nil {
		return nil, response, &OCPIError{Message: "platform answered something that is not an OCPI envelope"}
	}
	return envelope.Data, response, nil
}

// redactTokens masks every "token" member of a JSON document.
func redactTokens(raw []byte) json.RawMessage {
	var document any
	if err := json.Unmarshal(raw, &document); err != nil {
		return nil
	}
	var walk func(any)
	walk = func(node any) {
		switch value := node.(type) {
		case map[string]any:
			for key, child := range value {
				if text, ok := child.(string); ok && strings.EqualFold(key, "token") {
					value[key] = entities.MaskToken(text)
					continue
				}
				walk(child)
			}
		case []any:
			for _, child := range value {
				walk(child)
			}
		}
	}
	walk(document)
	encoded, err := json.Marshal(document)
	if err != nil {
		return nil
	}
	return encoded
}

func (s *OCPIHandshakeService) get(partner entities.OCPIPartner, target, token string, into any) error {
	data, _, err := s.call(partner, entities.OCPIEventHandshake, ocpiRequest(partner, "GET", target, token))
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, into); err != nil {
		return &OCPIError{Message: "platform answered an unexpected data shape"}
	}
	return nil
}

// discover reads the versions list and the details of 2.2.1.
func (s *OCPIHandshakeService) discover(partner entities.OCPIPartner, token string) (entities.OCPIHandshake, error) {
	handshake := entities.OCPIHandshake{Version: entities.OCPIVersionNumber}
	if partner.Handshake != nil {
		handshake = *partner.Handshake
	}

	var versions []entities.OCPIVersion
	if err := s.get(partner, partner.OCPIBaseURL+"/ocpi/versions", token, &versions); err != nil {
		return handshake, err
	}
	detailsURL := ""
	for _, version := range versions {
		if version.Version == entities.OCPIVersionNumber {
			detailsURL = version.URL
		}
	}
	if detailsURL == "" {
		return handshake, &OCPIError{Message: "platform does not offer OCPI " + entities.OCPIVersionNumber}
	}

	var details struct {
		Endpoints []entities.OCPIEndpoint `json:"endpoints"`
	}
	if err := s.get(partner, detailsURL, token, &details); err != nil {
		return handshake, err
	}

	handshake.Version = entities.OCPIVersionNumber
	handshake.Versions = versions
	handshake.Endpoints = details.Endpoints
	return handshake, nil
}

// Versions discovers the platform with the partner's current token.
func (s *OCPIHandshakeService) Versions(slug string) (entities.OCPIHandshake, error) {
	partner, unlock, err := s.lock(slug)
	if err != nil {
		return entities.OCPIHandshake{}, err
	}
	defer unlock()
	if partner.TokenToCallUs == "" {
		return entities.OCPIHandshake{}, ErrTokenRequired
	}

	handshake, err := s.discover(partner, partner.TokenToCallUs)
	if err != nil {
		return handshake, err
	}
	_, err = s.partners.Mutate(slug, func(p *entities.OCPIPartner) { p.Handshake = &handshake })
	return handshake, err
}

// Register posts our credentials with token A.
func (s *OCPIHandshakeService) Register(slug, tokenA string) (entities.OCPIHandshake, error) {
	partner, unlock, err := s.lock(slug)
	if err != nil {
		return entities.OCPIHandshake{}, err
	}
	defer unlock()
	if strings.TrimSpace(tokenA) == "" {
		return entities.OCPIHandshake{}, ErrTokenRequired
	}

	handshake, err := s.discover(partner, tokenA)
	if err != nil {
		return handshake, err
	}
	return s.exchange(partner, handshake, "POST", tokenA)
}

// UpdateRegistration rotates both tokens.
func (s *OCPIHandshakeService) UpdateRegistration(slug string) (entities.OCPIHandshake, error) {
	partner, unlock, err := s.lock(slug)
	if err != nil {
		return entities.OCPIHandshake{}, err
	}
	defer unlock()
	if partner.Handshake == nil || !partner.Handshake.Registered {
		return entities.OCPIHandshake{}, ErrNotRegistered
	}
	return s.exchange(partner, *partner.Handshake, "PUT", partner.TokenToCallUs)
}

// exchange sends our credentials and stores the tokens both ways.
func (s *OCPIHandshakeService) exchange(
	partner entities.OCPIPartner, handshake entities.OCPIHandshake, method, authToken string,
) (entities.OCPIHandshake, error) {
	endpoint, ok := handshake.Endpoint("credentials", roleReceiver)
	if !ok {
		return handshake, &OCPIError{Message: "platform offers no credentials endpoint"}
	}
	tokenB, err := NewOCPIToken()
	if err != nil {
		return handshake, err
	}

	// The platform may call us back with token B before it answers.
	s.partners.SetPendingToken(partner.Slug, tokenB)
	defer s.partners.SetPendingToken(partner.Slug, "")

	request := ocpiRequest(partner, method, endpoint, authToken)
	request.Body = map[string]any{
		"token": tokenB,
		"url":   partner.PublicBaseURL + "/ocpi/p/" + url.PathEscape(partner.Slug) + "/versions",
		"roles": []map[string]any{{
			"role":             "EMSP",
			"party_id":         partner.PartyID,
			"country_code":     partner.CountryCode,
			"business_details": map[string]any{"name": partner.Name},
		}},
	}
	data, _, err := s.call(partner, entities.OCPIEventHandshake, request)
	if err != nil {
		return handshake, err
	}

	var credentials struct {
		Token string `json:"token"`
		Roles []struct {
			CountryCode string `json:"country_code"`
			PartyID     string `json:"party_id"`
		} `json:"roles"`
	}
	if err := json.Unmarshal(data, &credentials); err != nil || credentials.Token == "" {
		return handshake, &OCPIError{Message: "platform answered without a token"}
	}

	now := time.Now().UTC()
	handshake.Registered = true
	handshake.RegisteredAt = &now
	if len(credentials.Roles) > 0 {
		handshake.CPOCountryCode = credentials.Roles[0].CountryCode
		handshake.CPOPartyID = credentials.Roles[0].PartyID
	}
	_, err = s.partners.Mutate(partner.Slug, func(p *entities.OCPIPartner) {
		p.TokenToCallUs = credentials.Token
		p.TokenExpected = tokenB
		p.Handshake = &handshake
	})
	return handshake, err
}

// Unregister deletes our credentials on the platform and forgets the tokens.
func (s *OCPIHandshakeService) Unregister(slug string) error {
	partner, unlock, err := s.lock(slug)
	if err != nil {
		return err
	}
	defer unlock()
	if partner.Handshake == nil || !partner.Handshake.Registered {
		return ErrNotRegistered
	}
	endpoint, ok := partner.Handshake.Endpoint("credentials", roleReceiver)
	if !ok {
		return ErrHandshakeRequired
	}
	if _, _, err := s.call(partner, entities.OCPIEventHandshake,
		ocpiRequest(partner, "DELETE", endpoint, partner.TokenToCallUs)); err != nil {
		return err
	}

	// A fresh value nobody knows, so the old token B stops working.
	revoked, err := NewOCPIToken()
	if err != nil {
		return err
	}
	_, err = s.partners.Mutate(slug, func(p *entities.OCPIPartner) {
		p.TokenToCallUs = ""
		p.TokenExpected = revoked
		p.Handshake = nil
	})
	return err
}

// Pull reads a module from the platform, following pagination for a few pages.
func (s *OCPIHandshakeService) Pull(slug, module string, options PullOptions) (PullResult, error) {
	result := PullResult{Module: module, Items: []json.RawMessage{}}
	switch module {
	case "locations", "tariffs", "sessions", "cdrs":
	default:
		return result, ErrUnknownModule
	}

	partner, unlock, err := s.lock(slug)
	if err != nil {
		return result, err
	}
	defer unlock()

	endpoint, ok := partner.Handshake.Endpoint(module, roleSender)
	if !ok {
		return result, ErrHandshakeRequired
	}
	base, err := url.Parse(endpoint)
	if err != nil {
		return result, &OCPIError{Message: "platform endpoint is not a URL"}
	}
	first := *base
	query := first.Query()
	for name, value := range map[string]string{"date_from": options.DateFrom, "date_to": options.DateTo} {
		if value != "" {
			query.Set(name, value)
		}
	}
	if options.Limit > 0 {
		query.Set("limit", strconv.Itoa(options.Limit))
	}
	first.RawQuery = query.Encode()

	next := first.String()
	for next != "" && result.Pages < maxPullPages {
		data, response, err := s.call(partner, entities.OCPIEventPull, ocpiRequest(partner, "GET", next, partner.TokenToCallUs))
		if err != nil {
			return result, err
		}
		var items []json.RawMessage
		if len(data) > 0 {
			if err := json.Unmarshal(data, &items); err != nil {
				return result, &OCPIError{Message: "platform did not answer a list"}
			}
		}
		result.Items = append(result.Items, items...)
		result.Pages++
		next = nextPage(base, response.Header.Get("Link"))
	}
	result.Count = len(result.Items)
	result.Truncated = next != ""
	return result, nil
}

// nextPage reads the rel="next" link. The token only follows links to the host
// of the endpoint; a platform behind a TLS proxy may announce http, so the
// scheme of the endpoint is kept.
func nextPage(endpoint *url.URL, header string) string {
	for _, link := range strings.Split(header, ",") {
		target, attributes, found := strings.Cut(link, ";")
		if !found || !strings.Contains(attributes, `rel="next"`) {
			continue
		}
		parsed, err := url.Parse(strings.Trim(strings.TrimSpace(target), "<>"))
		if err != nil || parsed.Hostname() != endpoint.Hostname() {
			return ""
		}
		parsed.Scheme, parsed.Host, parsed.User = endpoint.Scheme, endpoint.Host, nil
		return parsed.String()
	}
	return ""
}

// NewOCPIToken creates a random credentials token of 64 printable characters.
func NewOCPIToken() (string, error) {
	buffer := make([]byte, 32)
	if _, err := rand.Read(buffer); err != nil {
		return "", err
	}
	return hex.EncodeToString(buffer), nil
}
