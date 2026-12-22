package config

import (
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"EV-Client-Simulator/app/domain/entities"
)

// Run modes.
const (
	// ModeFull serves everything: UI, OCPI partner simulator and APIs.
	ModeFull = "full"
	// ModeFleet is the hosted mode: APIs only, bearer token only.
	ModeFleet = "fleet"
)

// Minimum secret lengths.
const (
	MinPasswordLength = 12
	MinTokenLength    = 32
)

// Config holds application configuration
type Config struct {
	ServerAddr string
	ClientID   string
	HTTPPort   string

	// ClientIDExplicit is set when CLIENT_ID or --clientId was given.
	ClientIDExplicit bool

	// BindAddr is the address the HTTP server listens on.
	BindAddr string
	// SimUser/SimPass protect the web UI and control APIs with HTTP basic auth.
	// Without any auth method the server only accepts a loopback BindAddr.
	SimUser string
	SimPass string
	// APIToken authenticates services with "Authorization: Bearer".
	APIToken string
	// TrustProxy makes rate limiting read X-Forwarded-For.
	TrustProxy bool

	Mode        string
	MaxChargers int
	// AllowPlaintextAuth lets OCPP passwords travel over ws:// off loopback.
	AllowPlaintextAuth bool
	// DataDir holds fleet.json.
	DataDir string

	// OCPIDataPath is the JSON file holding the OCPI partner profiles.
	OCPIDataPath string
	// SettingsPath is the JSON file holding the UI-editable settings. It sits
	// next to the partner profiles by default.
	SettingsPath string
	// OCPIPublicBaseURL is the default public URL of this simulator, used to
	// build response_url/receiver URLs for new partners.
	OCPIPublicBaseURL string
	// OCPIBaseURL is the default OCPI base URL new partners will command.
	OCPIBaseURL string
	// OCPIDefaultLocation/OCPIDefaultEVSE/OCPIDefaultConnector prefill the
	// START_SESSION form.
	OCPIDefaultLocation  string
	OCPIDefaultEVSE      string
	OCPIDefaultConnector string

	// BatteryCapacityKWh is the virtual EV battery size used to derive the
	// battery percentage shown on the simplified page.
	BatteryCapacityKWh float64
}

// Load loads configuration from flags and environment variables
func Load() *Config {
	config := &Config{}

	flag.StringVar(&config.ServerAddr, "serverAddr", getEnv("SERVER_ADDR", "localhost:3001"), "WebSocket server address")
	flag.StringVar(&config.ClientID, "clientId", getEnv("CLIENT_ID", "virtual"), "Client ID (default: virtual)")
	flag.StringVar(&config.HTTPPort, "httpPort", getEnv("HTTP_PORT", "8080"), "HTTP API port")
	flag.Parse()

	config.ClientIDExplicit = os.Getenv("CLIENT_ID") != ""
	flag.Visit(func(f *flag.Flag) {
		if f.Name == "clientId" {
			config.ClientIDExplicit = true
		}
	})

	config.BindAddr = getEnv("SIM_BIND_ADDR", "127.0.0.1")
	config.APIToken = getEnv("SIM_API_TOKEN", "")
	config.TrustProxy = getEnv("SIM_TRUST_PROXY", "") == "true"
	config.Mode = getEnv("SIM_MODE", ModeFull)
	config.AllowPlaintextAuth = getEnv("OCPP_ALLOW_PLAINTEXT_AUTH", "") == "true"
	// An unparsable value becomes -1 and fails validation.
	config.MaxChargers = 50
	if value := os.Getenv("SIM_MAX_CHARGERS"); value != "" {
		parsed, err := strconv.Atoi(value)
		if err != nil {
			parsed = -1
		}
		config.MaxChargers = parsed
	}

	config.SimUser = getEnv("SIM_USER", "")
	config.SimPass = getEnv("SIM_PASS", "")
	config.OCPIDataPath = getEnv("OCPI_SIM_DATA", "./data/ocpi-partners.json")
	config.OCPIPublicBaseURL = getEnv("OCPI_SIM_PUBLIC_URL", "http://localhost:"+config.HTTPPort)
	config.OCPIBaseURL = getEnv("OCPI_SIM_BASE_URL", "http://localhost:3030")
	config.OCPIDefaultLocation = getEnv("OCPI_SIM_DEFAULT_LOCATION", "")
	config.OCPIDefaultEVSE = getEnv("OCPI_SIM_DEFAULT_EVSE", "")
	config.OCPIDefaultConnector = getEnv("OCPI_SIM_DEFAULT_CONNECTOR", "1")
	config.BatteryCapacityKWh = getEnvFloat("BATTERY_CAPACITY_KWH", 60)
	config.SettingsPath = getEnv("SIM_SETTINGS_FILE", filepath.Join(filepath.Dir(config.OCPIDataPath), "settings.json"))
	config.DataDir = getEnv("SIM_DATA_DIR", filepath.Dir(config.OCPIDataPath))

	return config
}

