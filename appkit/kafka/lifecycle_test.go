package kafka

import (
	"context"
	"errors"
	"os"
	"testing"
	"testing/synctest"
	"time"

	"github.com/karma-git/appkit-go/appkit"
	"github.com/karma-git/appkit-go/appkit/messaging"
)

func noopHandler(context.Context, messaging.Message) error { return nil }

type blockedSubscriber struct{ entered chan struct{} }

func (s blockedSubscriber) Subscribe(ctx context.Context, _ string) (<-chan *Delivery, error) {
	close(s.entered)
	<-ctx.Done()
	return nil, ctx.Err()
}
func (blockedSubscriber) Close() error { return nil }

func TestSubscriberExitCancelsStartingWorker(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	first, running := heldWorker(t)
	pending, err := NewWorker(WorkerConfig{Name: "pending"})
	if err != nil {
		t.Fatal(err)
	}
	sub := blockedSubscriber{make(chan struct{})}
	if err := pending.AddConsumerHandler("blocked", "topic", sub, noopHandler); err != nil {
		t.Fatal(err)
	}
	a := appkit.New(appkit.Options{})
	a.Register(first, pending)
	result := make(chan error, 1)
	go func() { result <- a.Run(ctx) }()
	select {
	case <-sub.entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := first.Ready(ctx); err != nil {
		t.Fatal(err)
	}
	close(running.stream)
	close(running.release)
	select {
	case err := <-result:
		if !errors.Is(err, appkit.ErrUnexpectedExit) {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	for _, w := range []*Worker{first, pending} {
		select {
		case <-w.Done():
		default:
			t.Fatal("worker still running")
		}
		if w.Ready(ctx) == nil {
			t.Fatal("stale worker readiness")
		}
	}
}

// synctest requires every goroutine in the bubble to exit.
func TestWorkerShutdownJoinsSubscribers(t *testing.T) {
	for _, cancelStartup := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			w, err := NewWorker(WorkerConfig{})
			if err != nil {
				t.Fatal(err)
			}
			if cancelStartup {
				sub := blockedSubscriber{make(chan struct{})}
				if err := w.AddConsumerHandler("blocked", "topic", sub, noopHandler); err != nil {
					t.Fatal(err)
				}
				go func() { <-sub.entered; cancel() }()
				if err := w.Start(ctx); !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
			} else {
				if err := w.Start(ctx); err != nil {
					t.Fatal(err)
				}
				cancel()
				if err := w.Stop(t.Context()); err != nil {
					t.Fatal(err)
				}
				if w.Err() != nil {
					t.Fatal(w.Err())
				}
			}
			<-w.Done()
		})
	}
}

type heldSubscriber struct {
	ctx     context.Context
	stream  chan *Delivery
	release chan struct{}
}

func (s *heldSubscriber) Subscribe(ctx context.Context, _ string) (<-chan *Delivery, error) {
	s.ctx = ctx
	return s.stream, nil
}

func (s *heldSubscriber) Close() error {
	<-s.release
	return nil
}

func heldWorker(t *testing.T) (*Worker, *heldSubscriber) {
	t.Helper()
	w, err := NewWorker(WorkerConfig{})
	if err != nil {
		t.Fatal(err)
	}
	sub := &heldSubscriber{stream: make(chan *Delivery), release: make(chan struct{})}
	if err := w.AddConsumerHandler("test", "topic", sub, noopHandler); err != nil {
		t.Fatal(err)
	}
	return w, sub
}

func TestWorkerStopDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w, sub := heldWorker(t)
		if err := w.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		start := time.Now()
		if err := w.Stop(ctx); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != time.Second {
			t.Fatalf("stop=%v elapsed=%v", err, time.Since(start))
		}
		if w.Ready(t.Context()) == nil {
			t.Fatal("ready during close")
		}
		close(sub.release)
		if err := w.Stop(t.Context()); err != nil {
			t.Fatal(err)
		}
		<-w.Done()
	})
}

type beforeWorkerStop struct{ check func() }

func (beforeWorkerStop) Name() string                 { return "later" }
func (beforeWorkerStop) Start(context.Context) error  { return nil }
func (s beforeWorkerStop) Stop(context.Context) error { s.check(); return nil }

func TestWorkerLivesUntilReverseStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w, sub := heldWorker(t)
		a := appkit.New(appkit.Options{Signals: []os.Signal{}, ShutdownDelay: time.Second})
		start := time.Now()
		a.Register(w, beforeWorkerStop{func() {
			if time.Since(start) != time.Second || sub.ctx.Err() != nil || w.Ready(t.Context()) != nil {
				t.Error("worker did not survive delay and earlier cleanup")
			}
			close(sub.release)
		}})
		ctx, cancel := context.WithCancel(t.Context())
		run := make(chan error, 1)
		go func() { run <- a.Run(ctx) }()
		synctest.Wait()
		cancel()
		if err := <-run; err != nil || sub.ctx.Err() == nil {
			t.Fatalf("run=%v subscription=%v", err, sub.ctx.Err())
		}
	})
}

func TestOptionalWorkerExit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w, sub := heldWorker(t)
		a := appkit.New(appkit.Options{Signals: []os.Signal{}})
		a.RegisterWithPolicy(appkit.Optional, w)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		result := make(chan error, 1)
		go func() { result <- a.Run(ctx) }()
		synctest.Wait()
		close(sub.stream)
		<-w.Done()
		// The close is still blocked. Failure must already be visible.
		ok, checks := a.CheckReadiness(ctx)
		if !ok || len(checks) != 1 || !checks[0].Optional || checks[0].OK || w.Ready(ctx) == nil {
			t.Fatalf("readiness after optional exit: %v %+v", ok, checks)
		}
		close(sub.release)
		cancel()
		if err := <-result; err != nil {
			t.Fatal(err)
		}
	})
}

type failedSubscriber struct{ err error }

func (s failedSubscriber) Subscribe(context.Context, string) (<-chan *Delivery, error) {
	return nil, s.err
}
func (failedSubscriber) Close() error { return nil }

func TestWorkerSubscriptionFailureRollsBack(t *testing.T) {
	w, sub := heldWorker(t)
	close(sub.release)
	cause := errors.New("subscribe failed")
	if err := w.AddConsumerHandler("second", "other", failedSubscriber{cause}, noopHandler); err != nil {
		t.Fatal(err)
	}
	if err := w.Start(t.Context()); !errors.Is(err, cause) || !errors.Is(w.Err(), cause) {
		t.Fatalf("start=%v terminal=%v", err, w.Err())
	}
	if sub.ctx.Err() == nil || w.Ready(t.Context()) == nil || w.Start(t.Context()) == nil {
		t.Fatal("partial startup left a live or restartable worker")
	}
}
