// Package rpc serves Connect, gRPC, gRPC-Web and REST on dedicated listeners.
package rpc

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"sync"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/otelconnect"
	"github.com/karma-git/appkit-go/appkit/internal/background"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

// ServerConfig configures independent listeners. Set at least one address.
// Use a separate admin server for diagnostics and API descriptions.
type ServerConfig struct {
	HTTPAddr         string // Public REST and public HTTP handlers.
	GRPCAddr         string // Internal Connect, gRPC and gRPC-Web.
	HTTPInternalAddr string // Internal REST and internal HTTP handlers.

	// Deprecated: unified listeners are rejected. Set the dedicated addresses.
	Addr string

	// REST classifies each procedure with a google.api.http binding once,
	// including all of its additional bindings.
	REST []RESTMethod

	Logger            *slog.Logger
	TracerProvider    trace.TracerProvider
	MeterProvider     metric.MeterProvider
	Propagator        propagation.TextMapPropagator
	AuthFunc          AuthFunc
	ExtraInterceptors []connect.ServerInterceptor
	DisableValidation bool
	DisableREST       bool
	ReadHeaderTimeout time.Duration
}

type boundListener struct {
	name string
	addr string
	srv  *http.Server
	ln   net.Listener
}

// Server serves isolated HTTP and RPC listeners as one lifecycle component.
// Finish all registration before calling Handler, OpenAPI or Start.
type Server struct {
	state                 background.State
	cfg                   ServerConfig
	connectServer         *connect.Server
	internalConnectServer *connect.Server

	publicSrv, grpcSrv, internalSrv *http.Server

	mu                           sync.RWMutex
	mounted                      bool
	raw                          []rawRoute
	openAPI                      http.Handler
	publicLn, grpcLn, internalLn net.Listener
}

// NewServer constructs an RPC Server implementing appkit.Component.
func NewServer(cfg ServerConfig) (*Server, error) {
	if cfg.Addr != "" || (cfg.HTTPAddr == "" && cfg.GRPCAddr == "" && cfg.HTTPInternalAddr == "") {
		return nil, fmt.Errorf("rpc: unified Addr is unsupported, set HTTPAddr, GRPCAddr or HTTPInternalAddr")
	}
	cfg.REST = slices.Clone(cfg.REST)
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.ReadHeaderTimeout <= 0 {
		cfg.ReadHeaderTimeout = 10 * time.Second
	}

	interceptors := make([]connect.ServerInterceptor, 0, 6+len(cfg.ExtraInterceptors))
	interceptors = append(interceptors, RecoveryInterceptor(cfg.Logger))

	otelOpts := []otelconnect.Option{}
	if cfg.TracerProvider != nil {
		otelOpts = append(otelOpts, otelconnect.WithTracerProvider(cfg.TracerProvider))
	}
	if cfg.MeterProvider != nil {
		otelOpts = append(otelOpts, otelconnect.WithMeterProvider(cfg.MeterProvider))
	}
	if cfg.Propagator != nil {
		otelOpts = append(otelOpts, otelconnect.WithPropagator(cfg.Propagator))
	}
	otelInt, err := otelconnect.NewServerInterceptor(otelOpts...)
	if err != nil {
		return nil, fmt.Errorf("create otelconnect interceptor: %w", err)
	}
	interceptors = append(interceptors, otelInt)
	interceptors = append(interceptors, LoggingInterceptor(cfg.Logger))

	if cfg.AuthFunc != nil {
		interceptors = append(interceptors, AuthInterceptor(cfg.AuthFunc))
	}
	if !cfg.DisableValidation {
		valInt, err := ValidateInterceptor()
		if err != nil {
			return nil, err
		}
		interceptors = append(interceptors, valInt)
	}
	interceptors = append(interceptors, cfg.ExtraInterceptors...)

	listener := func(addr string) *http.Server {
		if addr == "" {
			return nil
		}
		// Keep cleartext HTTP/2 connections under net/http shutdown management.
		protocols := new(http.Protocols)
		protocols.SetHTTP1(true)
		protocols.SetUnencryptedHTTP2(true)
		return &http.Server{Addr: addr, Protocols: protocols, ReadHeaderTimeout: cfg.ReadHeaderTimeout}
	}
	return &Server{
		cfg:                   cfg,
		connectServer:         connect.NewServer(interceptors...),
		internalConnectServer: connect.NewServer(interceptors...),
		publicSrv:             listener(cfg.HTTPAddr),
		grpcSrv:               listener(cfg.GRPCAddr),
		internalSrv:           listener(cfg.HTTPInternalAddr),
	}, nil
}