// BootstrapSettings turns the environment into the defaults the settings
// service starts from. Anything persisted in the settings file wins over these.
func (c *Config) BootstrapSettings() entities.AppSettings {
	return entities.AppSettings{
		OCPIBaseURL:        c.OCPIBaseURL,
		PublicBaseURL:      c.OCPIPublicBaseURL,
		DefaultLocationID:  c.OCPIDefaultLocation,
		DefaultEvseUID:     c.OCPIDefaultEVSE,
		DefaultConnectorID: c.OCPIDefaultConnector,
		BatteryCapacityKWh: c.BatteryCapacityKWh,
	}
}

// AuthEnabled reports whether basic auth should be enforced.
func (c *Config) AuthEnabled() bool {
	return c.BasicUser() != ""
}

// BasicUser is the basic auth user in effect; fleet mode has none.
func (c *Config) BasicUser() string {
	if c.Mode == ModeFleet {
		return ""
	}
	return c.SimUser
}

// DefaultChargerID is the charger the v1 API drives. Fleet mode has one only
// when it is asked for.
func (c *Config) DefaultChargerID() string {
	if c.Mode == ModeFleet && !c.ClientIDExplicit {
		return ""
	}
	return c.ClientID
}

// Validate refuses configurations that would leave the control plane open.
func (c *Config) Validate() error {
	if c.Mode != ModeFull && c.Mode != ModeFleet {
		return fmt.Errorf("SIM_MODE must be %q or %q", ModeFull, ModeFleet)
	}
	if c.MaxChargers < 1 {
		return errors.New("SIM_MAX_CHARGERS must be a positive integer")
	}
	if c.APIToken != "" && len(c.APIToken) < MinTokenLength {
		return fmt.Errorf("SIM_API_TOKEN must have at least %d characters", MinTokenLength)
	}
	if c.Mode == ModeFleet {
		if c.APIToken == "" {
			return errors.New("SIM_API_TOKEN is mandatory in fleet mode")
		}
		return nil
	}

	if (c.SimUser == "") != (c.SimPass == "") {
		return errors.New("SIM_USER and SIM_PASS must be set together")
	}
	if c.SimPass != "" && len(c.SimPass) < MinPasswordLength {
		return fmt.Errorf("SIM_PASS must have at least %d characters", MinPasswordLength)
	}
	if strings.Contains(c.SimUser, ":") {
		return errors.New("SIM_USER must not contain ':'")
	}
	if c.SimUser == "" && c.APIToken == "" && !isLoopback(c.BindAddr) {
		return fmt.Errorf("SIM_BIND_ADDR %q is reachable from the network: set SIM_USER/SIM_PASS or SIM_API_TOKEN", c.BindAddr)
	}
	return nil
}

func isLoopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func getEnv(key, defaultValue string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return defaultValue
}

func getEnvFloat(key string, defaultValue float64) float64 {
	if value := os.Getenv(key); value != "" {
		if parsed, err := strconv.ParseFloat(value, 64); err == nil && parsed > 0 {
			return parsed
		}
	}
	return defaultValue
}
