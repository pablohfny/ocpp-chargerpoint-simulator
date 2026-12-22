package main

import (
	"EV-Client-Simulator/app/fleet"
	"EV-Client-Simulator/app/services"
	"EV-Client-Simulator/config"
	infrastructure_http "EV-Client-Simulator/infrastructure/http"
	"EV-Client-Simulator/infrastructure/messaging"
	"EV-Client-Simulator/infrastructure/persistence"
	interface_http "EV-Client-Simulator/interface/http"
	"EV-Client-Simulator/interface/http/dto"
	"EV-Client-Simulator/interface/http/middleware"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/go-chi/chi/v5"
)

// version is overridden at build time with -ldflags "-X main.version=...".
var version = "2.0.0-dev"

func main() {
	if err := run(); err != nil {
		fmt.Printf("Error: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	cfg := config.Load()

	if err := cfg.Validate(); err != nil {
		return err
	}
	if _, err := messaging.ParseEndpoint(cfg.ServerAddr, "probe"); err != nil {
		return err
	}

	auth := middleware.NewAuthenticator(middleware.AuthConfig{
		Realm:      "NuCharge Simulator",
		User:       cfg.BasicUser(),
		Pass:       cfg.SimPass,
		Token:      cfg.APIToken,
		TrustProxy: cfg.TrustProxy,
	})
	router := interface_http.NewRouter(auth)
	fleetMode := cfg.Mode == config.ModeFleet

	// Settings are env-seeded and then overlaid with whatever the Config tab
	// persisted, so the file wins over the environment on every boot.
	settingsService := services.NewAppSettingsService(
		cfg.BootstrapSettings(),
		persistence.NewAppSettingsStore(cfg.SettingsPath),
	)
	if err := settingsService.Load(); err != nil {
		fmt.Printf("Warning: could not load settings: %v\n", err)
	}

	chargers := fleet.New(fleet.Options{
		ServerAddr:      cfg.ServerAddr,
		AllowPlaintext:  cfg.AllowPlaintextAuth,
		MaxChargers:     cfg.MaxChargers,
		DefaultID:       cfg.DefaultChargerID(),
		Store:           persistence.NewFleetStore(filepath.Join(cfg.DataDir, "fleet.json")),
		BatteryCapacity: settingsService.BatteryCapacityKWh,
		GenericErrors:   fleetMode,
	})
	if err := chargers.Start(); err != nil {
		return err
	}
	defer chargers.Close()

	var pipelineService *services.PipelineService
	if !fleetMode {
		ocpi := setupOCPI(cfg, router, auth, settingsService)
		if charger, err := chargers.Default(); err == nil {
			// The default charger cannot be deleted, so this stays valid.
			pipelineService = services.NewPipelineService(
				charger.Service(), ocpi.partners, ocpi.events, ocpi.commands, settingsService,
			)
		}
	}

	interface_http.RegisterRoutes(router, interface_http.RouteDependencies{
		Fleet:      chargers,
		ServerAddr: cfg.ServerAddr,
		Settings:   settingsService,
		Pipeline:   pipelineService,
		Runtime: dto.RuntimeInfo{
			ServerAddr:   cfg.ServerAddr,
			ClientID:     cfg.ClientID,
			HTTPPort:     cfg.HTTPPort,
			AuthEnabled:  cfg.AuthEnabled(),
			PartnersPath: cfg.OCPIDataPath,
		},
		Auth:      auth,
		FleetMode: fleetMode,
		Version:   version,
	})

	server := infrastructure_http.NewServer(cfg.BindAddr, cfg.HTTPPort, router)

	fmt.Printf("OCPP Simulator %s started (mode %s)\n", version, cfg.Mode)
	fmt.Printf("  Default charger: %q\n", cfg.DefaultChargerID())
	fmt.Printf("  Chargers: %d of %d\n", len(chargers.List()), cfg.MaxChargers)
	fmt.Printf("  HTTP API: http://%s:%s/api/v2\n", cfg.BindAddr, cfg.HTTPPort)
	fmt.Printf("  Data: %s\n", cfg.DataDir)
	if auth.Enabled() {
		fmt.Printf("  Auth: %v\n", auth.Kinds())
	} else {
		fmt.Printf("  Auth: disabled, loopback only\n")
	}

	serveError := make(chan error, 1)
	go func() { serveError <- server.Start() }()

	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM)

	select {
	case <-signals:
		fmt.Println("\nShutting down...")
		return nil
	case err := <-serveError:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return fmt.Errorf("HTTP server: %w", err)
	}
}

// ocpiServices are the OCPI building blocks the pipeline orchestrator reuses.
type ocpiServices struct {
	partners *services.OCPIPartnerService
	events   *services.OCPIEventService
	commands *services.OCPICommandService
}

// setupOCPI wires the OCPI partner simulator and registers its routes.
func setupOCPI(
	cfg *config.Config,
	router *chi.Mux,
	auth *middleware.Authenticator,
	settings *services.AppSettingsService,
) ocpiServices {
	partnerStore := persistence.NewOCPIPartnerStore(cfg.OCPIDataPath)
	eventLog := persistence.NewOCPIEventLog(filepath.Join(filepath.Dir(cfg.OCPIDataPath), "ocpi-events.jsonl"))

	partnerService := services.NewOCPIPartnerService(partnerStore)
	if err := partnerService.Load(); err != nil {
		fmt.Printf("Warning: could not load OCPI partners: %v\n", err)
	}

	eventService := services.NewOCPIEventService(eventLog)
	if err := eventService.Load(); err != nil {
		fmt.Printf("Warning: could not load OCPI events: %v\n", err)
	}

	client := infrastructure_http.NewOCPIClient()
	commandService := services.NewOCPICommandService(partnerService, eventService, client)

	interface_http.RegisterOCPIRoutes(router, interface_http.OCPIDependencies{
		Partners:  partnerService,
		Events:    eventService,
		Commands:  commandService,
		Handshake: services.NewOCPIHandshakeService(partnerService, eventService, client),
		Settings:  settings,
		BasicAuth: auth.Require,
		// Its own count: a platform with a wrong token must not use up the
		// operator's attempts.
		TrustProxy: cfg.TrustProxy,
	})

	return ocpiServices{partners: partnerService, events: eventService, commands: commandService}
}
