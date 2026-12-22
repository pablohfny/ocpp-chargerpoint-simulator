// Package messaging is the OCPP-J 1.6 transport of one virtual charger.
package messaging

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"strings"
	"sync"
	"time"

	"EV-Client-Simulator/app/domain/entities"

	"github.com/gorilla/websocket"
)

// Subprotocol is the OCPP-J 1.6 WebSocket subprotocol.
const Subprotocol = "ocpp1.6"

const (
	// DefaultCallTimeout is how long one of our calls waits for its answer.
	DefaultCallTimeout = 30 * time.Second
	// DefaultPingInterval is the WebSocket keepalive period.
	DefaultPingInterval = 30 * time.Second

	writeTimeout  = 10 * time.Second
	maxFrameBytes = 64 << 10
	maxQueuedCall = 1000
	// stableSession is how long a connection must last to reset the backoff.
	stableSession = 10 * time.Second
)

// Connection states.
const (
	StatusDisconnected = "disconnected"
	StatusConnecting   = "connecting"
	StatusConnected    = "connected"
)

var (
	// ErrNotConnected is returned for messages that cannot wait for a link.
	ErrNotConnected = errors.New("not connected")
	// ErrCallTimeout reports a call the server never answered.
	ErrCallTimeout = errors.New("call timed out")
)

// State is the observable state of the link.
type State struct {
	Status    string `json:"status"`
	LastError string `json:"lastError,omitempty"`
	// Attempts counts dials since the last established connection.
	Attempts int `json:"reconnectAttempts"`
	// Category classifies LastError for callers who must not see it.
	Category string `json:"-"`
}

// Hooks are the callbacks into the charger. They must not call Disconnect.
type Hooks struct {
	// Receive gets every inbound message in order, with the frame as received.
	// ctx ends with the connection.
	Receive func(ctx context.Context, message entities.Message, raw []byte)
	// Sent gets every message written to the socket.
	Sent func(message entities.Message, raw []byte)
	// OnConnect returns the calls that must be sent first on a new connection.
	OnConnect func() []entities.Message
	// CallFailed is told about calls that will never be answered.
	CallFailed func(call entities.Message, err error)
	// Outgoing shapes our calls before they are written: hold one back, or
	// lose it altogether.
	Outgoing func(call entities.Message) (delay time.Duration, drop bool)
}

// Options configure a Client.
type Options struct {
	ChargerID      string
	ServerAddr     string
	Password       string
	AllowPlaintext bool
	CallTimeout    time.Duration
	PingInterval   time.Duration
	InitialBackoff time.Duration
	MaxBackoff     time.Duration
	Hooks          Hooks
}

type pendingCall struct {
	id     string
	answer chan struct{}
}

// Client keeps one charger connected to the CSMS. It allows one outstanding
// call at a time, as OCPP-J requires, and queues the rest.
type Client struct {
	options Options

	mu        sync.Mutex
	state     State
	conn      *websocket.Conn
	cancel    context.CancelFunc
	stopped   chan struct{}
	queue     []entities.Message
	queueWake chan struct{}
	pending   *pendingCall
	closed    bool
	// wake ends a Suspend early.
	wake chan struct{}

	// writeMu serializes data frames on the socket.
	writeMu sync.Mutex
	// lifecycle serializes Connect and Disconnect.
	lifecycle sync.Mutex
}

// NewClient builds a disconnected client.
func NewClient(options Options) *Client {
	if options.CallTimeout <= 0 {
		options.CallTimeout = DefaultCallTimeout
	}
	if options.PingInterval <= 0 {
		options.PingInterval = DefaultPingInterval
	}
	if options.InitialBackoff <= 0 {
		options.InitialBackoff = 500 * time.Millisecond
	}
	if options.MaxBackoff <= 0 {
		options.MaxBackoff = 30 * time.Second
	}
	return &Client{
		options:   options,
		state:     State{Status: StatusDisconnected},
		queueWake: make(chan struct{}, 1),
	}
}

// State returns the current link state.
func (client *Client) State() State {
	client.mu.Lock()
	defer client.mu.Unlock()
	return client.state
}

