package mcp

import (
	"errors"
	"net"
	"testing"
	"time"
)

func TestListenerFailure(t *testing.T) {
	s, err := NewServer(ServerConfig{Addr: "127.0.0.1:0"})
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
	if err := s.listener.Close(); err != nil {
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
