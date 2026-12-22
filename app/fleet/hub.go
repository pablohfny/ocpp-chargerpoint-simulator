package fleet

import (
	"encoding/json"
	"errors"
	"sync"
)

// Event types pushed to API subscribers.
const (
	EventChargerCreated = "charger.created"
	EventChargerDeleted = "charger.deleted"
	EventChargerState   = "charger.state"
	EventOCPPMessage    = "ocpp.message"
)

const (
	hubRingSize         = 2000
	hubRingBytes        = 8 << 20
	hubSubscriberBuffer = 256

	// MaxSubscribers caps the event streams of the whole process.
	MaxSubscribers = 64
	// MaxSubscribersPerCharger caps the streams of one charger.
	MaxSubscribersPerCharger = 16
)

// ErrTooManySubscribers is returned when a cap is reached.
var ErrTooManySubscribers = errors.New("too many event subscribers")

// Event is one entry of the fleet event stream.
type Event struct {
	ID        int64
	Type      string
	ChargerID string
	Data      json.RawMessage
}

// Hub fans events out and keeps the last ones for Last-Event-ID resume.
type Hub struct {
	mu          sync.Mutex
	ring        []Event
	ringBytes   int
	lastID      int64
	subscribers map[*subscriber]struct{}
}

type subscriber struct {
	chargerID string
	events    chan Event
}

// NewHub creates an empty hub.
func NewHub() *Hub {
	return &Hub{subscribers: make(map[*subscriber]struct{})}
}

// Publish never blocks: a subscriber that cannot keep up is dropped.
func (h *Hub) Publish(eventType, chargerID string, data any) {
	encoded, err := json.Marshal(data)
	if err != nil {
		return
	}

	h.mu.Lock()
	defer h.mu.Unlock()

	h.lastID++
	event := Event{ID: h.lastID, Type: eventType, ChargerID: chargerID, Data: encoded}
	h.ring = append(h.ring, event)
	h.ringBytes += len(event.Data)
	for len(h.ring) > 1 && (len(h.ring) > hubRingSize || h.ringBytes > hubRingBytes) {
		h.ringBytes -= len(h.ring[0].Data)
		h.ring[0] = Event{}
		h.ring = h.ring[1:]
	}

	for sub := range h.subscribers {
		if sub.chargerID != "" && sub.chargerID != chargerID {
			continue
		}
		select {
		case sub.events <- event:
		default:
			delete(h.subscribers, sub)
			close(sub.events)
		}
	}
}

// Subscribe follows one charger, or all when chargerID is empty. With resume
// set it also returns the buffered events after lastEventID. An id from the
// future means the process restarted, so everything buffered is replayed.
// The channel is closed when the subscriber falls behind.
func (h *Hub) Subscribe(chargerID string, lastEventID int64, resume bool) ([]Event, <-chan Event, func(), error) {
	h.mu.Lock()
	defer h.mu.Unlock()

	scoped := 0
	for sub := range h.subscribers {
		if chargerID != "" && sub.chargerID == chargerID {
			scoped++
		}
	}
	if len(h.subscribers) >= MaxSubscribers || scoped >= MaxSubscribersPerCharger {
		return nil, nil, nil, ErrTooManySubscribers
	}

	var replay []Event
	if resume {
		if lastEventID > h.lastID {
			lastEventID = 0
		}
		for _, event := range h.ring {
			// A stream of one charger exists only while it does, so an older
			// deletion of the same id is not its business.
			scopedOut := chargerID != "" && (chargerID != event.ChargerID || event.Type == EventChargerDeleted)
			if event.ID > lastEventID && !scopedOut {
				replay = append(replay, event)
			}
		}
	}

	sub := &subscriber{chargerID: chargerID, events: make(chan Event, hubSubscriberBuffer)}
	h.subscribers[sub] = struct{}{}

	cancel := func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if _, ok := h.subscribers[sub]; ok {
			delete(h.subscribers, sub)
			close(sub.events)
		}
	}
	return replay, sub.events, cancel, nil
}

// Purge forgets everything about a deleted charger, whose id may be taken by
// someone else: its buffered events go and its streams end. The deletion
// notice stays for those who follow the whole fleet.
func (h *Hub) Purge(chargerID string) {
	h.mu.Lock()
	defer h.mu.Unlock()

	kept := make([]Event, 0, len(h.ring))
	h.ringBytes = 0
	for _, event := range h.ring {
		if event.ChargerID == chargerID && event.Type != EventChargerDeleted {
			continue
		}
		kept = append(kept, event)
		h.ringBytes += len(event.Data)
	}
	h.ring = kept

	for sub := range h.subscribers {
		if sub.chargerID == chargerID {
			delete(h.subscribers, sub)
			close(sub.events)
		}
	}
}
