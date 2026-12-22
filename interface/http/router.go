package http

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"EV-Client-Simulator/app/fleet"
	"EV-Client-Simulator/app/services"
	"EV-Client-Simulator/interface/http/dto"
	"EV-Client-Simulator/interface/http/handlers"
	"EV-Client-Simulator/interface/http/middleware"

	"github.com/go-chi/chi/v5"
	chimiddleware "github.com/go-chi/chi/v5/middleware"
)

const (
	maxBodyBytes   = 1 << 20
	requestTimeout = 30 * time.Second
)

// RouteDependencies bundles everything the HTTP routes need.
type RouteDependencies struct {
	Fleet      *fleet.Fleet
	ServerAddr string

	// Settings owns every runtime-editable value shown in the Config tab.
	Settings *services.AppSettingsService
	// Pipeline is the end-to-end cockpit orchestrator. Nil skips its routes.
	Pipeline *services.PipelineService
	// Runtime holds the boot-fixed values the Config tab shows read-only.
	Runtime dto.RuntimeInfo

	// Auth guards the web UI and the control APIs.
	Auth *middleware.Authenticator
	// FleetMode drops the UI, the settings and the pipeline routes.
	FleetMode bool
	Version   string
}

// NewRouter returns a mux with the middleware every response goes through.
func NewRouter(auth *middleware.Authenticator) *chi.Mux {
	router := chi.NewRouter()
	router.Use(chimiddleware.Logger)
	router.Use(chimiddleware.Recoverer)
	router.Use(middleware.SecurityHeaders)
	// Receivers authenticate with their own OCPI token.
	router.Use(auth.LoopbackHostOnly("/health", "/ocpi/p/"))
	router.Use(auth.CSRF)
	return router
}

func limitBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
		next.ServeHTTP(w, r)
	})
}

