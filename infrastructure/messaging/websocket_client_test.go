package messaging

import (
	"EV-Client-Simulator/app/domain/entities"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// useFastBackoff shrinks the reconnect backoff so the tests run in milliseconds.
func useFastBackoff(t *testing.T) {
	t.Helper()
	previousInitial, previousMax := reconnectInitialBackoff, reconnectMaxBackoff
	reconnectInitialBackoff = time.Millisecond
	reconnectMaxBackoff = 2 * time.Millisecond
	t.Cleanup(func() {
		reconnectInitialBackoff, reconnectMaxBackoff = previousInitial, previousMax
	})
}

// newFlakyServer refuses the first refusals handshakes and accepts the rest.
func newFlakyServer(t *testing.T, refusals int32) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var attempts atomic.Int32
	upgrader := websocket.Upgrader{}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) <= refusals {
			http.Error(w, "server restarting", http.StatusServiceUnavailable)
			return
		}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}))
	t.Cleanup(server.Close)

	return server, &attempts
}

func newDisconnectedClient(serverURL string) *WebSocketClient {
	return &WebSocketClient{
		Id:            "virtual",
		mu:            &sync.Mutex{},
		serverAddr:    strings.TrimPrefix(serverURL, "http://"),
		stopReconnect: make(chan struct{}),
	}
}

func TestReconnect_KeepsRetryingPastTenAttempts(t *testing.T) {
	// Arrange
	useFastBackoff(t)
	server, _ := newFlakyServer(t, 30)
	inputClient := newDisconnectedClient(server.URL)
	mockMessages := make(chan entities.Message, 1)
	done := make(chan struct{})

	// Act
	go func() {
		inputClient.reconnect(mockMessages)
		close(done)
	}()

	// Assert
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("reconnect did not finish")
	}
	inputClient.mu.Lock()
	actualConnected := inputClient.isConnected
	inputClient.mu.Unlock()
	if !actualConnected {
		t.Fatal("expected client to reconnect after the server came back")
	}
	_ = inputClient.Disconnect()
}

func TestReconnect_StopsWhenDisconnected(t *testing.T) {
	// Arrange
	useFastBackoff(t)
	server, _ := newFlakyServer(t, 1<<30)
	inputClient := newDisconnectedClient(server.URL)
	mockMessages := make(chan entities.Message, 1)
	done := make(chan struct{})
	go func() {
		inputClient.reconnect(mockMessages)
		close(done)
	}()
	time.Sleep(20 * time.Millisecond)

	// Act
	_ = inputClient.Disconnect()

	// Assert
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("reconnect kept running after Disconnect")
	}
}

func TestNextReconnectBackoff_GrowsUpToTheCap(t *testing.T) {
	// Arrange
	inputCap := 30 * time.Second

	// Act
	actualGrown := nextReconnectBackoff(time.Second, inputCap)
	actualCapped := nextReconnectBackoff(25*time.Second, inputCap)

	// Assert
	if actualGrown != 1500*time.Millisecond {
		t.Fatalf("expected 1.5s, got %v", actualGrown)
	}
	if actualCapped != inputCap {
		t.Fatalf("expected cap %v, got %v", inputCap, actualCapped)
	}
}