func (s *Server) Name() string                    { return "rpc" }
func (s *Server) Done() <-chan struct{}           { return s.state.Done() }
func (s *Server) Err() error                      { return s.state.Err() }
func (s *Server) Ready(ctx context.Context) error { return s.state.Ready(ctx) }

// ConnectServer accepts generated services with any mix of REST visibilities.
// Direct calls are available exclusively on GRPCAddr.
func (s *Server) ConnectServer() *connect.Server { return s.connectServer }

// InternalConnectServer accepts services whose REST methods must all be internal.
// They still require explicit classification.
func (s *Server) InternalConnectServer() *connect.Server { return s.internalConnectServer }

// MountPublicHTTP registers a raw handler exclusively on HTTPAddr.
func (s *Server) MountPublicHTTP(pattern string, handler http.Handler) {
	s.mountHTTP(Public, pattern, handler)
}

// MountInternalHTTP registers a raw handler exclusively on HTTPInternalAddr.
func (s *Server) MountInternalHTTP(pattern string, handler http.Handler) {
	s.mountHTTP(Internal, pattern, handler)
}

// MountHTTP is an alias for MountInternalHTTP.
func (s *Server) MountHTTP(pattern string, handler http.Handler) {
	s.MountInternalHTTP(pattern, handler)
}

func (s *Server) mountHTTP(visibility Visibility, pattern string, handler http.Handler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.mounted {
		panic("rpc: HTTP registration after mounting")
	}
	s.raw = append(s.raw, rawRoute{visibility, pattern, handler})
}

// Handler validates registrations and returns only the public HTTP handler.
func (s *Server) Handler() (http.Handler, error) {
	if err := s.ensureMounted(); err != nil {
		return nil, err
	}
	if s.publicSrv == nil {
		return nil, fmt.Errorf("rpc: public HTTP listener is disabled")
	}
	return s.publicSrv.Handler, nil
}

// Addr is an alias for HTTPAddr.
func (s *Server) Addr() string { return s.HTTPAddr() }

// HTTPAddr returns the bound North-South public HTTP address (:8080), or "" if disabled.
func (s *Server) HTTPAddr() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.publicLn != nil {
		return s.publicLn.Addr().String()
	}
	return s.cfg.HTTPAddr
}

// GRPCAddr returns the bound internal direct RPC address (:8081), or "" if disabled.
func (s *Server) GRPCAddr() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.grpcLn != nil {
		return s.grpcLn.Addr().String()
	}
	return s.cfg.GRPCAddr
}

// HTTPInternalAddr returns the bound East-West internal HTTP address (:8082), or "" if disabled.
func (s *Server) HTTPInternalAddr() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.internalLn != nil {
		return s.internalLn.Addr().String()
	}
	return s.cfg.HTTPInternalAddr
}

func (s *Server) Start(_ context.Context) error {
	if err := s.ensureMounted(); err != nil {
		return err
	}

	targets := make([]*boundListener, 0, 3)
	if s.publicSrv != nil {
		targets = append(targets, &boundListener{name: "http-public", addr: s.cfg.HTTPAddr, srv: s.publicSrv})
	}
	if s.grpcSrv != nil {
		targets = append(targets, &boundListener{name: "grpc-internal", addr: s.cfg.GRPCAddr, srv: s.grpcSrv})
	}
	if s.internalSrv != nil {
		targets = append(targets, &boundListener{name: "http-internal", addr: s.cfg.HTTPInternalAddr, srv: s.internalSrv})
	}

	for i, t := range targets {
		ln, err := net.Listen("tcp", t.addr)
		if err != nil {
			for j := 0; j < i; j++ {
				_ = targets[j].ln.Close()
			}
			return fmt.Errorf("listen %s (%s): %w", t.name, t.addr, err)
		}
		t.ln = ln
	}

	s.mu.Lock()
	for _, t := range targets {
		switch t.srv {
		case s.publicSrv:
			s.publicLn = t.ln
		case s.grpcSrv:
			s.grpcLn = t.ln
		case s.internalSrv:
			s.internalLn = t.ln
		}
	}
	s.mu.Unlock()

	s.state.Start()
	for _, t := range targets {
		target := t
		s.state.Go(func() error {
			err := target.srv.Serve(target.ln)
			if err != nil {
				err = fmt.Errorf("%s: %w", target.name, err)
			}
			return err
		})
	}

	return nil
}

func (s *Server) Stop(ctx context.Context) error {
	return s.state.ShutdownHTTP(ctx, s.publicSrv, s.grpcSrv, s.internalSrv)
}
