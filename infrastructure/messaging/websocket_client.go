package messaging

import (
	"EV-Client-Simulator/app/domain/entities"
	"fmt"
	"net/url"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

type WebSocketClient struct {
	Id              string
	conn            *websocket.Conn
	mu              *sync.Mutex
	expectedMessage string
	serverAddr      string
	isConnected     bool
	stopReconnect   chan struct{}
	stopped         bool
}

func NewWebsocketClient(serverAddr string, clientId string) (*WebSocketClient, error) {
	schemes := []string{"wss", "ws"}
	var lastErr error

	for _, scheme := range schemes {
		u := url.URL{Scheme: scheme, Host: serverAddr, Path: clientId}
		fmt.Printf("Attempting to connect to %s\n", u.String())

		// Create a dialer with timeout
		dialer := &websocket.Dialer{
			Proxy:            websocket.DefaultDialer.Proxy,
			HandshakeTimeout: 10 * time.Second,
		}

		conn, resp, err := dialer.Dial(u.String(), nil)

		if err == nil {
			fmt.Printf("Client %s Connected using %s\n", clientId, scheme)
			return &WebSocketClient{
				Id:            clientId,
				conn:          conn,
				mu:            &sync.Mutex{},
				serverAddr:    serverAddr,
				isConnected:   true,
				stopReconnect: make(chan struct{}),
			}, nil
		}

		lastErr = err
		var statusCode int
		if resp != nil {
			statusCode = resp.StatusCode
			fmt.Printf("Handshake failed with status: %d for %s\n", statusCode, u.String())
		}
		fmt.Printf("Connection attempt failed for %s: %v\n", u.String(), err)
	}

	return nil, fmt.Errorf("client %s failed to connect: %v", clientId, lastErr)
}

func NewWebsocketClientBatch(serverAddr string, numClients int, messagesChannel chan entities.Message) {
	const batchSize = 100
	var wg sync.WaitGroup
	wg.Add(numClients)

	for batchStart := 0; batchStart < numClients; batchStart += batchSize {
		batchEnd := batchStart + batchSize

		if batchEnd > numClients {
			batchEnd = numClients
		}
		for i := batchStart; i < batchEnd; i++ {
			go func(clientID int) {
				defer wg.Done()

				client, err := NewWebsocketClient(serverAddr, fmt.Sprintf("%d", clientID))

				if err != nil {
					fmt.Printf("Failed to create client %d: %v\n", clientID, err)
					return
				}

				client.Listen(messagesChannel)
			}(i)
		}
	}

	wg.Wait()
}

func (client *WebSocketClient) GetId() string {
	return client.Id
}

func (client *WebSocketClient) GetConn() any {
	return client.conn
}

func (client *WebSocketClient) Listen(messagesChannel chan entities.Message) {
	// The listener binds to the connection it was started with. A disconnect or
	// a manual reconnect retires that pair, so a goroutine left over from an
	// older socket cannot claim the new one.
	client.mu.Lock()
	conn := client.conn
	stop := client.stopReconnect
	client.mu.Unlock()

	defer func() {
		select {
		case <-stop:
			return
		default:
		}

		client.isConnected = false
		client.reconnect(messagesChannel)
	}()

	for {
		select {
		case <-stop:
			return
		default:
			_, rawMessage, err := conn.ReadMessage()

			if err != nil {
				fmt.Printf("Client %s: error reading message: %v\n", client.Id, err)
				return // Trigger reconnect via defer
			}

			message, err := entities.New(rawMessage)

			if err != nil {
				fmt.Printf("Client %s: Failed to parse message: %v\n", client.Id, err)
				continue
			}

			if client.expectedMessage == message.ID {
				client.expectedMessage = ""
			}

			messagesChannel <- message
		}
	}
}

// Reconnect backoff bounds; variables so tests can shrink them.
var (
	reconnectInitialBackoff = 500 * time.Millisecond
	reconnectMaxBackoff     = 30 * time.Second
)

// nextReconnectBackoff grows the wait by 1.5x, capped at maxBackoff.
func nextReconnectBackoff(current time.Duration, maxBackoff time.Duration) time.Duration {
	next := time.Duration(float64(current) * 1.5)
	if next > maxBackoff {
		return maxBackoff
	}
	return next
}

// reconnect retries until the server is back or the client is disconnected.
// It never gives up on its own: a simulator that stops retrying stays offline
// for good after a server redeploy (dev `virtual`, 02/12/2026).
func (client *WebSocketClient) reconnect(messagesChannel chan entities.Message) {
	client.mu.Lock()
	stop := client.stopReconnect
	client.mu.Unlock()

	backoff := reconnectInitialBackoff

	for attempt := 1; ; attempt++ {
		select {
		case <-stop:
			return
		default:
		}

		fmt.Printf("Client %s: Attempting to reconnect (attempt %d)...\n", client.Id, attempt)
		if client.tryReconnect(messagesChannel) {
			return
		}

		select {
		case <-stop:
			return
		case <-time.After(backoff):
		}
		backoff = nextReconnectBackoff(backoff, reconnectMaxBackoff)
	}
}

// tryReconnect dials once per scheme and resumes listening on success.
func (client *WebSocketClient) tryReconnect(messagesChannel chan entities.Message) bool {
	for _, scheme := range []string{"wss", "ws"} {
		u := url.URL{Scheme: scheme, Host: client.serverAddr, Path: client.Id}
		dialer := &websocket.Dialer{HandshakeTimeout: 10 * time.Second}

		conn, _, err := dialer.Dial(u.String(), nil)
		if err != nil {
			fmt.Printf("Client %s: Reconnection attempt failed for %s: %v\n", client.Id, u.String(), err)
			continue
		}

		fmt.Printf("Client %s: Successfully reconnected using %s\n", client.Id, scheme)
		client.mu.Lock()
		client.conn = conn
		client.isConnected = true
		client.mu.Unlock()

		go client.Listen(messagesChannel)
		return true
	}

	return false
}

func (client *WebSocketClient) Send(message entities.Message, expectResult bool) error {
	client.mu.Lock()
	defer client.mu.Unlock()

	if !client.isConnected {
		return fmt.Errorf("client %s is not connected", client.Id)
	}

	timeElapsed := 0 * time.Millisecond

	for client.expectedMessage != "" && timeElapsed < 900*time.Millisecond {
		sleepDuration := 300 * time.Millisecond
		time.Sleep(sleepDuration)
		timeElapsed += sleepDuration
	}

	rawMessage, err := message.ConvertToRawMessage()

	if err != nil {
		return err
	}

	if err := client.conn.WriteMessage(websocket.TextMessage, rawMessage); err != nil {
		client.isConnected = false
		return err
	}

	fmt.Printf("Sent Message: %v\n", message)

	if expectResult {
		client.expectedMessage = message.ID
	}

	return nil
}

func (client *WebSocketClient) SendPeriodically(message entities.Message, expectResult bool, interval time.Duration) error {
	var err error

	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()

		for range ticker.C {
			err := client.Send(message, expectResult)
			if err != nil {
				return
			}
		}
	}()

	return err
}

