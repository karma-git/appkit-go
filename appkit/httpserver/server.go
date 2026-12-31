// Package httpserver serves a single explicit HTTP handler per TCP listener.
// Use separate servers and routers for public, internal and admin traffic.
package httpserver

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/karma-git/appkit-go/appkit/internal/background"
)

// ServerConfig configures one listener. Addr and Handler are required.
type ServerConfig struct {
	Name    string // Component name in logs and readiness results. Defaults to "http".
	Addr    string // TCP address, e.g. "127.0.0.1:8080".
	Handler http.Handler

	// Zero selects the default. Negative durations are invalid.
	ReadHeaderTimeout time.Duration // 5s
	ReadTimeout       time.Duration // 30s, including the body
	WriteTimeout      time.Duration // 30s
	IdleTimeout       time.Duration // 1m
}

// Server is a single-use AppKit component. It can also be started and stopped directly.
type Server struct {
	name   string
	server *http.Server
	state  background.State

	mu           sync.Mutex
	cancelListen context.CancelFunc
	listener     net.Listener
	stopped      bool
}

// NewServer constructs a server without binding a socket. Supply a dedicated
// mux or wrap it in middleware before passing it as Handler.
func NewServer(cfg ServerConfig) (*Server, error) {
	if cfg.Addr == "" {
		return nil, errors.New("httpserver: missing address")
	}
	if cfg.Handler == nil {
		return nil, errors.New("httpserver: missing handler")
	}
	if cfg.ReadHeaderTimeout < 0 || cfg.ReadTimeout < 0 || cfg.WriteTimeout < 0 || cfg.IdleTimeout < 0 {
		return nil, errors.New("httpserver: negative timeout")
	}
	return &Server{
		name: cmp.Or(cfg.Name, "http"),
		server: &http.Server{
			Addr:              cfg.Addr,
			Handler:           cfg.Handler,
			ReadHeaderTimeout: cmp.Or(cfg.ReadHeaderTimeout, 5*time.Second),
			ReadTimeout:       cmp.Or(cfg.ReadTimeout, 30*time.Second),
			WriteTimeout:      cmp.Or(cfg.WriteTimeout, 30*time.Second),
			IdleTimeout:       cmp.Or(cfg.IdleTimeout, time.Minute),
		},
	}, nil
}

func (s *Server) Name() string                    { return s.name }
func (s *Server) Ready(ctx context.Context) error { return s.state.Ready(ctx) }

// Done closes when Serve returns. Active requests may still be draining.
func (s *Server) Done() <-chan struct{} { return s.state.Done() }

// Err reports an unexpected Serve error. A planned Stop leaves Err nil.
func (s *Server) Err() error { return s.state.Err() }

// Addr reports the configured address until Start binds the listener.
func (s *Server) Addr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.listener == nil {
		return s.server.Addr
	}
	return s.listener.Addr().String()
}

// Start binds synchronously. After startup, Stop owns the drain so canceling
// the run context does not interrupt in-flight requests during ShutdownDelay.
func (s *Server) Start(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	if s.stopped || s.cancelListen != nil || s.listener != nil {
		s.mu.Unlock()
		return errors.New("httpserver: already started or stopped")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s.cancelListen = cancel
	s.mu.Unlock()

	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", s.server.Addr)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cancelListen = nil
	if err != nil {
		return fmt.Errorf("httpserver: listen %s: %w", s.server.Addr, err)
	}
	if err := ctx.Err(); err != nil {
		_ = ln.Close()
		return err
	}
	s.listener = ln
	s.state.Start()
	s.state.Go(func() error { return s.server.Serve(ln) })
	return nil
}

// Stop marks the listener unready and drains requests within ctx's budget.
// Remaining connections are force-closed on expiry. Stop is safe to repeat.
func (s *Server) Stop(ctx context.Context) error {
	s.mu.Lock()
	s.stopped = true
	if s.cancelListen != nil {
		s.cancelListen()
	}
	s.mu.Unlock()
	return s.state.ShutdownHTTP(ctx, s.server)
}
