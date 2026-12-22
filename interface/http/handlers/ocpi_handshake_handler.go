package handlers

import (
	"errors"
	"net/http"
	"net/url"
	"time"

	"EV-Client-Simulator/app/domain/entities"
	"EV-Client-Simulator/app/services"

	"github.com/go-chi/chi/v5"
)

// OCPIHandshakeHandler drives the eMSP handshake and serves what a platform
// calls back during it.
type OCPIHandshakeHandler struct {
	handshake *services.OCPIHandshakeService
	partners  *services.OCPIPartnerService
	events    *services.OCPIEventService
	limiter   AttemptLimiter
}

// NewOCPIHandshakeHandler creates the handler.
func NewOCPIHandshakeHandler(
	handshake *services.OCPIHandshakeService,
	partners *services.OCPIPartnerService,
	events *services.OCPIEventService,
	limiter AttemptLimiter,
) *OCPIHandshakeHandler {
	return &OCPIHandshakeHandler{handshake: handshake, partners: partners, events: events, limiter: limiter}
}

type registrationResponse struct {
	Status    string                  `json:"status"`
	Endpoints []entities.OCPIEndpoint `json:"endpoints"`
}

func writeHandshakeError(w http.ResponseWriter, err error) {
	var ocpiError *services.OCPIError
	switch {
	case errors.Is(err, services.ErrPartnerNotFound):
		writeError(w, http.StatusNotFound, "PARTNER_NOT_FOUND", err.Error())
	case errors.Is(err, services.ErrTokenRequired):
		writeError(w, http.StatusBadRequest, "TOKEN_REQUIRED", err.Error())
	case errors.Is(err, services.ErrHandshakeRequired):
		writeError(w, http.StatusConflict, "HANDSHAKE_REQUIRED", err.Error())
	case errors.Is(err, services.ErrNotRegistered):
		writeError(w, http.StatusConflict, "NOT_REGISTERED", err.Error())
	case errors.Is(err, services.ErrUnknownModule):
		writeError(w, http.StatusNotFound, "UNKNOWN_MODULE", err.Error())
	case errors.As(err, &ocpiError):
		writeError(w, http.StatusBadGateway, "OCPI_ERROR", ocpiError.Message)
	default:
		writeError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "internal error")
	}
}

// Versions handles POST handshake/versions.
func (h *OCPIHandshakeHandler) Versions(w http.ResponseWriter, r *http.Request) {
	handshake, err := h.handshake.Versions(chi.URLParam(r, "slug"))
	if err != nil {
		writeHandshakeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"versions": handshake.Versions, "endpoints": handshake.Endpoints})
}

