package rpc

import (
	"context"
	"errors"
	"net"
	"net/http"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"google.golang.org/protobuf/types/known/emptypb"
)

func TestListenerFailure(t *testing.T) {
	s, err := NewServer(ServerConfig{GRPCAddr: "127.0.0.1:0", HTTPAddr: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if err := s.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Stop(ctx) }()
	if err := s.Ready(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.grpcLn.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-s.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("listener did not exit")
	}
	if !errors.Is(s.Err(), net.ErrClosed) || s.Ready(ctx) == nil {
		t.Fatalf("listener exit = %v, ready = %v", s.Err(), s.Ready(ctx))
	}
}

func TestGRPCDrainDeadline(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	s, err := NewServer(ServerConfig{GRPCAddr: loopback})
	if err != nil {
		t.Fatal(err)
	}
	entered, exited := make(chan struct{}), make(chan struct{})
	registerService(t, s.ConnectServer(), "Orders", testMethod{"Hold", nil, func(request context.Context, _ connect.Spec, _ connect.ServerStream) error {
		close(entered)
		select {
		case <-request.Done():
			close(exited)
		case <-ctx.Done():
		}
		return request.Err()
	}})
	if err := s.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Stop(ctx) }()
	protocols := new(http.Protocols)
	protocols.SetUnencryptedHTTP2(true)
	client := &http.Client{Transport: &http.Transport{Protocols: protocols}}
	defer client.CloseIdleConnections()
	rpc := connect.NewClient(connecthttp.NewTransport(client, "http://"+s.GRPCAddr(), connecthttp.WithGRPC()))
	result := make(chan error, 1)
	go func() {
		result <- rpc.CallUnary(ctx, connect.Spec{Procedure: "/test.Orders/Hold"}, &emptypb.Empty{}, &emptypb.Empty{})
	}()
	select {
	case <-entered:
	case err := <-result:
		t.Fatalf("gRPC request failed before dispatch: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	expired, stop := context.WithTimeout(ctx, 0)
	defer stop()
	if err := s.Stop(expired); !errors.Is(err, context.DeadlineExceeded) || s.Ready(ctx) == nil {
		t.Fatalf("stop = %v, ready = %v", err, s.Ready(ctx))
	}
	select {
	case <-exited:
	case <-ctx.Done():
		t.Fatal("gRPC stream outlived forced shutdown")
	}
	if err := <-result; err == nil || s.Err() != nil {
		t.Fatalf("gRPC error = %v, terminal result = %v", err, s.Err())
	}
}
