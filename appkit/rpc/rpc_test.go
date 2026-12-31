package rpc

import (
	"context"
	"errors"
	"io"
	"net/http"
	"testing"

	"connectrpc.com/connect/v2"
)

func TestAIP193ErrorRoundTrip(t *testing.T) {
	err := NewError(
		connect.CodeNotFound,
		"orders.v1",
		"ORDER_ERROR_REASON_NOT_FOUND",
		"order not found",
		Meta("order_id", "ord-42"),
	)

	if connect.CodeOf(err) != connect.CodeNotFound {
		t.Fatalf("code = %v, want NotFound", connect.CodeOf(err))
	}
	if !HasReason(err, "orders.v1", "ORDER_ERROR_REASON_NOT_FOUND") {
		t.Fatal("expected HasReason to match")
	}
	if HasReason(err, "orders.v1", "OTHER") {
		t.Fatal("expected HasReason mismatch")
	}
	info, ok := ErrorInfoOf(err)
	if !ok {
		t.Fatal("expected ErrorInfo detail")
	}
	if info.GetMetadata()["order_id"] != "ord-42" {
		t.Fatalf("metadata = %v, want order_id=ord-42", info.GetMetadata())
	}
}

func TestServerRawHTTPEscapeHatch(t *testing.T) {
	srv, err := NewServer(ServerConfig{HTTPInternalAddr: "127.0.0.1:0"})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	srv.MountHTTP("GET /webhooks/ping", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("pong"))
	}))

	if err := srv.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = srv.Stop(context.Background()) }()

	resp, err := http.Get("http://" + srv.HTTPInternalAddr() + "/webhooks/ping")
	if err != nil {
		t.Fatalf("GET escape hatch: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || string(body) != "pong" {
		t.Fatalf("got status=%d body=%q, want 200 pong", resp.StatusCode, string(body))
	}
}

func TestRecoveryAndAuthInterceptors(t *testing.T) {
	recInt := RecoveryInterceptor(nil)
	panicking := recInt(func(context.Context, connect.Spec, connect.ServerStream) error {
		panic("kaboom")
	})
	err := panicking(context.Background(), connect.Spec{Procedure: "/test.S/M"}, nil)
	if connect.CodeOf(err) != connect.CodeInternal {
		t.Fatalf("expected CodeInternal on panic, got %v", connect.CodeOf(err))
	}

	authInt := AuthInterceptor(func(context.Context, connect.Spec) (context.Context, error) {
		return nil, errors.New("missing token")
	})
	guarded := authInt(func(context.Context, connect.Spec, connect.ServerStream) error {
		return nil
	})
	err = guarded(context.Background(), connect.Spec{Procedure: "/test.S/M"}, nil)
	if connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Fatalf("expected CodeUnauthenticated, got %v", connect.CodeOf(err))
	}
}