// RegisterRoutes registers all API routes
func RegisterRoutes(router *chi.Mux, deps RouteDependencies) {
	router.Route("/api/v1", func(r chi.Router) {
		r.Use(deps.Auth.Require, limitBody, chimiddleware.Timeout(requestTimeout))
		registerV1(r, deps)
	})

	router.Route("/api/v2", func(r chi.Router) {
		r.Use(deps.Auth.Require, limitBody, handlers.Strict)
		registerV2(r, deps)
	})

	// Unauthenticated health check for container/reverse-proxy probes
	router.Get("/health", func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"status":"ok"}`))
	})

	if !deps.FleetMode {
		registerStatic(router, deps.Auth.Require)
	}
}

// chargerRoute builds a handler bound to the charger a request addresses.
type chargerRoute func(func(*fleet.Charger) http.HandlerFunc) http.HandlerFunc

// resolveWith turns a charger lookup into a chargerRoute. Every state change
// through it counts as activity.
func resolveWith(lookup func(*http.Request) (*fleet.Charger, error)) chargerRoute {
	return func(build func(*fleet.Charger) http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			charger, err := lookup(r)
			if err != nil {
				writeFleetError(w, err)
				return
			}
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				charger.Touch()
			}
			build(charger)(w, r)
		}
	}
}

func writeFleetError(w http.ResponseWriter, err error) {
	status, code := http.StatusInternalServerError, "INTERNAL_ERROR"
	message := "internal error"
	switch {
	case errors.Is(err, fleet.ErrUnknownScenario):
		status, code, message = http.StatusNotFound, "SCENARIO_NOT_FOUND", err.Error()
	case errors.Is(err, fleet.ErrNotFound):
		status, code, message = http.StatusNotFound, "CHARGER_NOT_FOUND", err.Error()
	case errors.Is(err, fleet.ErrExists):
		status, code, message = http.StatusConflict, "CHARGER_EXISTS", err.Error()
	case errors.Is(err, fleet.ErrLimit):
		status, code, message = http.StatusConflict, "CHARGER_LIMIT", err.Error()
	case errors.Is(err, fleet.ErrDefaultProtected):
		status, code, message = http.StatusConflict, "DEFAULT_CHARGER", err.Error()
	case errors.Is(err, fleet.ErrInvalid):
		status, code, message = http.StatusBadRequest, "INVALID_CHARGER", err.Error()
	case errors.Is(err, errPlaintext):
		status, code, message = http.StatusBadRequest, "PLAINTEXT_AUTH_REFUSED", err.Error()
	}
	middleware.WriteError(w, status, code, message)
}

// connectorRoutes are the per-connector actions both API versions share.
func connectorRoutes(r chi.Router, with chargerRoute) {
	action := func(method func(*handlers.ActionHandler) http.HandlerFunc) http.HandlerFunc {
		return with(func(c *fleet.Charger) http.HandlerFunc {
			return method(handlers.NewActionHandler(c.Service(), c.Reconnect, c.Disconnect))
		})
	}
	type h = handlers.ActionHandler

	r.Post("/plug", action(func(a *h) http.HandlerFunc { return a.PlugCable }))
	r.Post("/unplug", action(func(a *h) http.HandlerFunc { return a.UnplugCable }))
	r.Post("/preparing", action(func(a *h) http.HandlerFunc { return a.SetPreparing }))
	r.Post("/start", action(func(a *h) http.HandlerFunc { return a.StartCharging }))
	r.Post("/stop", action(func(a *h) http.HandlerFunc { return a.StopCharging }))
	r.Post("/authorize", action(func(a *h) http.HandlerFunc { return a.Authorize }))
	r.Post("/fault", action(func(a *h) http.HandlerFunc { return a.SetFault }))
	r.Post("/clear-fault", action(func(a *h) http.HandlerFunc { return a.ClearFault }))
	r.Post("/unavailable", action(func(a *h) http.HandlerFunc { return a.SetUnavailable }))
	r.Post("/available", action(func(a *h) http.HandlerFunc { return a.SetAvailable }))
	r.Post("/reserve", action(func(a *h) http.HandlerFunc { return a.SetReservation }))
	r.Post("/cancel-reservation", action(func(a *h) http.HandlerFunc { return a.CancelReservation }))
	r.Post("/suspend-ev", action(func(a *h) http.HandlerFunc { return a.SuspendEV }))
	r.Post("/suspend-evse", action(func(a *h) http.HandlerFunc { return a.SuspendEVSE }))
	r.Post("/resume", action(func(a *h) http.HandlerFunc { return a.ResumeCharging }))
	// Manual mode actions
	r.Post("/set-status", action(func(a *h) http.HandlerFunc { return a.ManualSetStatus }))
	r.Post("/send-meter", action(func(a *h) http.HandlerFunc { return a.ManualSendNextMeter }))
	r.Get("/meter-queue", action(func(a *h) http.HandlerFunc { return a.ManualGetMeterQueue }))
	r.Delete("/meter-queue", action(func(a *h) http.HandlerFunc { return a.ManualFlushMeterQueue }))
	r.Post("/stop-transaction", action(func(a *h) http.HandlerFunc { return a.ManualSendStopTransaction }))
}

// triggerRoutes are the OCPP trigger endpoints both API versions share.
func triggerRoutes(r chi.Router, with chargerRoute) {
	trigger := func(method func(*handlers.OCPPTriggerHandler) http.HandlerFunc) http.HandlerFunc {
		return with(func(c *fleet.Charger) http.HandlerFunc {
			return method(handlers.NewOCPPTriggerHandler(c.Service()))
		})
	}
	type h = handlers.OCPPTriggerHandler

	r.Post("/boot-notification", trigger(func(t *h) http.HandlerFunc { return t.TriggerBootNotification }))
	r.Post("/status-notification", trigger(func(t *h) http.HandlerFunc { return t.TriggerStatusNotification }))
	r.Post("/meter-values", trigger(func(t *h) http.HandlerFunc { return t.TriggerMeterValues }))
	r.Post("/heartbeat", trigger(func(t *h) http.HandlerFunc { return t.TriggerHeartbeat }))
	r.Post("/authorize", trigger(func(t *h) http.HandlerFunc { return t.TriggerAuthorize }))
	r.Post("/start-transaction", trigger(func(t *h) http.HandlerFunc { return t.TriggerStartTransaction }))
}

func registerV1(r chi.Router, deps RouteDependencies) {
	with := resolveWith(func(*http.Request) (*fleet.Charger, error) { return deps.Fleet.Default() })
	// The CSMS address is internal to whoever hosts the fleet mode.
	serverAddr := deps.ServerAddr
	if deps.FleetMode {
		serverAddr = ""
	}
	status := func(method func(*handlers.StatusHandler) http.HandlerFunc) http.HandlerFunc {
		return with(func(c *fleet.Charger) http.HandlerFunc {
			return method(handlers.NewStatusHandler(c.Service(), deps.Settings, c.ID(), serverAddr, c.Connected))
		})
	}
	station := func(method func(*handlers.ActionHandler) http.HandlerFunc) http.HandlerFunc {
		return with(func(c *fleet.Charger) http.HandlerFunc {
			return method(handlers.NewActionHandler(c.Service(), c.Reconnect, c.Disconnect))
		})
	}
	config := func(method func(*handlers.ConfigHandler) http.HandlerFunc) http.HandlerFunc {
		return with(func(c *fleet.Charger) http.HandlerFunc {
			return method(handlers.NewConfigHandler(c.Service().GetConfigService()))
		})
	}
	simulation := func(method func(*handlers.SimulationHandler) http.HandlerFunc) http.HandlerFunc {
		return with(func(c *fleet.Charger) http.HandlerFunc {
			handle := method(handlers.NewSimulationHandler(c.Service().GetSimulationService()))
			return func(w http.ResponseWriter, req *http.Request) {
				wrapped := chimiddleware.NewWrapResponseWriter(w, req.ProtoMajor)
				handle(wrapped, req)
				if req.Method != http.MethodGet && wrapped.Status() < http.StatusMultipleChoices {
					if err := deps.Fleet.PersistSimulation(c.ID()); err != nil {
						fmt.Printf("Charger %s: could not persist the simulation settings: %v\n", c.ID(), err)
					}
				}
			}
		})
	}
	logs := func(method func(*handlers.LogsHandler) http.HandlerFunc) http.HandlerFunc {
		return with(func(c *fleet.Charger) http.HandlerFunc {
			return method(handlers.NewLogsHandler(c.Logs()))
		})
	}
	type (
		st = handlers.StatusHandler
		ac = handlers.ActionHandler
		cf = handlers.ConfigHandler
		sm = handlers.SimulationHandler
		lg = handlers.LogsHandler
	)

	r.Get("/health", func(w http.ResponseWriter, req *http.Request) {
		w.WriteHeader(200)
		w.Write([]byte(`{"status":"ok"}`))
	})

	r.Route("/status", func(r chi.Router) {
		r.Get("/", status(func(h *st) http.HandlerFunc { return h.GetStatus }))
		r.Get("/station", status(func(h *st) http.HandlerFunc { return h.GetStation }))
		r.Get("/connectors", status(func(h *st) http.HandlerFunc { return h.GetConnectors }))
		r.Get("/connectors/{id}", status(func(h *st) http.HandlerFunc { return h.GetConnector }))
		r.Get("/transactions", status(func(h *st) http.HandlerFunc { return h.GetTransactions }))
		r.Get("/connection", status(func(h *st) http.HandlerFunc { return h.GetConnection }))
	})

	r.Route("/actions", func(r chi.Router) {
		r.Route("/connectors/{id}", func(r chi.Router) { connectorRoutes(r, with) })
		r.Route("/station", func(r chi.Router) {
			r.Post("/boot", station(func(h *ac) http.HandlerFunc { return h.SendBootNotification }))
			r.Post("/heartbeat", station(func(h *ac) http.HandlerFunc { return h.SendHeartbeat }))
			r.Post("/reset", station(func(h *ac) http.HandlerFunc { return h.Reset }))
			r.Post("/reconnect", station(func(h *ac) http.HandlerFunc { return h.Reconnect }))
			r.Post("/disconnect", station(func(h *ac) http.HandlerFunc { return h.Disconnect }))
		})
	})

	r.Route("/config", func(r chi.Router) {
		r.Route("/ocpp", func(r chi.Router) {
			r.Get("/", config(func(h *cf) http.HandlerFunc { return h.GetAllConfig }))
			r.Get("/{key}", config(func(h *cf) http.HandlerFunc { return h.GetConfig }))
			r.Put("/{key}", config(func(h *cf) http.HandlerFunc { return h.SetConfig }))
		})
		r.Route("/simulation", func(r chi.Router) {
			r.Get("/", simulation(func(h *sm) http.HandlerFunc { return h.GetSimulationSettings }))
			r.Put("/", simulation(func(h *sm) http.HandlerFunc { return h.SetSimulationSettings }))
			r.Get("/delays", simulation(func(h *sm) http.HandlerFunc { return h.GetDelays }))
			r.Put("/delays", simulation(func(h *sm) http.HandlerFunc { return h.SetDelays }))
			r.Get("/failures", simulation(func(h *sm) http.HandlerFunc { return h.GetFailureRates }))
			r.Put("/failures", simulation(func(h *sm) http.HandlerFunc { return h.SetFailureRates }))
			r.Get("/errors", simulation(func(h *sm) http.HandlerFunc { return h.GetErrorInjection }))
			r.Put("/errors", simulation(func(h *sm) http.HandlerFunc { return h.SetErrorInjection }))
			r.Get("/transaction", simulation(func(h *sm) http.HandlerFunc { return h.GetTransactionSettings }))
			r.Put("/transaction", simulation(func(h *sm) http.HandlerFunc { return h.SetTransactionSettings }))
			r.Post("/reset", simulation(func(h *sm) http.HandlerFunc { return h.ResetSimulation }))
			r.Get("/manual-mode", simulation(func(h *sm) http.HandlerFunc { return h.GetManualMode }))
			r.Put("/manual-mode", simulation(func(h *sm) http.HandlerFunc { return h.SetManualMode }))
		})
	})

	r.Route("/logs", func(r chi.Router) {
		r.Get("/messages", logs(func(h *lg) http.HandlerFunc { return h.GetLogs }))
		r.Delete("/messages", logs(func(h *lg) http.HandlerFunc { return h.ClearLogs }))
	})

	r.Route("/ocpp/trigger", func(r chi.Router) { triggerRoutes(r, with) })

	if deps.FleetMode {
		return
	}

	// Simulator settings, editable from the Config tab
	settingsHandler := handlers.NewSettingsHandler(deps.Settings, deps.Runtime)
	r.Route("/settings", func(r chi.Router) {
		r.Get("/", settingsHandler.GetSettings)
		r.Put("/", settingsHandler.UpdateSettings)
	})

	// End-to-end pipeline cockpit
	if deps.Pipeline != nil {
		pipelineHandler := handlers.NewPipelineHandler(deps.Pipeline)
		r.Route("/pipeline", func(r chi.Router) {
			r.Get("/state", pipelineHandler.GetState)
			r.Post("/start-context", pipelineHandler.StartContext)
			r.Post("/action", pipelineHandler.RunAction)
		})
	}
}

func registerStatic(router *chi.Mux, protect func(http.Handler) http.Handler) {
	staticPath := findStaticPath()
	if staticPath == "" {
		return
	}

	// The unified cockpit lives at /, served by the file server below. The old
	// standalone pages redirect onto their tab so bookmarks keep working, and
	// the full legacy panel stays reachable during the transition.
	router.Method(http.MethodGet, "/legacy", protect(revalidate(servePage(staticPath, "legacy.html"))))
	router.Method(http.MethodGet, "/simple", protect(redirectTo("/#carregador")))
	router.Method(http.MethodGet, "/ocpi", protect(redirectTo("/#parceiros")))

	files := protect(revalidate(http.FileServer(http.Dir(staticPath))))
	router.Method(http.MethodGet, "/*", files)
	router.Method(http.MethodHead, "/*", files)
}

// revalidate forbids the browser from reusing a cached asset without asking.
// The file server only sends Last-Modified, and with no Cache-Control a browser
// is free to guess a freshness window from the file's age — which after a
// redeploy means a fresh index.html running yesterday's app.js. "no-cache"
// still allows a cheap 304, it just removes the guessing.
func revalidate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		next.ServeHTTP(w, r)
	})
}

// servePage serves a single HTML file from the static directory.
func servePage(staticPath, file string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeFile(w, r, filepath.Join(staticPath, file))
	})
}

// redirectTo permanently points an old page at its tab in the cockpit.
func redirectTo(target string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target, http.StatusFound)
	})
}

// findStaticPath finds the web/static directory
func findStaticPath() string {
	// Try common locations
	paths := []string{
		"web/static",
		"./web/static",
		"../web/static",
		// Reached from a package directory two levels down, as the tests are.
		"../../web/static",
	}

	// Also try relative to executable
	if execPath, err := os.Executable(); err == nil {
		execDir := filepath.Dir(execPath)
		paths = append(paths, filepath.Join(execDir, "web/static"))
	}

	for _, p := range paths {
		if info, err := os.Stat(p); err == nil && info.IsDir() {
			return p
		}
	}

	return ""
}

// parseIntQuery reads a non-negative integer query parameter.
func parseIntQuery(r *http.Request, name string, fallback int64) (int64, bool) {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return fallback, true
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	return value, err == nil && value >= 0
}
