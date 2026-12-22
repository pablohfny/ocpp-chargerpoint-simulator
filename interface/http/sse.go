package http

import (
	"fmt"
	"net/http"
	"strconv"
	"time"

	"EV-Client-Simulator/app/fleet"
	"EV-Client-Simulator/interface/http/middleware"
)

var sseHeartbeat = 15 * time.Second

const sseWriteTimeout = 10 * time.Second

// streamEvents serves the fleet events as Server-Sent Events.
func streamEvents(w http.ResponseWriter, r *http.Request, hub *fleet.Hub, chargerID string) {
	controller := http.NewResponseController(w)
	// Replaces the server's WriteTimeout with a deadline per write.
	extend := func() error { return controller.SetWriteDeadline(time.Now().Add(sseWriteTimeout)) }
	if err := extend(); err != nil {
		middleware.WriteError(w, http.StatusInternalServerError, "STREAMING_UNSUPPORTED", "streaming is not supported")
		return
	}

	var lastEventID int64
	resume := false
	if raw := r.Header.Get("Last-Event-ID"); raw != "" {
		if parsed, err := strconv.ParseInt(raw, 10, 64); err == nil && parsed >= 0 {
			lastEventID, resume = parsed, true
		}
	}
	replay, events, cancel, err := hub.Subscribe(chargerID, lastEventID, resume)
	if err != nil {
		w.Header().Set("Retry-After", "5")
		middleware.WriteError(w, http.StatusTooManyRequests, "TOO_MANY_SUBSCRIBERS", err.Error())
		return
	}
	defer cancel()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	write := func(format string, args ...any) bool {
		if extend() != nil {
			return false
		}
		if _, err := fmt.Fprintf(w, format, args...); err != nil {
			return false
		}
		return controller.Flush() == nil
	}
	send := func(event fleet.Event) bool {
		return write("id: %d\nevent: %s\ndata: %s\n\n", event.ID, event.Type, event.Data)
	}

	if !write(": connected\n\n") {
		return
	}
	for _, event := range replay {
		if !send(event) {
			return
		}
	}

	heartbeat := time.NewTicker(sseHeartbeat)
	defer heartbeat.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case event, open := <-events:
			// A closed channel means this client fell behind; it can resume.
			if !open || !send(event) {
				return
			}
		case <-heartbeat.C:
			if !write(": heartbeat\n\n") {
				return
			}
		}
	}
}
