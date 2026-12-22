package persistence

import (
	"encoding/json"
	"fmt"
	"os"

	"EV-Client-Simulator/app/domain/entities"
)

// FleetStore persists the fleet definition.
type FleetStore struct {
	path string
}

// NewFleetStore creates a store backed by the given file path.
func NewFleetStore(path string) *FleetStore {
	return &FleetStore{path: path}
}

// Load reads the fleet. A missing file is an empty fleet.
func (s *FleetStore) Load() ([]entities.ChargerDefinition, error) {
	data, err := os.ReadFile(s.path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	// Files written by hand or by an older umask are tightened.
	if err := os.Chmod(s.path, 0o600); err != nil {
		return nil, err
	}

	var definitions []entities.ChargerDefinition
	if err := json.Unmarshal(data, &definitions); err != nil {
		return nil, fmt.Errorf("fleet file %s is corrupt: %w", s.path, err)
	}
	return definitions, nil
}

// Save writes the fleet.
func (s *FleetStore) Save(definitions []entities.ChargerDefinition) error {
	data, err := json.MarshalIndent(definitions, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(s.path, data)
}
