package entities

import (
	"fmt"
	"sync"
	"time"

	"github.com/google/uuid"
)

// MessageDirection indicates if a message was incoming or outgoing
type MessageDirection string

const (
	DirectionIncoming MessageDirection = "incoming"
	DirectionOutgoing MessageDirection = "outgoing"
)

// MessageLogEntry represents a logged OCPP message
type MessageLogEntry struct {
	ID          string                 `json:"id"`
	Timestamp   time.Time              `json:"timestamp"`
	Direction   MessageDirection       `json:"direction"`
	MessageType int8                   `json:"messageType"`
	MessageID   string                 `json:"messageId"`
	Action      string                 `json:"action"`
	Payload     map[string]interface{} `json:"payload"`
	ConnectorID int                    `json:"connectorId,omitempty"`
	RawMessage  string                 `json:"rawMessage"`

	// Seq increases by one per logged message and survives Clear.
	Seq int64 `json:"-"`
	// Wire is the frame as it crossed the socket.
	Wire string `json:"-"`
	// ReplyTo is the action a result or error answers.
	ReplyTo string `json:"-"`

	size int
}

const (
	// MaxLoggedFrameBytes is how much of one frame the log keeps.
	MaxLoggedFrameBytes = 8 << 10
	// maxLogBytes is the budget of one log, on top of the entry count.
	maxLogBytes = 1 << 20
)

// clip marks what it cut.
func clip(frame string) string {
	if len(frame) <= MaxLoggedFrameBytes {
		return frame
	}
	return Truncate(frame, MaxLoggedFrameBytes) + fmt.Sprintf("...[truncated, %d bytes]", len(frame))
}

// MessageLog maintains a circular buffer of OCPP messages
type MessageLog struct {
	entries    []MessageLogEntry
	maxEntries int
	lastSeq    int64
	bytes      int
	mu         sync.RWMutex
}

// NewMessageLog creates a new message log with specified capacity
func NewMessageLog(maxEntries int) *MessageLog {
	if maxEntries <= 0 {
		maxEntries = 1000
	}
	return &MessageLog{
		entries:    make([]MessageLogEntry, 0, maxEntries),
		maxEntries: maxEntries,
	}
}

// LogMessage adds a message to the log
func (ml *MessageLog) LogMessage(direction MessageDirection, msg Message, rawMessage string) {
	ml.Append(direction, msg, rawMessage, rawMessage, "")
}

// Append adds a message and returns the stored entry.
func (ml *MessageLog) Append(direction MessageDirection, msg Message, rawMessage, wire, replyTo string) MessageLogEntry {
	payload := msg.Payload
	if len(wire) > MaxLoggedFrameBytes || len(rawMessage) > MaxLoggedFrameBytes {
		payload = map[string]any{"truncated": true}
	}

	ml.mu.Lock()
	defer ml.mu.Unlock()

	ml.lastSeq++
	entry := MessageLogEntry{
		ID:          uuid.New().String(),
		Timestamp:   time.Now(),
		Direction:   direction,
		MessageType: msg.Type,
		MessageID:   msg.ID,
		Action:      Truncate(msg.Action, MaxEnumLength),
		Payload:     payload,
		ConnectorID: msg.ConnectorId,
		RawMessage:  clip(rawMessage),
		Seq:         ml.lastSeq,
		Wire:        clip(wire),
		ReplyTo:     Truncate(replyTo, MaxEnumLength),
	}
	// The parsed payload is taken to weigh about as much as its encoding.
	entry.size = 2*len(entry.RawMessage) + len(entry.Wire)

	ml.entries = append(ml.entries, entry)
	ml.bytes += entry.size

	// Circular buffer: remove the oldest while over either cap
	for len(ml.entries) > 1 && (len(ml.entries) > ml.maxEntries || ml.bytes > maxLogBytes) {
		ml.bytes -= ml.entries[0].size
		ml.entries[0] = MessageLogEntry{} // released even before the slice moves
		ml.entries = ml.entries[1:]
	}
	return entry
}

// After returns up to limit entries with Seq greater than afterSeq, oldest first.
func (ml *MessageLog) After(afterSeq int64, limit int) []MessageLogEntry {
	ml.mu.RLock()
	defer ml.mu.RUnlock()

	result := make([]MessageLogEntry, 0)
	for _, entry := range ml.entries {
		if entry.Seq <= afterSeq {
			continue
		}
		result = append(result, entry)
		if limit > 0 && len(result) == limit {
			break
		}
	}
	return result
}

// GetEntries returns log entries with optional filtering
func (ml *MessageLog) GetEntries(filter MessageLogFilter) []MessageLogEntry {
	ml.mu.RLock()
	defer ml.mu.RUnlock()

	result := make([]MessageLogEntry, 0)

	for _, entry := range ml.entries {
		if filter.matches(entry) {
			result = append(result, entry)
		}
	}

	// Apply pagination
	if filter.Offset > 0 {
		if filter.Offset >= len(result) {
			return []MessageLogEntry{}
		}
		result = result[filter.Offset:]
	}

	if filter.Limit > 0 && filter.Limit < len(result) {
		result = result[:filter.Limit]
	}

	return result
}

// GetAllEntries returns all log entries
func (ml *MessageLog) GetAllEntries() []MessageLogEntry {
	ml.mu.RLock()
	defer ml.mu.RUnlock()

	result := make([]MessageLogEntry, len(ml.entries))
	copy(result, ml.entries)
	return result
}

// Clear removes all entries from the log
func (ml *MessageLog) Clear() {
	ml.mu.Lock()
	defer ml.mu.Unlock()

	ml.entries = make([]MessageLogEntry, 0, ml.maxEntries)
	ml.bytes = 0
}

// Count returns the current number of entries
func (ml *MessageLog) Count() int {
	ml.mu.RLock()
	defer ml.mu.RUnlock()

	return len(ml.entries)
}

// MessageLogFilter defines filtering criteria for log queries
type MessageLogFilter struct {
	Direction   *MessageDirection
	Action      string
	ConnectorID *int
	Since       *time.Time
	Until       *time.Time
	Offset      int
	Limit       int
}

// matches checks if a log entry matches the filter criteria
func (f *MessageLogFilter) matches(entry MessageLogEntry) bool {
	if f.Direction != nil && entry.Direction != *f.Direction {
		return false
	}

	if f.Action != "" && entry.Action != f.Action {
		return false
	}

	if f.ConnectorID != nil && entry.ConnectorID != *f.ConnectorID {
		return false
	}

	if f.Since != nil && entry.Timestamp.Before(*f.Since) {
		return false
	}

	if f.Until != nil && entry.Timestamp.After(*f.Until) {
		return false
	}

	return true
}