// Connected reports whether the socket is up.
func (client *Client) Connected() bool {
	return client.State().Status == StatusConnected
}

// SetPassword changes the credential used by the next dial.
func (client *Client) SetPassword(password string) {
	client.mu.Lock()
	defer client.mu.Unlock()
	client.options.Password = password
}

// Connect starts the connection loop, which retries forever. It is a no-op when
// the loop already runs. The returned channel reports the first dial.
func (client *Client) Connect() <-chan error {
	client.lifecycle.Lock()
	defer client.lifecycle.Unlock()

	first := make(chan error, 1)

	client.mu.Lock()
	defer client.mu.Unlock()
	if client.closed {
		first <- ErrNotConnected
		return first
	}
	if client.cancel != nil {
		select {
		case client.wake <- struct{}{}:
		default:
		}
		if client.state.Status == StatusConnected {
			first <- nil
		} else {
			first <- ErrNotConnected
		}
		return first
	}

	client.startLocked(first, 0)
	return first
}

func (client *Client) startLocked(first chan<- error, hold time.Duration) {
	ctx, cancel := context.WithCancel(context.Background())
	client.cancel = cancel
	client.stopped = make(chan struct{})
	client.wake = make(chan struct{}, 1)
	client.state = State{Status: StatusConnecting}
	if hold > 0 {
		client.state = State{Status: StatusDisconnected, LastError: "offline by scenario"}
	}
	go client.run(ctx, client.stopped, client.wake, first, hold)
}

// Suspend drops the link without a close handshake, stays offline for the
// given time and then reconnects. Connect ends the wait early.
func (client *Client) Suspend(offline time.Duration) {
	client.lifecycle.Lock()
	defer client.lifecycle.Unlock()

	client.stop(false)

	client.mu.Lock()
	defer client.mu.Unlock()
	if !client.closed {
		client.startLocked(make(chan error, 1), offline)
	}
}

// WriteRaw puts a frame on the wire as is, to simulate a broken charger.
func (client *Client) WriteRaw(frame []byte) error {
	client.mu.Lock()
	conn := client.conn
	client.mu.Unlock()
	if conn == nil {
		return ErrNotConnected
	}
	client.writeMu.Lock()
	defer client.writeMu.Unlock()
	if err := conn.SetWriteDeadline(time.Now().Add(writeTimeout)); err != nil {
		return err
	}
	return conn.WriteMessage(websocket.TextMessage, frame)
}

// Disconnect closes the socket and stops reconnecting. Queued transaction
// messages are kept for the next connection.
func (client *Client) Disconnect() {
	client.lifecycle.Lock()
	defer client.lifecycle.Unlock()
	client.stop(true)
}

// stop ends the connection loop. The caller holds lifecycle.
func (client *Client) stop(polite bool) {
	client.mu.Lock()
	cancel, stopped, conn := client.cancel, client.stopped, client.conn
	client.cancel = nil
	client.mu.Unlock()

	if cancel == nil {
		return
	}
	if conn != nil && polite {
		_ = conn.WriteControl(websocket.CloseMessage,
			websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), time.Now().Add(time.Second))
	}
	cancel()
	if conn != nil {
		_ = conn.Close()
	}
	<-stopped

	client.mu.Lock()
	client.state = State{Status: StatusDisconnected}
	client.mu.Unlock()
}

// Close disconnects for good; later Connect calls do nothing.
func (client *Client) Close() {
	client.mu.Lock()
	client.closed = true
	client.mu.Unlock()
	client.Disconnect()
}

// Send queues a call, or writes a result or error right away: answers must not
// wait behind our own calls.
func (client *Client) Send(message entities.Message) error {
	if message.Type != entities.MessageTypeCall {
		return client.write(message)
	}

	client.mu.Lock()
	connected := client.state.Status == StatusConnected
	if !connected && !survivesOffline(message) {
		client.mu.Unlock()
		client.fail(message, ErrNotConnected)
		return ErrNotConnected
	}

	var dropped []entities.Message
	client.queue = append(client.queue, message)
	for len(client.queue) > maxQueuedCall {
		dropped = append(dropped, client.queue[0])
		client.queue = client.queue[1:]
	}
	client.mu.Unlock()

	for _, call := range dropped {
		client.fail(call, errors.New("send queue full"))
	}
	client.wakeQueue()
	return nil
}

