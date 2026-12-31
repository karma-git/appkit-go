package rpc

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"testing"
)

func TestMultiPortIsolation(t *testing.T) {
	ctx := context.Background()
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))

	srv, err := NewServer(ServerConfig{
		HTTPAddr:         "127.0.0.1:0",
		GRPCAddr:         "127.0.0.1:0",
		HTTPInternalAddr: "127.0.0.1:0",
		Logger:           logger,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	srv.MountPublicHTTP("/public/ping", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("public-ok"))
	}))
	srv.MountInternalHTTP("/internal/centrifugo/subscribe", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("internal-ok"))
	}))

	if err := srv.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = srv.Stop(ctx) }()

	// Public route reachable on :8080 (HTTPAddr)
	resp, err := http.Get("http://" + srv.HTTPAddr() + "/public/ping")
	if err != nil {
		t.Fatalf("GET public: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != "public-ok" {
		t.Fatalf("public route got %d %q", resp.StatusCode, string(body))
	}

	// Internal Centrifugo webhook must NOT be reachable on public port (:8080)
	leakResp, err := http.Get("http://" + srv.HTTPAddr() + "/internal/centrifugo/subscribe")
	if err != nil {
		t.Fatalf("GET leaked internal on public: %v", err)
	}
	_ = leakResp.Body.Close()
	if leakResp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for internal webhook on public port, got %d", leakResp.StatusCode)
	}

	// Internal Centrifugo webhook IS reachable on :8082 (HTTPInternalAddr)
	intResp, err := http.Get("http://" + srv.HTTPInternalAddr() + "/internal/centrifugo/subscribe")
	if err != nil {
		t.Fatalf("GET internal: %v", err)
	}
	intBody, _ := io.ReadAll(intResp.Body)
	_ = intResp.Body.Close()
	if intResp.StatusCode != http.StatusOK || string(intBody) != "internal-ok" {
		t.Fatalf("internal route got %d %q", intResp.StatusCode, string(intBody))
	}

	// Public route is NOT served on gRPC port (:8081)
	grpcResp, err := http.Get("http://" + srv.GRPCAddr() + "/public/ping")
	if err != nil {
		t.Fatalf("GET public on grpc port: %v", err)
	}
	_ = grpcResp.Body.Close()
	if grpcResp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for public HTTP on gRPC port, got %d", grpcResp.StatusCode)
	}
}

func TestInternalOnlyServiceDoesNotBindPublicPort(t *testing.T) {
	ctx := context.Background()
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))

	srv, err := NewServer(ServerConfig{
		GRPCAddr:         "127.0.0.1:0",
		HTTPInternalAddr: "127.0.0.1:0",
		Logger:           logger,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	if err := srv.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = srv.Stop(ctx) }()

	if srv.HTTPAddr() != "" {
		t.Fatalf("expected empty HTTPAddr for internal-only service, got %q", srv.HTTPAddr())
	}
	if srv.GRPCAddr() == "" || srv.HTTPInternalAddr() == "" {
		t.Fatalf("expected gRPC and internal HTTP listeners bound, got grpc=%q internal=%q", srv.GRPCAddr(), srv.HTTPInternalAddr())
	}
}