// Register handles POST handshake/register.
func (h *OCPIHandshakeHandler) Register(w http.ResponseWriter, r *http.Request) {
	var body struct {
		TokenA string `json:"tokenA"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeBodyError(w, err)
		return
	}
	handshake, err := h.handshake.Register(chi.URLParam(r, "slug"), body.TokenA)
	if err != nil {
		writeHandshakeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, registrationResponse{"registered", handshake.Endpoints})
}

// Update handles PUT handshake/register.
func (h *OCPIHandshakeHandler) Update(w http.ResponseWriter, r *http.Request) {
	handshake, err := h.handshake.UpdateRegistration(chi.URLParam(r, "slug"))
	if err != nil {
		writeHandshakeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, registrationResponse{"updated", handshake.Endpoints})
}

// Delete handles DELETE handshake.
func (h *OCPIHandshakeHandler) Delete(w http.ResponseWriter, r *http.Request) {
	if err := h.handshake.Unregister(chi.URLParam(r, "slug")); err != nil {
		writeHandshakeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, registrationResponse{"unregistered", []entities.OCPIEndpoint{}})
}

// Pull handles POST pull/{module}.
func (h *OCPIHandshakeHandler) Pull(w http.ResponseWriter, r *http.Request) {
	var body struct {
		DateFrom string `json:"dateFrom"`
		DateTo   string `json:"dateTo"`
		Limit    int    `json:"limit"`
	}
	if !decodeOptional(w, r, &body) {
		return
	}
	for _, date := range []string{body.DateFrom, body.DateTo} {
		if _, err := time.Parse(time.RFC3339, date); date != "" && err != nil {
			writeError(w, http.StatusBadRequest, "INVALID_REQUEST", "dateFrom and dateTo must be RFC 3339")
			return
		}
	}
	if body.Limit < 0 || body.Limit > 100 {
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", "limit must be between 0 and 100")
		return
	}

	result, err := h.handshake.Pull(chi.URLParam(r, "slug"), chi.URLParam(r, "module"),
		services.PullOptions{DateFrom: body.DateFrom, DateTo: body.DateTo, Limit: body.Limit})
	if err != nil {
		writeHandshakeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

// authorized checks the OCPI token of a platform calling back.
func (h *OCPIHandshakeHandler) authorized(w http.ResponseWriter, r *http.Request) (entities.OCPIPartner, bool) {
	partner, err := h.partners.Get(chi.URLParam(r, "slug"))
	if err != nil {
		writeOCPI(w, http.StatusNotFound, nil, entities.OCPIStatusInvalidParameters, "Unknown partner")
		return partner, false
	}

	ok := h.partners.Authorizes(partner.Slug, r.Header.Get("Authorization"))
	if !ok && h.limiter != nil && h.limiter.Blocked(r) {
		writeOCPI(w, http.StatusTooManyRequests, nil, entities.OCPIStatusInvalidParameters, "Too many failed attempts")
		return partner, false
	}

	event := entities.OCPIEvent{
		PartnerSlug: partner.Slug,
		Direction:   entities.OCPIDirectionIn,
		Kind:        entities.OCPIEventHandshake,
		Method:      r.Method,
		Path:        r.URL.Path,
		StatusCode:  http.StatusOK,
	}
	if !ok {
		event.Kind, event.AuthFailed, event.StatusCode = entities.OCPIEventAuthFailed, true, http.StatusUnauthorized
	}
	h.events.Record(event)

	if !ok {
		if h.limiter != nil {
			h.limiter.Fail(r)
		}
		writeOCPI(w, http.StatusUnauthorized, nil, entities.OCPIStatusInvalidParameters, "Invalid or missing authorization token")
		return partner, false
	}
	return partner, true
}

func publicURL(partner entities.OCPIPartner, suffix string) string {
	return partner.PublicBaseURL + "/ocpi/p/" + url.PathEscape(partner.Slug) + suffix
}

// ServeVersions handles GET /ocpi/p/{slug}/versions.
func (h *OCPIHandshakeHandler) ServeVersions(w http.ResponseWriter, r *http.Request) {
	partner, ok := h.authorized(w, r)
	if !ok {
		return
	}
	writeOCPI(w, http.StatusOK, []entities.OCPIVersion{
		{Version: entities.OCPIVersionNumber, URL: publicURL(partner, "/"+entities.OCPIVersionNumber)},
	}, entities.OCPIStatusSuccess, "Success")
}

// ServeVersionDetails handles GET /ocpi/p/{slug}/2.2.1.
func (h *OCPIHandshakeHandler) ServeVersionDetails(w http.ResponseWriter, r *http.Request) {
	partner, ok := h.authorized(w, r)
	if !ok {
		return
	}
	endpoints := []entities.OCPIEndpoint{}
	for _, module := range []string{"locations", "sessions", "cdrs", "tariffs"} {
		endpoints = append(endpoints, entities.OCPIEndpoint{
			Identifier: module,
			Role:       "RECEIVER",
			URL:        publicURL(partner, "/receiver/"+entities.OCPIVersionNumber+"/"+module),
		})
	}
	writeOCPI(w, http.StatusOK, map[string]any{"version": entities.OCPIVersionNumber, "endpoints": endpoints},
		entities.OCPIStatusSuccess, "Success")
}