// survivesOffline reports the transaction messages OCPP wants delivered late.
func survivesOffline(message entities.Message) bool {
	switch message.Action {
	case "StartTransaction", "StopTransaction", "MeterValues":
		return true
	}
	return false
}

func (client *Client) wakeQueue() {
	select {
	case client.queueWake <- struct{}{}:
	default:
	}
}

func (client *Client) fail(call entities.Message, err error) {
	if client.options.Hooks.CallFailed != nil {
		client.options.Hooks.CallFailed(call, err)
	}
}

func (client *Client) write(message entities.Message) error {
	raw, err := message.ConvertToRawMessage()
	if err != nil {
		return err
	}

	client.mu.Lock()
	conn := client.conn
	client.mu.Unlock()
	if conn == nil {
		return ErrNotConnected
	}

	client.writeMu.Lock()
	defer client.writeMu.Unlock()
	if err := conn.SetWriteDeadline(time.Now().Add(writeTimeout)); err != nil {
		_ = conn.Close()
		return err
	}
	// Logged before the write so the answer is never recorded ahead of it.
	if client.options.Hooks.Sent != nil {
		client.options.Hooks.Sent(message, raw)
	}
	if err := conn.WriteMessage(websocket.TextMessage, raw); err != nil {
		_ = conn.Close() // the read loop notices and reconnects
		return err
	}
	fmt.Printf("Charger %s: sent %s\n", client.options.ChargerID, describe(message))
	return nil
}

// describe names a message without its payload, which may hold idTags or keys.
func describe(message entities.Message) string {
	message.Action = entities.Truncate(message.Action, entities.MaxEnumLength)
	message.ErrorCode = entities.Truncate(message.ErrorCode, entities.MaxEnumLength)
	switch message.Type {
	case entities.MessageTypeCall:
		return fmt.Sprintf("CALL %q %q", message.Action, message.ID)
	case entities.MessageTypeCallResult:
		return fmt.Sprintf("CALLRESULT %q", message.ID)
	default:
		return fmt.Sprintf("CALLERROR %q %q", message.ID, message.ErrorCode)
	}
}

func (client *Client) run(ctx context.Context, stopped, wake chan struct{}, first chan<- error, hold time.Duration) {
	defer close(stopped)

	backoff := client.options.InitialBackoff
	reported := false
	report := func(err error) {
		if !reported {
			reported = true
			first <- err
		}
	}
	defer report(ErrNotConnected)

	if hold > 0 {
		select {
		case <-ctx.Done():
			return
		case <-wake:
		case <-time.After(hold):
		}
	}

	for attempt := 1; ctx.Err() == nil; attempt++ {
		previous := client.State()
		client.setState(ctx, State{Status: StatusConnecting, Attempts: attempt, LastError: previous.LastError, Category: previous.Category})

		conn, err := client.dial(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			fmt.Printf("Charger %s: connection attempt %d failed: %v\n", client.options.ChargerID, attempt, err)
			client.setState(ctx, State{Status: StatusDisconnected, Attempts: attempt, LastError: err.Error(), Category: Category(err)})
			report(err)
		} else {
			fmt.Printf("Charger %s: connected\n", client.options.ChargerID)
			started := time.Now()
			err = client.session(ctx, conn, func() { report(nil) })
			if ctx.Err() != nil {
				return
			}
			fmt.Printf("Charger %s: connection lost: %v\n", client.options.ChargerID, err)
			client.setState(ctx, State{Status: StatusDisconnected, LastError: err.Error(), Category: Category(err)})
			if time.Since(started) >= stableSession {
				backoff, attempt = client.options.InitialBackoff, 0
			}
		}

		// Half fixed, half random, so a restarted CSMS is not stampeded.
		wait := backoff/2 + rand.N(backoff/2+1)
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		backoff = min(time.Duration(float64(backoff)*1.5), client.options.MaxBackoff)
	}
}

