package services

import (
	"errors"
	"sort"
	"sync"

	"EV-Client-Simulator/app/domain/entities"
	"EV-Client-Simulator/infrastructure/persistence"
)

// ErrPartnerNotFound is returned when no profile matches a slug.
var ErrPartnerNotFound = errors.New("partner not found")

// ErrPartnerExists is returned when creating a profile with a taken slug.
var ErrPartnerExists = errors.New("partner already exists")

// OCPIPartnerService owns the OCPI partner profiles and their persistence.
type OCPIPartnerService struct {
	mu       sync.RWMutex
	partners map[string]entities.OCPIPartner
	store    *persistence.OCPIPartnerStore
	// pending holds the token of a registration still in flight.
	pending map[string]string
	saving  sync.Mutex
}

// NewOCPIPartnerService creates a partner service backed by the given store.
func NewOCPIPartnerService(store *persistence.OCPIPartnerStore) *OCPIPartnerService {
	return &OCPIPartnerService{
		partners: make(map[string]entities.OCPIPartner),
		store:    store,
		pending:  make(map[string]string),
	}
}

// Load reads the persisted profiles into memory.
func (s *OCPIPartnerService) Load() error {
	if s.store == nil {
		return nil
	}

	partners, err := s.store.Load()
	if err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	for _, partner := range partners {
		s.partners[partner.Slug] = partner
	}
	return nil
}

// List returns every profile ordered by slug.
func (s *OCPIPartnerService) List() []entities.OCPIPartner {
	s.mu.RLock()
	defer s.mu.RUnlock()

	result := make([]entities.OCPIPartner, 0, len(s.partners))
	for _, partner := range s.partners {
		result = append(result, partner)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Slug < result[j].Slug })
	return result
}

// Get returns a single profile by slug.
func (s *OCPIPartnerService) Get(slug string) (entities.OCPIPartner, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	partner, ok := s.partners[slug]
	if !ok {
		return entities.OCPIPartner{}, ErrPartnerNotFound
	}
	return partner, nil
}

// Create validates and stores a new profile.
func (s *OCPIPartnerService) Create(partner entities.OCPIPartner) (entities.OCPIPartner, error) {
	partner.Normalize()
	if err := partner.Validate(); err != nil {
		return entities.OCPIPartner{}, err
	}

	s.mu.Lock()
	if _, exists := s.partners[partner.Slug]; exists {
		s.mu.Unlock()
		return entities.OCPIPartner{}, ErrPartnerExists
	}
	s.partners[partner.Slug] = partner
	s.mu.Unlock()

	if err := s.persist(); err != nil {
		return entities.OCPIPartner{}, err
	}
	return partner, nil
}

// Update replaces an existing profile. The slug in the path wins over the body.
func (s *OCPIPartnerService) Update(slug string, partner entities.OCPIPartner) (entities.OCPIPartner, error) {
	partner.Slug = slug
	partner.Normalize()
	if err := partner.Validate(); err != nil {
		return entities.OCPIPartner{}, err
	}

	s.mu.Lock()
	if _, exists := s.partners[partner.Slug]; !exists {
		s.mu.Unlock()
		return entities.OCPIPartner{}, ErrPartnerNotFound
	}
	s.partners[partner.Slug] = partner
	s.mu.Unlock()

	if err := s.persist(); err != nil {
		return entities.OCPIPartner{}, err
	}
	return partner, nil
}

// Delete removes a profile.
func (s *OCPIPartnerService) Delete(slug string) error {
	s.mu.Lock()
	if _, exists := s.partners[slug]; !exists {
		s.mu.Unlock()
		return ErrPartnerNotFound
	}
	delete(s.partners, slug)
	s.mu.Unlock()

	return s.persist()
}

// Mutate changes a stored profile and persists it.
func (s *OCPIPartnerService) Mutate(slug string, change func(*entities.OCPIPartner)) (entities.OCPIPartner, error) {
	s.mu.Lock()
	partner, ok := s.partners[slug]
	if !ok {
		s.mu.Unlock()
		return entities.OCPIPartner{}, ErrPartnerNotFound
	}
	change(&partner)
	s.partners[slug] = partner
	s.mu.Unlock()

	return partner, s.persist()
}

// SetPendingToken lets the platform use a token before registration finishes.
// An empty token ends that.
func (s *OCPIPartnerService) SetPendingToken(slug, token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if token == "" {
		delete(s.pending, slug)
		return
	}
	s.pending[slug] = token
}

// Authorizes reports whether a header is valid for the partner right now.
func (s *OCPIPartnerService) Authorizes(slug, header string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	partner, ok := s.partners[slug]
	if !ok {
		return false
	}
	return partner.MatchesAuthorization(header) || entities.MatchesOCPIToken(header, s.pending[slug])
}

// persist writes the current profiles to disk.
func (s *OCPIPartnerService) persist() error {
	// Two saves must not land out of order.
	s.saving.Lock()
	defer s.saving.Unlock()
	if s.store == nil {
		return nil
	}
	return s.store.Save(s.List())
}
