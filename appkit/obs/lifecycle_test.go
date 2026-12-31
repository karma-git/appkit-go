package obs

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/karma-git/appkit-go/appkit"
)

func TestListenerFailure(t *testing.T) {
	s := NewAdminServer(AdminConfig{Addr: "127.0.0.1:0"})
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

func TestOptionalAdminLoss(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	a := appkit.New(appkit.Options{})
	s := NewAdminServer(AdminConfig{Addr: "127.0.0.1:0", Readiness: a.CheckReadiness})
	a.RegisterWithPolicy(appkit.Optional, s)
	result := make(chan error, 1)
	go func() { result <- a.Run(ctx) }()
	for s.Ready(ctx) != nil || a.Ready(ctx) != nil {
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(time.Millisecond):
		}
	}
	s.mu.RLock()
	ln := s.listener
	s.mu.RUnlock()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-s.Done():
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	ok, checks := a.CheckReadiness(ctx)
	if !ok || len(checks) != 1 || !checks[0].Optional || checks[0].OK {
		t.Fatal(checks)
	}
	select {
	case err := <-result:
		t.Fatalf("unexpected shutdown: %v", err)
	default:
	}
	cancel()
	if err := <-result; err != nil {
		t.Fatal(err)
	}
}
