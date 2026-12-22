package http

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"time"
)

// Server represents the HTTP server
type Server struct {
	server *http.Server
}

// NewServer creates a server listening on bindAddr:port.
func NewServer(bindAddr, port string, handler http.Handler) *Server {
	return &Server{server: &http.Server{
		Addr:              net.JoinHostPort(bindAddr, port),
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       15 * time.Second,
		// The event stream lifts this deadline for itself.
		WriteTimeout: 15 * time.Second,
		IdleTimeout:  60 * time.Second,
	}}
}

// Start starts the HTTP server
func (s *Server) Start() error {
	fmt.Printf("HTTP API server listening on %s\n", s.server.Addr)
	return s.server.ListenAndServe()
}

// Shutdown gracefully shuts down the server
func (s *Server) Shutdown(ctx context.Context) error {
	return s.server.Shutdown(ctx)
}
