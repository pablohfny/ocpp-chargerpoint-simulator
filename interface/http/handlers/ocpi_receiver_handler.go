package handlers

import (
	"encoding/json"
	"io"
	"net/http"
	"time"

	"EV-Client-Simulator/app/domain/entities"
	"EV-Client-Simulator/app/services"

	"github.com/go-chi/chi/v5"
)

// maxReceiverBodyBytes bounds an inbound OCPI push body.
const maxReceiverBodyBytes = 1 << 20

// OCPIReceiverHandler serves the endpoints our platform pushes data to. These
// routes are NOT behind basic auth: they are authenticated with the partner's
// own OCPI token.
type OCPIReceiverHandler struct {
	partners *services.OCPIPartnerService
	events   *services.OCPIEventService
	limiter  AttemptLimiter
}

// AttemptLimiter slows down token guessing.
type AttemptLimiter interface {
	// Evaluate runs check under the limit of the request's address. evaluated
	// is false when the request must be turned away unchecked.
	Evaluate(r *http.Request, check func() bool) (ok, evaluated bool)
}

// authorize checks the OCPI token of an inbound request.
func authorize(limiter AttemptLimiter, partners *services.OCPIPartnerService, slug string, r *http.Request) (ok, evaluated bool) {
	check := func() bool { return partners.Authorizes(slug, r.Header.Get("Authorization")) }
	if limiter == nil {
		return check(), true
	}
	return limiter.Evaluate(r, check)
}

// NewOCPIReceiverHandler creates the receiver handler.
func NewOCPIReceiverHandler(partners *services.OCPIPartnerService, events *services.OCPIEventService, limiter AttemptLimiter) *OCPIReceiverHandler {
	return &OCPIReceiverHandler{partners: partners, events: events, limiter: limiter}
}

// HandlePush returns a handler that validates the partner token and records the
// push as an event of the given kind.
func (h *OCPIReceiverHandler) HandlePush(kind entities.OCPIEventKind) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		h.handle(w, r, kind, "")
	}
}

// HandleCommandResult records the async CommandResult callback for a command.
func (h *OCPIReceiverHandler) HandleCommandResult(w http.ResponseWriter, r *http.Request) {
	h.handle(w, r, entities.OCPIEventCommandResult, chi.URLParam(r, "uid"))
}

// handle is the shared receiver pipeline: resolve partner, validate token,
// record event, reply with an OCPI envelope.
func (h *OCPIReceiverHandler) handle(w http.ResponseWriter, r *http.Request, kind entities.OCPIEventKind, commandUID string) {
	slug := chi.URLParam(r, "slug")

	partner, err := h.partners.Get(slug)
	if err != nil {
		writeOCPI(w, http.StatusNotFound, nil, entities.OCPIStatusInvalidParameters, "Unknown partner")
		return
	}

	authorized, evaluated := authorize(h.limiter, h.partners, partner.Slug, r)
	if !evaluated {
		writeOCPI(w, http.StatusTooManyRequests, nil, entities.OCPIStatusInvalidParameters, "Too many failed attempts")
		return
	}

	// Nothing an unauthenticated caller sends is stored.
	var body json.RawMessage
	if authorized {
		var fits bool
		if body, fits = readBody(r); !fits {
			writeOCPI(w, http.StatusRequestEntityTooLarge, nil, entities.OCPIStatusInvalidParameters, "Body is larger than 1 MiB")
			return
		}
	}

	event := entities.OCPIEvent{
		PartnerSlug: partner.Slug,
		Direction:   entities.OCPIDirectionIn,
		Kind:        kind,
		Method:      r.Method,
		Path:        r.URL.Path,
		Body:        body,
		CommandUID:  commandUID,
	}

	if !authorized {
		event.Kind = entities.OCPIEventAuthFailed
		event.AuthFailed = true
		event.StatusCode = http.StatusUnauthorized
		h.events.Record(event)
		writeOCPI(w, http.StatusUnauthorized, nil, entities.OCPIStatusInvalidParameters, "Invalid or missing authorization token")
		return
	}

	sessionID, token := services.ExtractCorrelation(kind, body)
	event.SessionID = sessionID
	event.TokenUID = token.UID
	event.TokenType = token.Type
	event.ContractID = token.ContractID
	event.StatusCode = http.StatusOK

	h.events.Record(event)
	writeOCPI(w, http.StatusOK, nil, entities.OCPIStatusSuccess, "Success")
}

// readBody reads and normalizes the request body into valid JSON, or nil. It
// reports whether the body was within the limit.
func readBody(r *http.Request) (json.RawMessage, bool) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxReceiverBodyBytes+1))
	if len(raw) > maxReceiverBodyBytes {
		return nil, false
	}
	if err != nil || len(raw) == 0 {
		return nil, true
	}
	if json.Valid(raw) {
		return raw, true
	}
	// Keep the start of an unparseable payload visible as a JSON string.
	encoded, err := json.Marshal(entities.Truncate(string(raw), entities.MaxLoggedFrameBytes))
	if err != nil {
		return nil, true
	}
	return encoded, true
}

// writeOCPI writes an OCPI response envelope.
func writeOCPI(w http.ResponseWriter, httpStatus int, data interface{}, statusCode int, statusMessage string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(httpStatus)
	json.NewEncoder(w).Encode(entities.NewOCPIEnvelope(data, statusCode, statusMessage, time.Now()))
}
