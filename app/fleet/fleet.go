// Package fleet runs many independent virtual chargers in one process.
package fleet

import (
	"errors"
	"fmt"
	"regexp"
	"sort"
	"sync"
	"time"
	"unicode"

	"EV-Client-Simulator/app/domain/entities"
	"EV-Client-Simulator/infrastructure/messaging"
)

const (
	// DefaultMaxChargers is the cap when none is configured.
	DefaultMaxChargers = 50
	// MaxConnectors is the largest connector count of one charger.
	MaxConnectors = 4

	defaultVendor = "NuCharge"
	defaultModel  = "VirtualCharger"
)

var idPattern = regexp.MustCompile(`^[A-Za-z0-9]{1,30}$`)

var (
	ErrNotFound         = errors.New("charger not found")
	ErrExists           = errors.New("charger already exists")
	ErrLimit            = errors.New("charger limit reached")
	ErrDefaultProtected = errors.New("the default charger cannot be deleted")
	ErrInvalid          = errors.New("invalid charger")
)

// Store persists the fleet definition.
type Store interface {
	Load() ([]entities.ChargerDefinition, error)
	Save([]entities.ChargerDefinition) error
}

// Options configure a Fleet.
type Options struct {
	ServerAddr     string
	AllowPlaintext bool
	MaxChargers    int
	// DefaultID is the charger the v1 API drives; empty means none.
	DefaultID       string
	Store           Store
	CallTimeout     time.Duration
	PingInterval    time.Duration
	WatchInterval   time.Duration
	BatteryCapacity func() float64
	Hub             *Hub
	// GenericErrors reports connection failures by category only, so callers
	// learn nothing about the network the simulator runs in.
	GenericErrors bool
}

// Fleet owns the charger runtimes.
type Fleet struct {
	options Options

	mu       sync.RWMutex
	chargers map[string]*Charger
	closed   bool
}

// New creates an empty fleet; call Start to restore it.
func New(options Options) *Fleet {
	if options.MaxChargers <= 0 {
		options.MaxChargers = DefaultMaxChargers
	}
	if options.WatchInterval <= 0 {
		options.WatchInterval = 250 * time.Millisecond
	}
	if options.Hub == nil {
		options.Hub = NewHub()
	}
	return &Fleet{options: options, chargers: make(map[string]*Charger)}
}

// Hub is the event stream of the fleet.
func (f *Fleet) Hub() *Hub { return f.options.Hub }

// MaxChargers is the cap on created chargers.
func (f *Fleet) MaxChargers() int { return f.options.MaxChargers }

// Start restores the persisted chargers, ensures the default one exists and
// connects those that ask for it. It never fails because the CSMS is away.
func (f *Fleet) Start() error {
	var definitions []entities.ChargerDefinition
	if f.options.Store != nil {
		stored, err := f.options.Store.Load()
		if err != nil {
			return err
		}
		definitions = stored
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	for _, definition := range definitions {
		isDefault := definition.ID == f.options.DefaultID
		// A former default charger stays, as an ordinary one.
		if definition.Default && !isDefault {
			fmt.Printf("Charger %s is no longer the default charger; it is kept\n", definition.ID)
		}
		definition.Default = isDefault
		if definition.ID == "" || definition.Connectors < 1 || definition.Connectors > MaxConnectors {
			return fmt.Errorf("%w: persisted charger %q", ErrInvalid, definition.ID)
		}
		f.chargers[definition.ID] = newCharger(definition, f.options)
	}

	if id := f.options.DefaultID; id != "" && f.chargers[id] == nil {
		f.chargers[id] = newCharger(entities.ChargerDefinition{
			ID:          id,
			Connectors:  entities.DefaultConnectors,
			Vendor:      defaultVendor,
			Model:       defaultModel,
			AutoConnect: true,
			Default:     true,
			CreatedAt:   time.Now().UTC(),
		}, f.options)
	}

	if err := f.saveLocked(); err != nil {
		return err
	}
	for _, charger := range f.chargers {
		if charger.Definition().AutoConnect {
			charger.Connect()
		}
	}
	return nil
}

// Get returns a charger by id.
func (f *Fleet) Get(id string) (*Charger, error) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	charger, ok := f.chargers[id]
	if !ok {
		return nil, ErrNotFound
	}
	return charger, nil
}

// Default returns the charger of the v1 API.
func (f *Fleet) Default() (*Charger, error) {
	if f.options.DefaultID == "" {
		return nil, ErrNotFound
	}
	return f.Get(f.options.DefaultID)
}

// List returns the chargers, oldest first.
func (f *Fleet) List() []*Charger {
	f.mu.RLock()
	list := make([]*Charger, 0, len(f.chargers))
	for _, charger := range f.chargers {
		list = append(list, charger)
	}
	f.mu.RUnlock()

	sort.Slice(list, func(i, j int) bool {
		a, b := list[i].Definition(), list[j].Definition()
		if !a.CreatedAt.Equal(b.CreatedAt) {
			return a.CreatedAt.Before(b.CreatedAt)
		}
		return a.ID < b.ID
	})
	return list
}

