package http

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"unicode"

	"EV-Client-Simulator/app/domain/entities"
	"EV-Client-Simulator/app/fleet"
	"EV-Client-Simulator/infrastructure/messaging"
	"EV-Client-Simulator/interface/http/handlers"
	"EV-Client-Simulator/interface/http/middleware"

	"github.com/go-chi/chi/v5"
	chimiddleware "github.com/go-chi/chi/v5/middleware"
)

var errPlaintext = messaging.ErrPlaintextPassword

const (
	defaultLogLimit = 100
	maxLogLimit     = 1000
)

type createChargerRequest struct {
	ID           string `json:"id"`
	Connectors   int    `json:"connectors"`
	OCPPPassword string `json:"ocppPassword"`
	Vendor       string `json:"vendor"`
	Model        string `json:"model"`
	AutoConnect  *bool  `json:"autoConnect"`
}

type patchChargerRequest struct {
	// An empty string removes the password.
	OCPPPassword *string `json:"ocppPassword"`
}

type configRequest struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

func writeJSON(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
}

// decodeStrict rejects unknown fields and trailing data.
func decodeStrict(w http.ResponseWriter, r *http.Request, target any) bool {
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	err := decoder.Decode(target)
	if err == nil {
		if _, trailing := decoder.Token(); trailing != io.EOF {
			err = errors.New("unexpected data after the JSON value")
		}
	}
	if err == nil {
		return true
	}
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		middleware.WriteError(w, http.StatusRequestEntityTooLarge, "BODY_TOO_LARGE", "request body is limited to 1 MiB")
		return false
	}
	// The decoder message names fields and types, never values.
	middleware.WriteError(w, http.StatusBadRequest, "INVALID_REQUEST", "invalid request body: "+err.Error())
	return false
}

func registerV2(r chi.Router, deps RouteDependencies) {
	r.NotFound(func(w http.ResponseWriter, _ *http.Request) {
		middleware.WriteError(w, http.StatusNotFound, "NOT_FOUND", "no such endpoint")
	})
	r.MethodNotAllowed(func(w http.ResponseWriter, _ *http.Request) {
		middleware.WriteError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "method not allowed")
	})

	with := resolveWith(func(req *http.Request) (*fleet.Charger, error) {
		return deps.Fleet.Get(chi.URLParam(req, "chargerID"))
	})

	// Event streams stay outside the request timeout.
	r.Get("/events", func(w http.ResponseWriter, req *http.Request) { streamEvents(w, req, deps.Fleet.Hub(), "") })
	r.Get("/chargers/{chargerID}/events", with(func(c *fleet.Charger) http.HandlerFunc {
		return func(w http.ResponseWriter, req *http.Request) { streamEvents(w, req, deps.Fleet.Hub(), c.ID()) }
	}))

	r.Group(func(r chi.Router) {
		r.Use(chimiddleware.Timeout(requestTimeout))

		r.Get("/info", func(w http.ResponseWriter, _ *http.Request) {
			mode := "full"
			if deps.FleetMode {
				mode = "fleet"
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"version": deps.Version,
				"mode":    mode,
				"limits": map[string]int{
					"maxChargers":   deps.Fleet.MaxChargers(),
					"maxConnectors": fleet.MaxConnectors,
					"maxBodyBytes":  maxBodyBytes,
				},
				"auth": deps.Auth.Kinds(),
			})
		})

		r.Get("/health", func(w http.ResponseWriter, _ *http.Request) {
			type chargerHealth struct {
				ID         string               `json:"id"`
				Connection fleet.ConnectionView `json:"connection"`
			}
			chargers := []chargerHealth{}
			for _, c := range deps.Fleet.List() {
				chargers = append(chargers, chargerHealth{ID: c.ID(), Connection: c.View().Connection})
			}
			writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "chargers": chargers})
		})

		r.Get("/scenarios", func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, http.StatusOK, map[string]any{"scenarios": fleet.Scenarios()})
		})

		r.Get("/chargers", func(w http.ResponseWriter, _ *http.Request) {
			views := []fleet.View{}
			for _, c := range deps.Fleet.List() {
				views = append(views, c.View())
			}
			writeJSON(w, http.StatusOK, map[string]any{"chargers": views})
		})

		r.Post("/chargers", func(w http.ResponseWriter, req *http.Request) {
			var body createChargerRequest
			if !decodeStrict(w, req, &body) {
				return
			}
			charger, err := deps.Fleet.Create(entities.ChargerDefinition{
				ID:           body.ID,
				Connectors:   body.Connectors,
				OCPPPassword: body.OCPPPassword,
				Vendor:       body.Vendor,
				Model:        body.Model,
				AutoConnect:  body.AutoConnect == nil || *body.AutoConnect,
			})
			if err != nil {
				writeFleetError(w, err)
				return
			}
			writeJSON(w, http.StatusCreated, charger.View())
		})

		r.Route("/chargers/{chargerID}", func(r chi.Router) { registerCharger(r, deps, with) })
	})
}

