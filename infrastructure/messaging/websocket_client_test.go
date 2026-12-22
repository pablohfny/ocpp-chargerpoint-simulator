package messaging

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"EV-Client-Simulator/app/domain/entities"

	"github.com/gorilla/websocket"
)

// fakeCSMS accepts charger connections and hands them to the test.
type fakeCSMS struct {
	server   *httptest.Server
	refusals atomic.Int32
	conns    chan *websocket.Conn
	requests chan *http.Request
	// selectProtocol overrides the negotiated subprotocol.
	selectProtocol string
}

func newFakeCSMS(t *testing.T) *fakeCSMS {
	t.Helper()
	csms := &fakeCSMS{conns: make(chan *websocket.Conn, 16), requests: make(chan *http.Request, 64)}
	csms.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case csms.requests <- r:
		default:
		}
		if csms.refusals.Add(-1) >= 0 {
			http.Error(w, "restarting", http.StatusServiceUnavailable)
			return
		}
		header := http.Header{}
		upgrader := websocket.Upgrader{Subprotocols: []string{Subprotocol}}
		if csms.selectProtocol != "" {
			upgrader.Subprotocols = nil
			header.Set("Sec-WebSocket-Protocol", csms.selectProtocol)
		}
		conn, err := upgrader.Upgrade(w, r, header)
		if err != nil {
			return
		}
		csms.conns <- conn
	}))
	t.Cleanup(csms.server.Close)
	return csms
}

func (f *fakeCSMS) address() string { return strings.TrimPrefix(f.server.URL, "http://") }

func (f *fakeCSMS) accept(t *testing.T) *websocket.Conn {
	t.Helper()
	select {
	case conn := <-f.conns:
		t.Cleanup(func() { conn.Close() })
		return conn
	case <-time.After(5 * time.Second):
		t.Fatal("the charger did not connect")
		return nil
	}
}

// reader pumps frames so tests can assert that nothing arrives, which a read
// deadline cannot do without breaking the connection.
func reader(conn *websocket.Conn) <-chan []any {
	frames := make(chan []any, 64)
	go func() {
		defer close(frames)
		for {
			_, raw, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var frame []any
			if json.Unmarshal(raw, &frame) == nil {
				frames <- frame
			}
		}
	}()
	return frames
}

func expectFrame(t *testing.T, frames <-chan []any) []any {
	t.Helper()
	select {
	case frame, ok := <-frames:
		if !ok {
			t.Fatal("connection closed")
		}
		return frame
	case <-time.After(3 * time.Second):
		t.Fatal("no frame arrived")
		return nil
	}
}

func expectSilence(t *testing.T, frames <-chan []any) {
	t.Helper()
	select {
	case frame := <-frames:
		t.Fatalf("unexpected frame %v", frame)
	case <-time.After(150 * time.Millisecond):
	}
}

func call(id, action string) entities.Message {
	return entities.Message{Type: entities.MessageTypeCall, ID: id, Action: action, Payload: map[string]any{}}
}

func newTestClient(t *testing.T, csms *fakeCSMS, change func(*Options)) *Client {
	t.Helper()
	options := Options{
		ChargerID:      "CP1",
		ServerAddr:     csms.address(),
		InitialBackoff: time.Millisecond,
		MaxBackoff:     2 * time.Millisecond,
	}
	if change != nil {
		change(&options)
	}
	client := NewClient(options)
	t.Cleanup(client.Disconnect)
	return client
}

func TestDialOffersSubprotocolAndBasicAuth(t *testing.T) {
	csms := newFakeCSMS(t)
	client := newTestClient(t, csms, func(o *Options) { o.Password = "s3cret-password" })

	if err := <-client.Connect(); err != nil {
		t.Fatalf("connect: %v", err)
	}

	request := <-csms.requests
	if got := request.Header.Get("Sec-WebSocket-Protocol"); got != "ocpp1.6" {
		t.Errorf("subprotocol = %q", got)
	}
	expected := "Basic " + base64.StdEncoding.EncodeToString([]byte("CP1:s3cret-password"))
	if got := request.Header.Get("Authorization"); got != expected {
		t.Errorf("authorization header is wrong")
	}
	if request.URL.Path != "/CP1" {
		t.Errorf("path = %q", request.URL.Path)
	}
}

func TestDialRejectsAnotherSubprotocol(t *testing.T) {
	csms := newFakeCSMS(t)
	csms.selectProtocol = "ocpp2.0.1"
	client := newTestClient(t, csms, nil)

	err := <-client.Connect()

	if err == nil || !strings.Contains(err.Error(), "subprotocol") {
		t.Fatalf("expected a subprotocol error, got %v", err)
	}
}

