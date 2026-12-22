package http

import (
	"net/http"
	"time"

	"EV-Client-Simulator/app/domain/entities"
	"EV-Client-Simulator/app/services"
	"EV-Client-Simulator/interface/http/handlers"
	"EV-Client-Simulator/interface/http/middleware"

	"github.com/go-chi/chi/v5"
)

// OCPIDependencies bundles what the OCPI routes need.
type OCPIDependencies struct {
	Partners *services.OCPIPartnerService
	Events   *services.OCPIEventService
	Commands *services.OCPICommandService
	// Handshake drives registration and pulls. Nil skips those routes.
	Handshake *services.OCPIHandshakeService
	// Settings supplies the live form defaults edited in the Config tab.
	Settings *services.AppSettingsService
	// BasicAuth wraps the control API. Nil means no authentication.
	BasicAuth func(http.Handler) http.Handler
	// TrustProxy makes the receiver rate limit read X-Forwarded-For.
	TrustProxy bool
}

// RegisterOCPIRoutes registers the partner control API and the partner
// receiver endpoints.
//
// The control API under /ocpi/api is protected by basic auth. The receiver
// routes under /ocpi/p are deliberately exempt: our platform calls them with
// the partner's OCPI `Token` credential instead.
func RegisterOCPIRoutes(router *chi.Mux, deps OCPIDependencies) {
	// The platform facing routes count their failures on their own.
	limiter := middleware.NewFailureLimiter(10, time.Minute, deps.TrustProxy)
	partnerHandler := handlers.NewOCPIPartnerHandler(deps.Partners, deps.Events, deps.Commands, deps.Settings)
	receiverHandler := handlers.NewOCPIReceiverHandler(deps.Partners, deps.Events, limiter)

	var handshakeHandler *handlers.OCPIHandshakeHandler
	if deps.Handshake != nil {
		handshakeHandler = handlers.NewOCPIHandshakeHandler(deps.Handshake, deps.Partners, deps.Events, limiter)
	}

	router.Route("/ocpi/api", func(r chi.Router) {
		r.Use(limitBody)
		if deps.BasicAuth != nil {
			r.Use(deps.BasicAuth)
		}

		r.Get("/defaults", partnerHandler.GetDefaults)

		r.Route("/partners", func(r chi.Router) {
			r.Get("/", partnerHandler.ListPartners)
			r.Post("/", partnerHandler.CreatePartner)

			r.Route("/{slug}", func(r chi.Router) {
				r.Get("/", partnerHandler.GetPartner)
				r.Put("/", partnerHandler.UpdatePartner)
				r.Delete("/", partnerHandler.DeletePartner)

				r.Post("/reveal-tokens", partnerHandler.RevealTokens)
				if handshakeHandler != nil {
					r.Post("/handshake/versions", handshakeHandler.Versions)
					r.Post("/handshake/register", handshakeHandler.Register)
					r.Put("/handshake/register", handshakeHandler.Update)
					r.Delete("/handshake", handshakeHandler.Delete)
					r.Post("/pull/{module}", handshakeHandler.Pull)
				}

				r.Post("/commands/start", partnerHandler.StartSession)
				r.Post("/commands/stop", partnerHandler.StopSession)

				r.Get("/events", partnerHandler.GetEvents)
				r.Delete("/events", partnerHandler.ClearEvents)
			})
		})
	})

	router.Route("/ocpi/p/{slug}", func(r chi.Router) {
		if handshakeHandler != nil {
			r.Get("/versions", handshakeHandler.ServeVersions)
			r.Get("/2.2.1", handshakeHandler.ServeVersionDetails)
		}

		r.Route("/receiver/2.2.1", func(r chi.Router) {
			r.Put("/locations/*", receiverHandler.HandlePush(entities.OCPIEventLocation))
			r.Patch("/locations/*", receiverHandler.HandlePush(entities.OCPIEventLocation))

			r.Put("/tariffs/*", receiverHandler.HandlePush(entities.OCPIEventTariff))
			r.Delete("/tariffs/*", receiverHandler.HandlePush(entities.OCPIEventTariff))

			r.Put("/sessions/*", receiverHandler.HandlePush(entities.OCPIEventSession))
			r.Patch("/sessions/*", receiverHandler.HandlePush(entities.OCPIEventSession))

			r.Post("/cdrs", receiverHandler.HandlePush(entities.OCPIEventCDR))
		})

		r.Post("/commands/{commandType}/{uid}", receiverHandler.HandleCommandResult)
	})
}