func (client *Client) setState(ctx context.Context, state State) {
	client.mu.Lock()
	defer client.mu.Unlock()
	if ctx.Err() == nil {
		client.state = state
	}
}

func (client *Client) dial(ctx context.Context) (*websocket.Conn, error) {
	client.mu.Lock()
	password := client.options.Password
	client.mu.Unlock()

	endpoint, err := ParseEndpoint(client.options.ServerAddr, client.options.ChargerID)
	if err != nil {
		return nil, err
	}
	if err := CheckPasswordTransport(endpoint, password, client.options.AllowPlaintext); err != nil {
		return nil, err
	}

	header := http.Header{}
	if password != "" {
		credentials := base64.StdEncoding.EncodeToString([]byte(client.options.ChargerID + ":" + password))
		header.Set("Authorization", "Basic "+credentials)
	}

	dialer := &websocket.Dialer{
		Proxy:            http.ProxyFromEnvironment,
		HandshakeTimeout: 10 * time.Second,
		Subprotocols:     []string{Subprotocol},
	}
	conn, response, err := dialer.DialContext(ctx, endpoint.String(), header)
	if err != nil {
		// The error is rebuilt so no URL or header can leak into logs.
		if response != nil {
			return nil, &categorized{statusCategory(response.StatusCode),
				fmt.Errorf("handshake failed with HTTP status %d", response.StatusCode)}
		}
		message := err.Error()
		if endpoint.RawQuery != "" {
			message = strings.ReplaceAll(message, endpoint.RawQuery, "REDACTED")
		}
		return nil, &categorized{Category(err), errors.New(message)}
	}
	if selected := conn.Subprotocol(); selected != "" && selected != Subprotocol {
		_ = conn.Close()
		return nil, &categorized{CategoryProtocol,
			fmt.Errorf("server selected subprotocol %q instead of %s", entities.Truncate(selected, entities.MaxEnumLength), Subprotocol)}
	}
	return conn, nil
}

// session runs one established connection until it breaks.
func (client *Client) session(parent context.Context, conn *websocket.Conn, ready func()) error {
	ctx, cancel := context.WithCancel(parent)
	var workers sync.WaitGroup

	var opening []entities.Message
	if client.options.Hooks.OnConnect != nil {
		opening = client.options.Hooks.OnConnect()
	}

	client.mu.Lock()
	if parent.Err() != nil {
		client.mu.Unlock()
		cancel()
		_ = conn.Close()
		return parent.Err()
	}
	client.conn = conn
	client.queue = append(opening, client.queue...)
	client.state = State{Status: StatusConnected}
	client.mu.Unlock()
	ready()
	// Disconnect may have run before conn was visible to it.
	stopClose := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stopClose()

	// A peer that answers neither pings nor anything else is dead.
	pongWait := 2 * client.options.PingInterval
	extend := func() error { return conn.SetReadDeadline(time.Now().Add(pongWait)) }
	conn.SetReadLimit(maxFrameBytes)
	conn.SetPongHandler(func(string) error { return extend() })
	_ = extend()

	workers.Add(2)
	go func() { defer workers.Done(); client.ping(ctx, conn) }()
	go func() { defer workers.Done(); client.dispatchCalls(ctx) }()

	err := client.read(ctx, conn, extend)

	cancel()
	_ = conn.Close()
	workers.Wait()

	client.mu.Lock()
	client.conn = nil
	client.state.Status = StatusDisconnected
	var lost []entities.Message
	kept := client.queue[:0]
	for _, call := range client.queue {
		if survivesOffline(call) {
			kept = append(kept, call)
		} else {
			lost = append(lost, call)
		}
	}
	client.queue = kept
	client.mu.Unlock()

	for _, call := range lost {
		client.fail(call, ErrNotConnected)
	}
	return err
}

func (client *Client) ping(ctx context.Context, conn *websocket.Conn) {
	ticker := time.NewTicker(client.options.PingInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(writeTimeout)); err != nil {
				_ = conn.Close()
				return
			}
		}
	}
}