func registerCharger(r chi.Router, deps RouteDependencies, with chargerRoute) {
	view := func(w http.ResponseWriter, c *fleet.Charger) { writeJSON(w, http.StatusOK, c.View()) }

	r.Get("/", with(func(c *fleet.Charger) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { view(w, c) }
	}))

	r.Delete("/", func(w http.ResponseWriter, req *http.Request) {
		if err := deps.Fleet.Delete(chi.URLParam(req, "chargerID")); err != nil {
			writeFleetError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})

	r.Patch("/", with(func(c *fleet.Charger) http.HandlerFunc {
		return func(w http.ResponseWriter, req *http.Request) {
			var body patchChargerRequest
			if !decodeStrict(w, req, &body) {
				return
			}
			if body.OCPPPassword != nil {
				if _, err := deps.Fleet.SetPassword(c.ID(), *body.OCPPPassword); err != nil {
					writeFleetError(w, err)
					return
				}
			}
			view(w, c)
		}
	}))

	command := func(path string, run func(*fleet.Charger)) {
		r.Post("/"+path, with(func(c *fleet.Charger) http.HandlerFunc {
			return func(w http.ResponseWriter, _ *http.Request) {
				run(c)
				view(w, c)
			}
		}))
	}
	command("connect", func(c *fleet.Charger) { c.Connect() })
	command("disconnect", func(c *fleet.Charger) { _ = c.Disconnect() })
	command("boot", func(c *fleet.Charger) { c.Service().TriggerBootNotification() })
	command("heartbeat", func(c *fleet.Charger) { c.Service().TriggerHeartbeat() })
	command("reset", func(c *fleet.Charger) {
		_ = c.Service().GetStation().Reset(entities.ResetTypeSoft)
		c.Service().NotifyStatuses()
	})

	r.Route("/connectors/{id}", func(r chi.Router) {
		connectorRoutes(r, with)

		connector := func(run func(http.ResponseWriter, *http.Request, *fleet.Charger, int)) http.HandlerFunc {
			return with(func(c *fleet.Charger) http.HandlerFunc {
				return func(w http.ResponseWriter, req *http.Request) {
					number, err := strconv.Atoi(chi.URLParam(req, "id"))
					if err != nil || c.Service().GetStation().GetPoint(number) == nil {
						middleware.WriteError(w, http.StatusNotFound, "CONNECTOR_NOT_FOUND", "connector not found")
						return
					}
					run(w, req, c, number)
				}
			})
		}
		r.Get("/charging", connector(func(w http.ResponseWriter, _ *http.Request, c *fleet.Charger, n int) {
			writeJSON(w, http.StatusOK, c.Service().GetStation().GetPoint(n).Profile())
		}))
		// Only the fields sent change; zero clears a field, startSoc excepted.
		r.Put("/charging", connector(func(w http.ResponseWriter, req *http.Request, c *fleet.Charger, n int) {
			var patch entities.ChargingProfile
			if !decodeStrict(w, req, &patch) {
				return
			}
			profile, err := deps.Fleet.SetCharging(c.ID(), n, patch)
			if err != nil {
				writeFleetError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, profile)
		}))
	})

	r.Route("/ocpp/trigger", func(r chi.Router) { triggerRoutes(r, with) })

	r.Get("/simulation", with(func(c *fleet.Charger) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, http.StatusOK, c.Service().GetSimulationService().GetSettings().Snapshot())
		}
	}))
	r.Put("/simulation", with(func(c *fleet.Charger) http.HandlerFunc {
		return func(w http.ResponseWriter, req *http.Request) {
			// Decoded over the current values, so a partial body is a partial change.
			settings := c.Service().GetSimulationService().GetSettings().Snapshot()
			if !decodeStrict(w, req, &settings) {
				return
			}
			if err := validateSimulation(settings); err != nil {
				middleware.WriteError(w, http.StatusBadRequest, "INVALID_SETTINGS", err.Error())
				return
			}
			if _, err := deps.Fleet.SetSimulation(c.ID(), settings); err != nil {
				writeFleetError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, settings)
		}
	}))

	r.Get("/ocpp-config", with(func(c *fleet.Charger) http.HandlerFunc {
		return handlers.NewConfigHandler(c.Service().GetConfigService()).GetAllConfig
	}))
	r.Put("/ocpp-config", with(func(c *fleet.Charger) http.HandlerFunc {
		return func(w http.ResponseWriter, req *http.Request) {
			var body configRequest
			if !decodeStrict(w, req, &body) {
				return
			}
			if entities.TooLong(body.Key, entities.MaxConfigKeyLength) || entities.TooLong(body.Value, entities.MaxConfigValueLength) {
				middleware.WriteError(w, http.StatusBadRequest, "INVALID_REQUEST", "key is limited to 50 characters and value to 500")
				return
			}
			switch c.Service().GetConfigService().ChangeConfiguration(body.Key, body.Value) {
			case entities.ConfigurationStatusAccepted:
				handlers.NewConfigHandler(c.Service().GetConfigService()).GetAllConfig(w, req)
			case entities.ConfigurationStatusRejected:
				middleware.WriteError(w, http.StatusForbidden, "READONLY_CONFIGURATION", "configuration key is read-only")
			default:
				middleware.WriteError(w, http.StatusNotFound, "CONFIG_KEY_NOT_FOUND", "configuration key not found")
			}
		}
	}))

	r.Post("/scenarios/{name}", with(func(c *fleet.Charger) http.HandlerFunc {
		return func(w http.ResponseWriter, req *http.Request) {
			// The body is optional; every parameter has a default.
			params := map[string]json.RawMessage{}
			decoder := json.NewDecoder(req.Body)
			if err := decoder.Decode(&params); err != nil && !errors.Is(err, io.EOF) {
				middleware.WriteError(w, http.StatusBadRequest, "INVALID_REQUEST", "invalid request body")
				return
			}
			name := chi.URLParam(req, "name")
			status, err := c.RunScenario(name, params)
			if err != nil {
				writeFleetError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]string{"scenario": name, "status": status})
		}
	}))

	r.Get("/logs/export", with(func(c *fleet.Charger) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			name := strings.Map(func(r rune) rune {
				if r == '-' || unicode.IsLetter(r) || unicode.IsDigit(r) {
					return r
				}
				return '_'
			}, c.ID())
			w.Header().Set("Content-Type", "application/x-ndjson")
			w.Header().Set("Content-Disposition", `attachment; filename="`+name+`-logs.jsonl"`)
			encoder := json.NewEncoder(w)
			for _, entry := range c.MessageLog(0, 0) {
				if encoder.Encode(entry) != nil {
					return
				}
			}
		}
	}))

	r.Get("/logs", with(func(c *fleet.Charger) http.HandlerFunc {
		return func(w http.ResponseWriter, req *http.Request) {
			after, afterOK := parseIntQuery(req, "afterSeq", 0)
			limit, limitOK := parseIntQuery(req, "limit", defaultLogLimit)
			if !afterOK || !limitOK {
				middleware.WriteError(w, http.StatusBadRequest, "INVALID_REQUEST", "afterSeq and limit must be non-negative integers")
				return
			}
			if limit == 0 || limit > maxLogLimit {
				limit = maxLogLimit
			}
			entries := c.MessageLog(after, int(limit))
			last := after
			if len(entries) > 0 {
				last = entries[len(entries)-1].Seq
			}
			writeJSON(w, http.StatusOK, map[string]any{"chargerId": c.ID(), "lastSeq": last, "entries": entries})
		}
	}))
	r.Delete("/logs", with(func(c *fleet.Charger) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			c.Logs().Clear()
			w.WriteHeader(http.StatusNoContent)
		}
	}))
}

