package entities

import (
	"encoding/json"
	"errors"
	"fmt"
)

// OCPP-J message type ids.
const (
	MessageTypeCall       int8 = 2
	MessageTypeCallResult int8 = 3
	MessageTypeCallError  int8 = 4
)

type Message struct {
	Type        int8
	ID          string
	Action      string
	Payload     map[string]any
	ConnectorId int
	// ErrorCode and ErrorDescription are set on CALLERROR messages.
	ErrorCode        string `json:",omitempty"`
	ErrorDescription string `json:",omitempty"`
}

func (message Message) ConvertToRawMessage() ([]byte, error) {
	payload := message.Payload
	if payload == nil {
		payload = map[string]any{}
	}

	switch {
	case message.Type == MessageTypeCallError:
		return json.Marshal([]any{message.Type, message.ID, message.ErrorCode, message.ErrorDescription, payload})
	case message.Action == "":
		return json.Marshal([]any{message.Type, message.ID, payload})
	default:
		return json.Marshal([]any{message.Type, message.ID, message.Action, payload})
	}
}

// ParseError describes a frame that is not a valid OCPP-J message. When ID is
// set and Type is a CALL, the peer is owed a CALLERROR with Code.
type ParseError struct {
	Type int8
	ID   string
	Code string
	Err  error
}

func (e *ParseError) Error() string { return "invalid OCPP message: " + e.Err.Error() }

// New parses one OCPP-J frame. It never panics on malformed input.
func New(rawMessage []byte) (Message, error) {
	var parts []json.RawMessage
	var message Message

	fail := func(code, reason string, args ...any) (Message, error) {
		return message, &ParseError{Type: message.Type, ID: message.ID, Code: code, Err: fmt.Errorf(reason, args...)}
	}

	if err := json.Unmarshal(rawMessage, &parts); err != nil {
		return fail("FormationViolation", "not a JSON array: %w", err)
	}
	if len(parts) < 3 {
		return fail("FormationViolation", "array has %d elements", len(parts))
	}
	if err := json.Unmarshal(parts[0], &message.Type); err != nil {
		return fail("FormationViolation", "message type id is not a number")
	}
	if err := json.Unmarshal(parts[1], &message.ID); err != nil || message.ID == "" || len(message.ID) > 36 {
		message.ID = ""
		return fail("FormationViolation", "bad unique id")
	}

	var payload json.RawMessage
	switch message.Type {
	case MessageTypeCall:
		if len(parts) != 4 {
			return fail("FormationViolation", "CALL needs 4 elements")
		}
		if err := json.Unmarshal(parts[2], &message.Action); err != nil || message.Action == "" {
			return fail("FormationViolation", "action is not a string")
		}
		payload = parts[3]
	case MessageTypeCallResult:
		if len(parts) != 3 {
			return fail("FormationViolation", "CALLRESULT needs 3 elements")
		}
		payload = parts[2]
	case MessageTypeCallError:
		if len(parts) < 4 {
			return fail("FormationViolation", "CALLERROR needs at least 4 elements")
		}
		if err := json.Unmarshal(parts[2], &message.ErrorCode); err != nil {
			return fail("FormationViolation", "error code is not a string")
		}
		_ = json.Unmarshal(parts[3], &message.ErrorDescription)
		if len(parts) > 4 {
			_ = json.Unmarshal(parts[4], &message.Payload)
		}
		return message, nil
	default:
		return fail("FormationViolation", "unknown message type %d", message.Type)
	}

	if err := json.Unmarshal(payload, &message.Payload); err != nil || message.Payload == nil {
		return fail("FormationViolation", "%w", errors.New("payload is not a JSON object"))
	}

	return message, nil
}