func (client *Client) dispatchCalls(ctx context.Context) {
	for ctx.Err() == nil {
		client.mu.Lock()
		if len(client.queue) == 0 {
			client.mu.Unlock()
			select {
			case <-ctx.Done():
				return
			case <-client.queueWake:
				continue
			}
		}
		call := client.queue[0]
		client.queue = client.queue[1:]
		waiting := &pendingCall{id: call.ID, answer: make(chan struct{})}
		client.pending = waiting
		client.mu.Unlock()

		var delay time.Duration
		drop := false
		if client.options.Hooks.Outgoing != nil {
			delay, drop = client.options.Hooks.Outgoing(call)
		}
		var err error
		switch {
		case drop:
			client.mu.Lock()
			client.pending = nil
			client.mu.Unlock()
			client.fail(call, errors.New("lost on purpose"))
			continue
		case delay > 0:
			select {
			case <-time.After(delay):
				err = client.write(call)
			case <-ctx.Done():
				err = ErrNotConnected
			}
		default:
			err = client.write(call)
		}
		if err == nil {
			timer := time.NewTimer(client.options.CallTimeout)
			select {
			case <-waiting.answer:
			case <-timer.C:
				err = ErrCallTimeout
				fmt.Printf("Charger %s: %s timed out\n", client.options.ChargerID, describe(call))
			case <-ctx.Done():
				err = ErrNotConnected
			}
			timer.Stop()
		}

		client.mu.Lock()
		client.pending = nil
		answered := false
		select {
		case <-waiting.answer:
			answered = true
		default:
		}
		// An unanswered transaction message is retried on the next connection.
		retry := !answered && survivesOffline(call) && !errors.Is(err, ErrCallTimeout)
		if retry {
			client.queue = append([]entities.Message{call}, client.queue...)
		}
		client.mu.Unlock()

		if !answered && !retry && err != nil {
			client.fail(call, err)
		}
	}
}

// completePending releases the send slot when the answer belongs to it.
func (client *Client) completePending(id string) {
	client.mu.Lock()
	defer client.mu.Unlock()
	if client.pending != nil && client.pending.id == id {
		select {
		case <-client.pending.answer:
		default:
			close(client.pending.answer)
		}
	}
}

func (client *Client) read(ctx context.Context, conn *websocket.Conn, extend func() error) error {
	for {
		_, raw, err := conn.ReadMessage()
		if err != nil {
			return err
		}
		if err := extend(); err != nil {
			return err
		}
		client.handleFrame(ctx, raw)
	}
}

func (client *Client) handleFrame(ctx context.Context, raw []byte) {
	// A bug in a handler must not take the charger, or the process, down.
	defer func() {
		if recovered := recover(); recovered != nil {
			fmt.Printf("Charger %s: recovered from a panic while handling a message: %v\n", client.options.ChargerID, recovered)
		}
	}()

	message, err := entities.New(raw)
	if err != nil {
		var parseError *entities.ParseError
		if errors.As(err, &parseError) && parseError.ID != "" && parseError.Type == entities.MessageTypeCall {
			_ = client.write(entities.Message{
				Type:             entities.MessageTypeCallError,
				ID:               parseError.ID,
				ErrorCode:        parseError.Code,
				ErrorDescription: "message could not be parsed",
			})
		}
		fmt.Printf("Charger %s: %v\n", client.options.ChargerID, err)
		return
	}

	if message.Type == entities.MessageTypeCallError {
		fmt.Printf("Charger %s: received %s %s\n", client.options.ChargerID, describe(message), quoteShort(message.ErrorDescription))
	}
	if client.options.Hooks.Receive != nil {
		client.options.Hooks.Receive(ctx, message, raw)
	}
	if message.Type != entities.MessageTypeCall {
		// Delivered first, so the handler sees it before the next call goes.
		client.completePending(message.ID)
	}
}

func quoteShort(value string) string {
	if len(value) > 200 {
		value = value[:200]
	}
	quoted, _ := json.Marshal(value)
	return string(quoted)
}