func TestOneCallIsOutstandingAtATime(t *testing.T) {
	csms := newFakeCSMS(t)
	client := newTestClient(t, csms, nil)
	<-client.Connect()
	conn := csms.accept(t)
	frames := reader(conn)

	client.Send(call("1", "Heartbeat"))
	client.Send(call("2", "Heartbeat"))

	if frame := expectFrame(t, frames); frame[1] != "1" {
		t.Fatalf("first frame %v", frame)
	}
	expectSilence(t, frames)

	// An answer to a CSMS call does not wait behind our pending call.
	client.Send(entities.Message{Type: entities.MessageTypeCallResult, ID: "srv", Payload: map[string]any{}})
	if frame := expectFrame(t, frames); frame[1] != "srv" {
		t.Fatalf("expected the result to jump the queue, got %v", frame)
	}

	conn.WriteMessage(websocket.TextMessage, []byte(`[3,"1",{}]`))
	if frame := expectFrame(t, frames); frame[1] != "2" {
		t.Fatalf("second frame %v", frame)
	}
}

func TestTimeoutAndCallErrorReleaseTheQueue(t *testing.T) {
	csms := newFakeCSMS(t)
	var mu sync.Mutex
	failed := map[string]error{}
	client := newTestClient(t, csms, func(o *Options) {
		o.CallTimeout = 300 * time.Millisecond
		o.Hooks.CallFailed = func(c entities.Message, err error) {
			mu.Lock()
			defer mu.Unlock()
			failed[c.ID] = err
		}
	})
	<-client.Connect()
	conn := csms.accept(t)
	frames := reader(conn)

	client.Send(call("silent", "Heartbeat"))
	client.Send(call("refused", "Heartbeat"))
	client.Send(call("last", "Heartbeat"))

	expectFrame(t, frames) // "silent" is never answered
	if frame := expectFrame(t, frames); frame[1] != "refused" {
		t.Fatalf("expected the queue to advance after the timeout, got %v", frame)
	}
	conn.WriteMessage(websocket.TextMessage, []byte(`[4,"refused","InternalError","boom",{}]`))
	if frame := expectFrame(t, frames); frame[1] != "last" {
		t.Fatalf("expected the queue to advance after CALLERROR, got %v", frame)
	}

	mu.Lock()
	defer mu.Unlock()
	if !errors.Is(failed["silent"], ErrCallTimeout) {
		t.Errorf("silent failed with %v", failed["silent"])
	}
}

func TestMalformedCallsGetCallErrorAndKeepTheLink(t *testing.T) {
	csms := newFakeCSMS(t)
	client := newTestClient(t, csms, func(o *Options) {
		o.Hooks.Receive = func(context.Context, entities.Message, []byte) { panic("handler bug") }
	})
	<-client.Connect()
	conn := csms.accept(t)
	frames := reader(conn)

	for _, bad := range []string{`[]`, `[2]`, `{}`, `nonsense`, `[2,"a","Reset","not-an-object"]`, `[2,"b","Reset",{}]`} {
		conn.WriteMessage(websocket.TextMessage, []byte(bad))
	}

	frame := expectFrame(t, frames)
	if frame[0] != float64(4) || frame[1] != "a" || frame[2] != "FormationViolation" {
		t.Fatalf("unexpected reply %v", frame)
	}
	client.Send(call("alive", "Heartbeat"))
	if frame := expectFrame(t, frames); frame[1] != "alive" {
		t.Fatalf("the link died: %v", frame)
	}
}

func TestReconnectsForeverAndReopensWithOnConnect(t *testing.T) {
	csms := newFakeCSMS(t)
	csms.refusals.Store(30)
	client := newTestClient(t, csms, func(o *Options) {
		o.Hooks.OnConnect = func() []entities.Message { return []entities.Message{call("boot", "BootNotification")} }
	})

	// The first dial fails, and that must not stop the loop.
	if err := <-client.Connect(); err == nil {
		t.Fatal("expected the first dial to fail")
	}
	conn := csms.accept(t)
	if frame := expectFrame(t, reader(conn)); frame[2] != "BootNotification" {
		t.Fatalf("first frame %v", frame)
	}

	conn.Close()
	second := csms.accept(t)
	if frame := expectFrame(t, reader(second)); frame[2] != "BootNotification" {
		t.Fatalf("first frame after reconnect %v", frame)
	}
}

func TestDisconnectStopsRetrying(t *testing.T) {
	csms := newFakeCSMS(t)
	csms.refusals.Store(1 << 30)
	client := newTestClient(t, csms, nil)
	<-client.Connect()

	done := make(chan struct{})
	go func() { client.Disconnect(); client.Disconnect(); close(done) }()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Disconnect did not return")
	}
	if state := client.State(); state.Status != StatusDisconnected {
		t.Errorf("state = %+v", state)
	}
}

