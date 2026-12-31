package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLoaderSecretFilePrecedence(t *testing.T) {
	dir := t.TempDir()
	secretPath := filepath.Join(dir, "dsn")
	if err := os.WriteFile(secretPath, []byte("postgres://user:pass@db:5432/orders\n"), 0o600); err != nil {
		t.Fatalf("write secret file: %v", err)
	}

	env := map[string]string{
		"POSTGRES_DSN":      "postgres://fallback",
		"POSTGRES_DSN_FILE": secretPath,
	}
	l := NewLoaderWithLookup(func(k string) (string, bool) {
		v, ok := env[k]
		return v, ok
	})

	got := l.RequiredSecret("POSTGRES_DSN")
	if err := l.Err(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != "postgres://user:pass@db:5432/orders" {
		t.Fatalf("got %q, want secret file content without trailing newline", got)
	}
}

func TestLoadBaseDefaultsAndValidation(t *testing.T) {
	l := NewLoaderWithLookup(func(string) (string, bool) { return "", false })
	base := LoadBase(l, "orders")
	if err := l.Err(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if base.ServiceName != "orders" ||
		base.HTTPAddr != ":8080" ||
		base.GRPCAddr != ":8081" ||
		base.HTTPInternalAddr != ":8082" ||
		base.MCPAddr != ":8083" ||
		base.AdminAddr != ":9090" ||
		base.MCPEnabled {
		t.Fatalf("unexpected 5-port defaults: %+v", base)
	}
	if base.ShutdownTimeout != 25*time.Second || base.LogFormat != "json" {
		t.Fatalf("unexpected timeout/format: %+v", base)
	}

	customEnv := map[string]string{
		"HTTP_PORT":          "18080",
		"GRPC_PORT":          "18081",
		"HTTP_INTERNAL_PORT": "18082",
		"MCP_PORT":           "18083",
		"ADMIN_PORT":         "19090",
		"MCP_ENABLED":        "true",
	}
	lc := NewLoaderWithLookup(func(k string) (string, bool) {
		v, ok := customEnv[k]
		return v, ok
	})
	custom := LoadBase(lc, "orders")
	if err := lc.Err(); err != nil {
		t.Fatalf("unexpected custom error: %v", err)
	}
	if custom.HTTPAddr != ":18080" ||
		custom.GRPCAddr != ":18081" ||
		custom.HTTPInternalAddr != ":18082" ||
		custom.MCPAddr != ":18083" ||
		custom.AdminAddr != ":19090" ||
		!custom.MCPEnabled {
		t.Fatalf("unexpected custom ports: %+v", custom)
	}

	badEnv := map[string]string{
		"HTTP_PORT":  "not-a-port",
		"GRPC_PORT":  "bad",
		"LOG_FORMAT": "xml",
	}
	l2 := NewLoaderWithLookup(func(k string) (string, bool) {
		v, ok := badEnv[k]
		return v, ok
	})
	_ = LoadBase(l2, "")
	if l2.Err() == nil {
		t.Fatal("expected validation error for invalid ports, format, and empty service name")
	}
}

func TestLoaderErrorf(t *testing.T) {
	l := NewLoaderWithLookup(func(string) (string, bool) { return "", false })
	l.Errorf("field %s must be %q", "AUTH_MODE", "iam")
	err := l.Err()
	if err == nil || err.Error() != "config validation failed: field AUTH_MODE must be \"iam\"" {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestSafeValidation(t *testing.T) {
	const private = "private-input"
	env := map[string]string{
		"APP_PORT": "9000", "HTTP_PORT": "9001", "ADMIN_PORT": private,
		"MCP_ENABLED": private, "SHUTDOWN_DELAY": private,
		"PASSWORD_FILE": filepath.Join(t.TempDir(), private), "PASSWORD": private,
	}
	l := NewLoaderWithLookup(func(k string) (string, bool) { v, ok := env[k]; return v, ok })
	base := LoadBase(l, "orders")
	if base.HTTPAddr != ":9001" || base.AdminAddr != ":9090" || base.MCPEnabled || base.ShutdownDelay != 0 {
		t.Fatal("wrong precedence or fallback after invalid input")
	}
	if l.RequiredSecret("PASSWORD") != "" {
		t.Fatal("unreadable file fell back to inline password")
	}
	err := l.Err()
	if err == nil || strings.Contains(err.Error(), private) {
		t.Fatal("missing or unsafe diagnostics")
	}
	for _, key := range []string{"ADMIN_PORT", "MCP_ENABLED", "SHUTDOWN_DELAY", "PASSWORD_FILE"} {
		if !strings.Contains(err.Error(), key) {
			t.Errorf("missing diagnostic for %s", key)
		}
	}
}
