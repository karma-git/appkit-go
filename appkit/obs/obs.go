// Package obs provides structured logging, OpenTelemetry providers and an admin HTTP server.
package obs

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/pprof"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/karma-git/appkit-go/appkit"
	"github.com/karma-git/appkit-go/appkit/internal/background"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.opentelemetry.io/otel/trace"
)

// traceLogHandler wraps a slog.Handler and injects trace_id / span_id from OTel context.
type traceLogHandler struct {
	next slog.Handler
}

func (h traceLogHandler) Enabled(ctx context.Context, lvl slog.Level) bool {
	return h.next.Enabled(ctx, lvl)
}

func (h traceLogHandler) Handle(ctx context.Context, rec slog.Record) error {
	if sc := trace.SpanContextFromContext(ctx); sc.IsValid() {
		rec.AddAttrs(
			slog.String("trace_id", sc.TraceID().String()),
			slog.String("span_id", sc.SpanID().String()),
		)
	}
	return h.next.Handle(ctx, rec)
}

func (h traceLogHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return traceLogHandler{next: h.next.WithAttrs(attrs)}
}

func (h traceLogHandler) WithGroup(name string) slog.Handler {
	return traceLogHandler{next: h.next.WithGroup(name)}
}

// NewLogger constructs a trace-correlated slog.Logger in json or text format.
func NewLogger(level, format string, out io.Writer) *slog.Logger {
	if out == nil {
		out = os.Stdout
	}
	var lvl slog.Level
	switch strings.ToLower(level) {
	case "debug":
		lvl = slog.LevelDebug
	case "warn", "warning":
		lvl = slog.LevelWarn
	case "error":
		lvl = slog.LevelError
	default:
		lvl = slog.LevelInfo
	}
	opts := &slog.HandlerOptions{Level: lvl}
	var base slog.Handler
	if strings.ToLower(format) == "text" {
		base = slog.NewTextHandler(out, opts)
	} else {
		base = slog.NewJSONHandler(out, opts)
	}
	return slog.New(traceLogHandler{next: base})
}

// ReadinessFunc returns overall readiness and per-dependency status.
type ReadinessFunc func(ctx context.Context) (bool, []appkit.ReadinessResult)

// AdminConfig configures the internal health, readiness, and metrics HTTP server.
type AdminConfig struct {
	Addr        string
	Gatherer    prometheus.Gatherer
	Readiness   ReadinessFunc
	EnablePprof bool
	OpenAPI     http.Handler // Optional GET /openapi/ descriptions.
	Swagger     http.Handler // Optional GET /swagger/ UI and assets.
	Logger      *slog.Logger
}

// AdminServer serves /healthz, /readyz, /metrics, and optional diagnostics and API documentation.
type AdminServer struct {
	state    background.State
	cfg      AdminConfig
	server   *http.Server
	mu       sync.RWMutex
	listener net.Listener
}

// NewAdminServer builds an AdminServer implementing appkit.Component.
func NewAdminServer(cfg AdminConfig) *AdminServer {
	if cfg.Addr == "" {
		cfg.Addr = ":9090"
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		ok := true
		var checks []appkit.ReadinessResult
		if cfg.Readiness != nil {
			ok, checks = cfg.Readiness(r.Context())
		}
		status := http.StatusOK
		label := "ready"
		if !ok {
			status = http.StatusServiceUnavailable
			label = "not_ready"
		}
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": label,
			"checks": checks,
		})
	})
	if cfg.Gatherer != nil {
		mux.Handle("GET /metrics", promhttp.HandlerFor(cfg.Gatherer, promhttp.HandlerOpts{}))
	}
	if cfg.OpenAPI != nil {
		mux.Handle("GET /openapi/", cfg.OpenAPI)
	}
	if cfg.Swagger != nil {
		mux.Handle("GET /swagger/", cfg.Swagger)
	}
	if cfg.EnablePprof {
		mux.HandleFunc("GET /debug/pprof/", pprof.Index)
		mux.HandleFunc("GET /debug/pprof/cmdline", pprof.Cmdline)
		mux.HandleFunc("GET /debug/pprof/profile", pprof.Profile)
		mux.HandleFunc("GET /debug/pprof/symbol", pprof.Symbol)
		mux.HandleFunc("GET /debug/pprof/trace", pprof.Trace)
	}

	return &AdminServer{
		cfg: cfg,
		server: &http.Server{
			Addr:              cfg.Addr,
			Handler:           mux,
			ReadHeaderTimeout: 5 * time.Second,
		},
	}
}

func (s *AdminServer) Name() string                    { return "admin-http" }
func (s *AdminServer) Done() <-chan struct{}           { return s.state.Done() }
func (s *AdminServer) Err() error                      { return s.state.Err() }
func (s *AdminServer) Ready(ctx context.Context) error { return s.state.Ready(ctx) }

// Addr returns the bound listener address after Start.
func (s *AdminServer) Addr() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.listener == nil {
		return s.cfg.Addr
	}
	return s.listener.Addr().String()
}

func (s *AdminServer) Start(_ context.Context) error {
	ln, err := net.Listen("tcp", s.cfg.Addr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", s.cfg.Addr, err)
	}
	s.mu.Lock()
	s.listener = ln
	s.mu.Unlock()

	s.state.Start()
	s.state.Go(func() error { return s.server.Serve(ln) })
	return nil
}

func (s *AdminServer) Stop(ctx context.Context) error {
	return s.state.ShutdownHTTP(ctx, s.server)
}