func TestCloseIsFinal(t *testing.T) {
	csms := newFakeCSMS(t)
	client := newTestClient(t, csms, nil)

	client.Close()

	if err := <-client.Connect(); !errors.Is(err, ErrNotConnected) || client.State().Status != StatusDisconnected {
		t.Errorf("a closed client must stay down: %v %+v", err, client.State())
	}
}

func TestTransactionMessagesSurviveOffline(t *testing.T) {
	csms := newFakeCSMS(t)
	client := newTestClient(t, csms, nil)

	if err := client.Send(call("hb", "Heartbeat")); !errors.Is(err, ErrNotConnected) {
		t.Errorf("heartbeat offline: %v", err)
	}
	if err := client.Send(call("stop", "StopTransaction")); err != nil {
		t.Fatalf("stop offline: %v", err)
	}

	client.Connect()
	if frame := expectFrame(t, reader(csms.accept(t))); frame[1] != "stop" {
		t.Fatalf("frame %v", frame)
	}
}

func TestSilentPeerIsDetected(t *testing.T) {
	csms := newFakeCSMS(t)
	client := newTestClient(t, csms, func(o *Options) { o.PingInterval = 50 * time.Millisecond })
	<-client.Connect()

	// A peer that never reads never answers pings.
	csms.accept(t)
	csms.accept(t)
}

func TestParseEndpoint(t *testing.T) {
	tests := []struct{ input, expected string }{
		{"localhost:3001", "ws://localhost:3001/CP1"},
		{"ws://example.com", "ws://example.com/CP1"},
		{"wss://example.com:443/ocpp/1.6/", "wss://example.com:443/ocpp/1.6/CP1"},
		{"wss://example.com/a%20b", "wss://example.com/a%20b/CP1"},
		{"http://example.com", ""},
		{"ws://user:pass@example.com", ""},
		{"", ""},
	}
	for _, test := range tests {
		endpoint, err := ParseEndpoint(test.input, "CP1")
		actual := ""
		if err == nil {
			actual = endpoint.String()
		}
		if actual != test.expected {
			t.Errorf("ParseEndpoint(%q) = %q, %v; expected %q", test.input, actual, err, test.expected)
		}
	}
}

func TestPasswordNeedsTLSOffLoopback(t *testing.T) {
	tests := []struct {
		server  string
		allow   bool
		refused bool
	}{
		{"ws://10.0.0.5:3001", false, true},
		{"csms.example.com:80", false, true},
		{"ws://10.0.0.5:3001", true, false},
		{"wss://csms.example.com", false, false},
		{"localhost:3001", false, false},
		{"ws://127.0.0.1", false, false},
		{"ws://[::1]:9000", false, false},
		{"ws://localhost.example.com", false, true},
	}
	for _, test := range tests {
		endpoint, err := ParseEndpoint(test.server, "CP1")
		if err != nil {
			t.Fatal(err)
		}
		actual := CheckPasswordTransport(endpoint, "password", test.allow) != nil
		if actual != test.refused {
			t.Errorf("%s allow=%v: refused = %v", test.server, test.allow, actual)
		}
	}
}

func TestSuspendDropsAndComesBack(t *testing.T) {
	csms := newFakeCSMS(t)
	client := newTestClient(t, csms, nil)
	<-client.Connect()
	first := reader(csms.accept(t))

	started := time.Now()
	client.Suspend(300 * time.Millisecond)

	select {
	case _, open := <-first:
		if open {
			t.Fatal("unexpected frame")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the socket stayed open")
	}
	if state := client.State(); state.Status != StatusDisconnected {
		t.Errorf("state while offline = %+v", state)
	}
	csms.accept(t)
	if offline := time.Since(started); offline < 300*time.Millisecond {
		t.Errorf("came back after %v", offline)
	}

	// Connect ends the wait early.
	client.Suspend(time.Hour)
	client.Connect()
	csms.accept(t)
}

func TestOversizedFrameDropsTheLink(t *testing.T) {
	csms := newFakeCSMS(t)
	received := make(chan struct{}, 1)
	client := newTestClient(t, csms, func(o *Options) {
		o.Hooks.Receive = func(context.Context, entities.Message, []byte) { received <- struct{}{} }
	})
	<-client.Connect()
	conn := csms.accept(t)

	conn.WriteMessage(websocket.TextMessage, []byte(`[2,"a","DataTransfer",{"data":"`+strings.Repeat("a", 100<<10)+`"}]`))

	csms.accept(t) // reconnected
	select {
	case <-received:
		t.Error("the oversized frame was delivered")
	default:
	}
}
