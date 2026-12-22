package entities

import "time"

// ChargerDefinition is what is persisted about one virtual charger. Runtime
// state, transactions included, is not.
type ChargerDefinition struct {
	ID           string    `json:"id"`
	Connectors   int       `json:"connectors"`
	OCPPPassword string    `json:"ocppPassword,omitempty"`
	Vendor       string    `json:"vendor,omitempty"`
	Model        string    `json:"model,omitempty"`
	AutoConnect  bool      `json:"autoConnect"`
	Default      bool      `json:"default,omitempty"`
	CreatedAt    time.Time `json:"createdAt"`
	// Simulation is nil until the settings are changed through the fleet API.
	Simulation *SimulationSnapshot     `json:"simulation,omitempty"`
	Charging   map[int]ChargingProfile `json:"charging,omitempty"`
}
