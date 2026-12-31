// Package config loads typed environment settings and file-backed secrets.
package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// LookupFunc resolves an environment variable by key.
type LookupFunc func(key string) (string, bool)

// Loader reads typed configuration from environment variables and *_FILE secret paths.
type Loader struct {
	lookup LookupFunc
	errs   []string
}

// NewLoader creates a Loader backed by os.LookupEnv.
func NewLoader() *Loader {
	return &Loader{lookup: os.LookupEnv}
}

// NewLoaderWithLookup creates a Loader backed by a custom lookup function (useful in tests).
func NewLoaderWithLookup(lookup LookupFunc) *Loader {
	return &Loader{lookup: lookup}
}

// String reads a string env var or returns def if unset/empty.
func (l *Loader) String(key, def string) string {
	v, ok := l.lookup(key)
	if !ok || strings.TrimSpace(v) == "" {
		return def
	}
	return strings.TrimSpace(v)
}

// RequiredString reads a non-empty string env var and records an error if missing.
func (l *Loader) RequiredString(key string) string {
	v := l.String(key, "")
	if v == "" {
		l.errs = append(l.errs, fmt.Sprintf("%s is required", key))
	}
	return v
}

// Secret reads a secret value from <key>_FILE first, falling back to <key>, then def.
// Trailing carriage returns and newlines are stripped from file contents.
func (l *Loader) Secret(key, def string) string {
	fileKey := key + "_FILE"
	if path, ok := l.lookup(fileKey); ok && strings.TrimSpace(path) != "" {
		data, err := os.ReadFile(strings.TrimSpace(path))
		if err != nil {
			l.errs = append(l.errs, fileKey+": cannot read secret file")
			return ""
		}
		return strings.TrimRight(string(data), "\r\n")
	}
	return l.String(key, def)
}

// RequiredSecret reads a required secret from <key>_FILE or <key>.
func (l *Loader) RequiredSecret(key string) string {
	v := l.Secret(key, "")
	if v == "" {
		l.errs = append(l.errs, fmt.Sprintf("%s (or %s_FILE) is required", key, key))
	}
	return v
}

// Int reads an integer env var or returns def if unset.
func (l *Loader) Int(key string, def int) int {
	raw := l.String(key, "")
	if raw == "" {
		return def
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		l.errs = append(l.errs, key+": invalid int")
		return def
	}
	return n
}

// Bool reads a boolean env var or returns def if unset.
func (l *Loader) Bool(key string, def bool) bool {
	raw := l.String(key, "")
	if raw == "" {
		return def
	}
	b, err := strconv.ParseBool(raw)
	if err != nil {
		l.errs = append(l.errs, key+": invalid bool")
		return def
	}
	return b
}

// Duration reads a time.Duration env var or returns def if unset.
func (l *Loader) Duration(key string, def time.Duration) time.Duration {
	raw := l.String(key, "")
	if raw == "" {
		return def
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		l.errs = append(l.errs, key+": invalid duration")
		return def
	}
	return d
}

// CSV reads a comma-separated list of trimmed, non-empty strings.
func (l *Loader) CSV(key string, def []string) []string {
	raw := l.String(key, "")
	if raw == "" {
		return def
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// Errorf records a custom configuration validation error.
func (l *Loader) Errorf(format string, args ...any) {
	l.errs = append(l.errs, fmt.Sprintf(format, args...))
}

// Err returns an aggregated error if any configuration parsing or validation failed.
func (l *Loader) Err() error {
	if len(l.errs) == 0 {
		return nil
	}
	return fmt.Errorf("config validation failed: %s", strings.Join(l.errs, "; "))
}

// Base holds standard runtime configuration shared across AppKit Go services
// following the 5-port North-South / East-West service contract.
type Base struct {
	ServiceName      string
	ServiceVersion   string
	HTTPAddr         string // :8080 (HTTP_PORT) — North-South public HTTP/REST
	GRPCAddr         string // :8081 (GRPC_PORT) — East-West internal gRPC (h2c)
	HTTPInternalAddr string // :8082 (HTTP_INTERNAL_PORT) — East-West internal HTTP/REST & webhooks
	MCPAddr          string // :8083 (MCP_PORT) — opt-in Streamable HTTP /mcp
	AdminAddr        string // :9090 (ADMIN_PORT) — /healthz, /readyz, /metrics, pprof
	AppAddr          string // Deprecated alias of HTTPAddr for backwards compatibility
	MCPEnabled       bool
	ShutdownTimeout  time.Duration
	ShutdownDelay    time.Duration
	LogLevel         string
	LogFormat        string
	OTLPEndpoint     string
	PprofEnabled     bool
}

// LoadBase populates Base from environment variables.
func LoadBase(l *Loader, defaultServiceName string) Base {
	httpPort := 8080
	if _, ok := l.lookup("HTTP_PORT"); ok {
		httpPort = l.Int("HTTP_PORT", 8080)
	} else if _, ok := l.lookup("APP_PORT"); ok {
		httpPort = l.Int("APP_PORT", 8080)
	}
	grpcPort := l.Int("GRPC_PORT", 8081)
	httpInternalPort := l.Int("HTTP_INTERNAL_PORT", 8082)
	mcpPort := l.Int("MCP_PORT", 8083)
	adminPort := l.Int("ADMIN_PORT", 9090)

	svcName := l.String("SERVICE_NAME", defaultServiceName)
	if svcName == "" {
		l.errs = append(l.errs, "SERVICE_NAME is required")
	}

	logFormat := strings.ToLower(l.String("LOG_FORMAT", "json"))
	if logFormat != "json" && logFormat != "text" {
		l.errs = append(l.errs, fmt.Sprintf("LOG_FORMAT: must be json or text, got %q", logFormat))
	}

	httpAddr := fmt.Sprintf(":%d", httpPort)
	return Base{
		ServiceName:      svcName,
		ServiceVersion:   l.String("SERVICE_VERSION", "dev"),
		HTTPAddr:         httpAddr,
		GRPCAddr:         fmt.Sprintf(":%d", grpcPort),
		HTTPInternalAddr: fmt.Sprintf(":%d", httpInternalPort),
		MCPAddr:          fmt.Sprintf(":%d", mcpPort),
		AdminAddr:        fmt.Sprintf(":%d", adminPort),
		AppAddr:          httpAddr,
		MCPEnabled:       l.Bool("MCP_ENABLED", false),
		ShutdownTimeout:  l.Duration("SHUTDOWN_TIMEOUT", 25*time.Second),
		ShutdownDelay:    l.Duration("SHUTDOWN_DELAY", 0),
		LogLevel:         strings.ToLower(l.String("LOG_LEVEL", "info")),
		LogFormat:        logFormat,
		OTLPEndpoint:     l.String("OTEL_EXPORTER_OTLP_ENDPOINT", ""),
		PprofEnabled:     l.Bool("PPROF_ENABLED", false),
	}
}
