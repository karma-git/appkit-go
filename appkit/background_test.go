package appkit

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"testing/synctest"
	"time"
)

type testService struct {
	fakeComponent
	done           chan struct{}
	cause, stopErr error
	start          func(context.Context) error
}

func (s *testService) Done() <-chan struct{} { return s.done }
func (s *testService) Err() error            { return s.cause }
func (s *testService) Start(ctx context.Context) error {
	if err := s.fakeComponent.Start(ctx); err != nil {
		return err
	}
	if s.start != nil {
		return s.start(ctx)
	}
	return nil
}
func (s *testService) Stop(ctx context.Context) error {
	_ = s.fakeComponent.Stop(ctx)
	return s.stopErr
}

func TestFatalExitDuringStart(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	var calls []string
	a := New(Options{})
	fatal, cleanup := errors.New("lost listener"), errors.New("cleanup")
	first := &testService{fakeComponent: fakeComponent{name: "first", log: &calls}, done: make(chan struct{}), cause: fatal}
	second := &testService{fakeComponent: fakeComponent{name: "second", log: &calls}, stopErr: cleanup}
	pending := &testService{fakeComponent: fakeComponent{name: "pending", log: &calls}, start: func(run context.Context) error {
		close(first.done)
		if a.Ready(ctx) == nil {
			t.Error("ready after exit")
		}
		<-run.Done()
		if !errors.Is(context.Cause(run), fatal) {
			t.Error("missing cancellation cause")
		}
		return run.Err()
	}}
	a.Register(first, second, pending)
	err := a.Run(ctx)
	if !errors.Is(err, fatal) || !errors.Is(err, cleanup) {
		t.Fatalf("Run = %v", err)
	}
	if !reflect.DeepEqual(calls, []string{"start:first", "start:second", "start:pending", "stop:second", "stop:first"}) {
		t.Fatal(calls)
	}
}

func TestOptionalFailures(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := New(Options{ReadinessCacheTTL: time.Minute})
		ctx := t.Context()
		var calls []string
		failed := &fakeComponent{name: "failed", log: &calls, startErr: errors.New("bind")}
		lost := &testService{fakeComponent: fakeComponent{name: "lost", log: &calls}, done: make(chan struct{})}
		a.RegisterWithPolicy(Optional, failed, lost)
		a.RegisterReadinessWithPolicy(Optional, "probe", func(context.Context) error { return errors.New("unavailable") })
		live := make(chan context.Context, 1)
		a.Register(&testService{fakeComponent: fakeComponent{name: "business", log: &calls}, start: func(run context.Context) error { live <- run; return nil }})
		cancel, result := startApp(t, a)
		run := <-live
		if err := a.Ready(ctx); err != nil {
			t.Fatal(err)
		}
		close(lost.done)
		ok, checks := a.CheckReadiness(ctx)
		if !ok || len(checks) != 4 || a.Ready(ctx) != nil {
			t.Fatal(checks)
		}
		for _, check := range checks[:3] {
			if check.OK || !check.Optional || check.Error == "" {
				t.Fatal(check)
			}
		}
		if run.Err() != nil {
			t.Fatal(run.Err())
		}
		cancel()
		if err := <-result; err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(calls, []string{"start:failed", "start:lost", "start:business", "stop:business", "stop:lost"}) {
			t.Fatal(calls)
		}
	})
}

func TestConcurrentNilExits(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	a := New(Options{})
	var calls []string
	done := make(chan struct{})
	for _, name := range []string{"a", "b"} {
		a.Register(&testService{fakeComponent: fakeComponent{name: name, log: &calls}, done: done})
	}
	a.Register(&testService{fakeComponent: fakeComponent{name: "trigger", log: &calls}, start: func(context.Context) error { close(done); return nil }})
	if err := a.Run(ctx); !errors.Is(err, ErrUnexpectedExit) {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(calls, []string{"start:a", "start:b", "start:trigger", "stop:trigger", "stop:b", "stop:a"}) {
		t.Fatal(calls)
	}
}