func validateSimulation(s entities.SimulationSnapshot) error {
	for _, rate := range []float64{
		s.FailureRates.AuthorizationFailureRate, s.FailureRates.StartTransactionFailureRate,
		s.FailureRates.StopTransactionFailureRate, s.FailureRates.MeterValuesFailureRate,
		s.FailureRates.HeartbeatFailureRate, s.ErrorInjection.InternalErrorRate,
		s.ErrorInjection.NotImplementedRate, s.ErrorInjection.NotSupportedRate,
		s.ErrorInjection.MessageTimeoutRate, s.ErrorInjection.MalformedMessageRate,
	} {
		if rate < 0 || rate > 1 {
			return errors.New("rates must be between 0 and 1")
		}
	}
	if b := s.ChargingBehavior; b.MeterIncrementIntervalSec < 0 || b.MeterIncrementIntervalSec > 3600 ||
		b.EVDisconnectProbability < 0 || b.EVDisconnectProbability > 1 {
		return errors.New("meterIncrementIntervalSec must be 0 to 3600 and evDisconnectProbability 0 to 1")
	}
	d := s.Delays
	for _, delay := range []int{
		d.BootNotificationDelayMs, d.AuthorizationDelayMs, d.StartTransactionDelayMs,
		d.StopTransactionDelayMs, d.StatusNotificationDelayMs, d.HeartbeatDelayMs,
		d.MeterValuesDelayMs, d.RemoteStartDelayMs, d.RemoteStopDelayMs,
	} {
		if delay < 0 || delay > 600000 {
			return errors.New("delays must be between 0 and 600000 ms")
		}
	}
	tx := s.Transaction
	switch {
	case tx.MeterStepWh <= 0 || tx.MeterStepWh > 1e6:
		return errors.New("meterStepWh must be between 0 and 1000000")
	case tx.StartSOC < 0 || tx.StartSOC > 100 || tx.FinalSOC < 0 || tx.FinalSOC > 100:
		return errors.New("startSOC and finalSOC must be between 0 and 100")
	case tx.StopDelaySec < 0 || tx.StopDelaySec > 86400 || tx.PreparingDurationSec < 0 || tx.PreparingDurationSec > 86400:
		return errors.New("durations must be between 0 and 86400 seconds")
	case tx.FinalSOCBehavior != "" && tx.FinalSOCBehavior != "Finishing" && tx.FinalSOCBehavior != "SuspendedEV":
		return errors.New("finalSOCBehavior must be Finishing or SuspendedEV")
	}
	return nil
}