// Create adds a charger and connects it when the definition asks for it.
func (f *Fleet) Create(definition entities.ChargerDefinition) (*Charger, error) {
	if !idPattern.MatchString(definition.ID) {
		return nil, fmt.Errorf("%w: id must be 1 to 30 letters or digits", ErrInvalid)
	}
	if definition.Connectors == 0 {
		definition.Connectors = entities.DefaultConnectors
	}
	if definition.Connectors < 1 || definition.Connectors > MaxConnectors {
		return nil, fmt.Errorf("%w: connectors must be between 1 and %d", ErrInvalid, MaxConnectors)
	}
	if definition.Vendor == "" {
		definition.Vendor = defaultVendor
	}
	if definition.Model == "" {
		definition.Model = defaultModel
	}
	// OCPP 1.6 limits both to 20 characters.
	if entities.TooLong(definition.Vendor, entities.MaxVendorLength) || entities.TooLong(definition.Model, entities.MaxModelLength) {
		return nil, fmt.Errorf("%w: vendor and model are limited to 20 characters", ErrInvalid)
	}
	if err := f.checkPassword(definition.ID, definition.OCPPPassword); err != nil {
		return nil, err
	}
	definition.Default = false
	definition.CreatedAt = time.Now().UTC()

	f.mu.Lock()
	defer f.mu.Unlock()

	if f.closed {
		return nil, errors.New("fleet is shutting down")
	}
	if _, exists := f.chargers[definition.ID]; exists {
		return nil, ErrExists
	}
	if len(f.chargers) >= f.options.MaxChargers {
		return nil, ErrLimit
	}

	charger := newCharger(definition, f.options)
	f.chargers[definition.ID] = charger
	if err := f.saveLocked(); err != nil {
		delete(f.chargers, definition.ID)
		charger.Close()
		return nil, err
	}

	f.options.Hub.Publish(EventChargerCreated, definition.ID, charger.View())
	if definition.AutoConnect {
		charger.Connect()
	}
	return charger, nil
}

func (f *Fleet) checkPassword(id, password string) error {
	if password == "" {
		return nil
	}
	if len(password) > 128 {
		return fmt.Errorf("%w: ocppPassword is limited to 128 characters", ErrInvalid)
	}
	for _, r := range password {
		if unicode.IsControl(r) {
			return fmt.Errorf("%w: ocppPassword holds control characters", ErrInvalid)
		}
	}
	endpoint, err := messaging.ParseEndpoint(f.options.ServerAddr, id)
	if err != nil {
		return err
	}
	return messaging.CheckPasswordTransport(endpoint, password, f.options.AllowPlaintext)
}

// Delete stops and forgets a charger.
func (f *Fleet) Delete(id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	charger, ok := f.chargers[id]
	if !ok {
		return ErrNotFound
	}
	if charger.Definition().Default {
		return ErrDefaultProtected
	}

	delete(f.chargers, id)
	if err := f.saveLocked(); err != nil {
		f.chargers[id] = charger
		return err
	}
	charger.Close()
	f.options.Hub.Publish(EventChargerDeleted, id, map[string]string{"id": id})
	f.options.Hub.Purge(id)
	return nil
}

// update changes a definition and persists it, rolling back on failure.
func (f *Fleet) update(id string, change func(*entities.ChargerDefinition)) (*Charger, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	charger, ok := f.chargers[id]
	if !ok {
		return nil, ErrNotFound
	}
	previous := charger.Definition()
	next := charger.Definition()
	change(&next)
	charger.setDefinition(next)
	if err := f.saveLocked(); err != nil {
		charger.setDefinition(previous)
		return nil, err
	}
	return charger, nil
}

// SetPassword changes the OCPP password and reconnects with it.
func (f *Fleet) SetPassword(id, password string) (*Charger, error) {
	if err := f.checkPassword(id, password); err != nil {
		return nil, err
	}
	charger, err := f.update(id, func(d *entities.ChargerDefinition) { d.OCPPPassword = password })
	if err != nil {
		return nil, err
	}
	charger.client.SetPassword(password)
	charger.client.Disconnect()
	charger.Connect()
	return charger, nil
}

// SetSimulation replaces and persists the simulation settings.
func (f *Fleet) SetSimulation(id string, settings entities.SimulationSnapshot) (*Charger, error) {
	charger, err := f.update(id, func(d *entities.ChargerDefinition) { d.Simulation = &settings })
	if err != nil {
		return nil, err
	}
	charger.service.GetSimulationService().GetSettings().Apply(settings)
	return charger, nil
}

// PersistSimulation saves the settings a charger is running with.
func (f *Fleet) PersistSimulation(id string) error {
	charger, err := f.Get(id)
	if err != nil {
		return err
	}
	settings := charger.service.GetSimulationService().GetSettings().Snapshot()
	_, err = f.update(id, func(d *entities.ChargerDefinition) { d.Simulation = &settings })
	return err
}

// SetCharging merges and persists one connector's charging profile.
func (f *Fleet) SetCharging(id string, connectorID int, patch entities.ChargingProfile) (entities.ChargingProfile, error) {
	var merged entities.ChargingProfile
	charger, err := f.Get(id)
	if err != nil {
		return merged, err
	}
	point := charger.station.GetPoint(connectorID)
	if point == nil {
		return merged, fmt.Errorf("%w: connector %d", ErrNotFound, connectorID)
	}
	if err := patch.Validate(); err != nil {
		return merged, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	_, err = f.update(id, func(d *entities.ChargerDefinition) {
		if d.Charging == nil {
			d.Charging = make(map[int]entities.ChargingProfile)
		}
		merged = point.Profile().Merge(patch)
		d.Charging[connectorID] = merged
	})
	if err != nil {
		return merged, err
	}
	point.SetProfile(merged)
	return merged, nil
}

// Close stops every charger.
func (f *Fleet) Close() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
	for _, charger := range f.chargers {
		charger.Close()
	}
}

func (f *Fleet) saveLocked() error {
	if f.options.Store == nil {
		return nil
	}
	definitions := make([]entities.ChargerDefinition, 0, len(f.chargers))
	for _, charger := range f.chargers {
		definitions = append(definitions, charger.Definition())
	}
	sort.Slice(definitions, func(i, j int) bool { return definitions[i].ID < definitions[j].ID })
	return f.options.Store.Save(definitions)
}
