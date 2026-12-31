package obs

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/karma-git/appkit-go/appkit"
)

func TestLoggerTraceCorrelation(t *testing.T) {
	tel, err := InitTelemetry(context.Background(), TelemetryConfig{
		ServiceName:    "obs-test",
		ServiceVersion: "0.0.1",
		SkipGlobals:    true,
	})
	if err != nil {
		t.Fatalf("InitTelemetry: %v", err)
	}
	defer func() { _ = tel.Shutdown(context.Background()) }()

	var buf bytes.Buffer
	logger := NewLogger("info", "json", &buf)

	ctx, span := tel.TracerProvider.Tracer("test").Start(context.Background(), "op")
	logger.InfoContext(ctx, "hello")
	span.End()

	var entry map[string]any
	if err := json.Unmarshal(buf.Bytes(), &entry); err != nil {
		t.Fatalf("decode json log: %v (raw=%q)", err, buf.String())
	}
	if entry["trace_id"] == "" || entry["span_id"] == "" {
		t.Fatalf("expected trace_id and span_id in log entry: %+v", entry)
	}
}

func TestAdminServerEndpoints(t *testing.T) {
	tel, err := InitTelemetry(context.Background(), TelemetryConfig{
		ServiceName:    "obs-test",
		ServiceVersion: "0.0.1",
		SkipGlobals:    true,
	})
	if err != nil {
		t.Fatalf("InitTelemetry: %v", err)
	}
	defer func() { _ = tel.Shutdown(context.Background()) }()

	ready := true
	admin := NewAdminServer(AdminConfig{
		Addr:     "127.0.0.1:0",
		Gatherer: tel.Registry,
		Readiness: func(context.Context) (bool, []appkit.ReadinessResult) {
			if !ready {
				return false, []appkit.ReadinessResult{{Name: "db", OK: false, Error: "down"}}
			}
			return true, []appkit.ReadinessResult{{Name: "db", OK: true}}
		},
	})
	if err := admin.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = admin.Stop(context.Background()) }()

	base := "http://" + admin.Addr()

	resp, err := http.Get(base + "/healthz")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /healthz: status=%v err=%v", resp.StatusCode, err)
	}
	_ = resp.Body.Close()

	resp, err = http.Get(base + "/readyz")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /readyz (ready): status=%v err=%v", resp.StatusCode, err)
	}
	_ = resp.Body.Close()

	ready = false
	resp, err = http.Get(base + "/readyz")
	if err != nil || resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("GET /readyz (not ready): status=%v err=%v", resp.StatusCode, err)
	}
	_ = resp.Body.Close()

	resp, err = http.Get(base + "/metrics")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /metrics: status=%v err=%v", resp.StatusCode, err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if !strings.Contains(string(body), "go_goroutines") {
		t.Fatalf("expected prometheus metrics in /metrics response")
	}
}