// Disconnect closes the socket and stops the auto-reconnect loop. It is reached
// from the UI, from the shutdown hook and from a failed send, so closing the
// stop channel twice has to be harmless.
func (client *WebSocketClient) Disconnect() error {
	client.mu.Lock()
	defer client.mu.Unlock()

	client.isConnected = false

	if !client.stopped {
		client.stopped = true
		close(client.stopReconnect)
	}

	if client.conn == nil {
		return nil
	}

	return client.conn.Close()
}

func (client *WebSocketClient) Reconnect() error {
	client.mu.Lock()
	defer client.mu.Unlock()

	// Retire the previous socket and its listener before dialing again.
	if !client.stopped {
		client.stopped = true
		close(client.stopReconnect)
	}

	if client.conn != nil {
		client.conn.Close()
	}

	schemes := []string{"wss", "ws"}
	for _, scheme := range schemes {
		u := url.URL{Scheme: scheme, Host: client.serverAddr, Path: client.Id}
		fmt.Printf("Client %s: Manual reconnect to %s\n", client.Id, u.String())

		dialer := &websocket.Dialer{
			HandshakeTimeout: 10 * time.Second,
		}

		conn, _, err := dialer.Dial(u.String(), nil)
		if err == nil {
			fmt.Printf("Client %s: Successfully reconnected using %s\n", client.Id, scheme)
			client.conn = conn
			client.isConnected = true
			client.stopReconnect = make(chan struct{})
			client.stopped = false
			return nil
		}

		fmt.Printf("Client %s: Reconnection attempt failed for %s: %v\n", client.Id, u.String(), err)
	}

	return fmt.Errorf("failed to reconnect client %s", client.Id)
}
