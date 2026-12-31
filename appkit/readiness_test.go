package appkit

import (
	"context"
	"errors"
	"os"
	"reflect"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// startApp is for synctest bubbles. Keep process signal handling outside.
func startApp(t *testing.T, a *App) (context.CancelFunc, <-chan error) {
	t.Helper()
	a.signals = []os.Signal{}
	ctx, cancel := context.WithCancel(t.Context())
	run := make(chan error, 1)
	go func() { run <- a.Run(ctx) }()
	synctest.Wait()
	return cancel, run
}

func TestReadinessStartupAndParallelChecks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := New(Options{ReadinessConcurrency: 2, ReadinessTimeout: time.Second})
		var calls []string
		start := make(chan struct{})
		a.Register(&testService{fakeComponent: fakeComponent{name: "setup", log: &calls}, start: func(context.Context) error {
			<-start
			return nil
		}})
		var active, peak atomic.Int32
		check := func(ctx context.Context) error {
			n := active.Add(1)
			defer active.Add(-1)
			if n > 2 {
				t.Error("exceeded check limit")
			}
			if n == 2 {
				peak.Store(n)
			}
			time.Sleep(100 * time.Millisecond)
			return nil
		}
		a.RegisterReadiness("one", check)
		a.RegisterReadiness("two", check)
		a.RegisterReadinessWithPolicy(Optional, "slow", func(ctx context.Context) error {
			<-ctx.Done()
			return nil // Late success must still be attributed to this check.
		})
		a.RegisterReadiness("three", check)
		if a.Ready(t.Context()) == nil {
			t.Fatal("ready before Run")
		}
		cancel, run := startApp(t, a)
		if ok, got := a.CheckReadiness(t.Context()); ok || len(got) != 1 || got[0].Error != ErrStarting.Error() {
			t.Fatal(got)
		}
		close(start)
		synctest.Wait()
		now := time.Now()
		ok, got := a.CheckReadiness(t.Context())
		want := []ReadinessResult{
			{Name: "setup", OK: true}, {Name: "one", OK: true}, {Name: "two", OK: true},
			{Name: "slow", Optional: true, Error: context.DeadlineExceeded.Error()}, {Name: "three", OK: true},
		}
		if !ok || !reflect.DeepEqual(got, want) || peak.Load() != 2 || time.Since(now) != 1100*time.Millisecond {
			t.Fatalf("ready=%v results=%v peak=%d elapsed=%v", ok, got, peak.Load(), time.Since(now))
		}
		cancel()
		if err := <-run; err != nil {
			t.Fatal(err)
		}
	})
}

func TestReadinessRequestDeadlineAndStuckChecks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := New(Options{ReadinessConcurrency: 2, ReadinessTimeout: time.Second})
		var calls atomic.Int32
		release := make(chan struct{})
		for _, name := range []string{"db", "broker", "store"} {
			a.RegisterReadiness(name, func(ctx context.Context) error {
				calls.Add(1)
				d, ok := ctx.Deadline()
				if !ok || time.Until(d) != 50*time.Millisecond {
					t.Errorf("deadline in %s", time.Until(d))
				}
				<-release
				return nil
			})
		}
		cancel, run := startApp(t, a)
		for range 5 {
			ctx, stop := context.WithTimeout(t.Context(), 50*time.Millisecond)
			ok, results := a.CheckReadiness(ctx)
			stop()
			if ok || len(results) != 3 || calls.Load() != 2 {
				t.Fatalf("results=%v calls=%d", results, calls.Load())
			}
			for _, r := range results {
				if r.OK || r.Error != context.DeadlineExceeded.Error() {
					t.Fatal(r)
				}
			}
		}
		close(release)
		synctest.Wait()
		if len(a.checkSlots) != 0 {
			t.Fatal("late checks retained capacity")
		}
		cancel()
		if err := <-run; err != nil {
			t.Fatal(err)
		}
	})
}

func TestReadinessCoalescingAndCache(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := New(Options{ReadinessCacheTTL: 100 * time.Millisecond})
		var calls atomic.Int32
		release := make(chan struct{})
		a.RegisterReadiness("db", func(context.Context) error {
			calls.Add(1)
			<-release
			return nil
		})
		cancel, run := startApp(t, a)
		results := make(chan []ReadinessResult, 10)
		for range cap(results) {
			go func() {
				_, got := a.CheckReadiness(t.Context())
				results <- got
			}()
		}
		synctest.Wait()
		short, done := context.WithTimeout(t.Context(), time.Millisecond)
		defer done()
		if a.Ready(short) == nil || calls.Load() != 1 {
			t.Fatal("waiter did not respect its own deadline")
		}
		close(release)
		for range cap(results) {
			got := <-results
			if len(got) != 1 || !got[0].OK {
				t.Fatal(got)
			}
			got[0].OK = false
		}
		time.Sleep(99 * time.Millisecond)
		if a.Ready(t.Context()) != nil || calls.Load() != 1 {
			t.Fatal("cache was lost or mutated")
		}
		time.Sleep(time.Millisecond)
		if a.Ready(t.Context()) != nil || calls.Load() != 2 {
			t.Fatal("cache did not expire")
		}
		cancel()
		if err := <-run; err != nil {
			t.Fatal(err)
		}
	})
}

func TestReadinessInvalidation(t *testing.T) {
	for _, fatal := range []bool{false, true} {
		for _, cached := range []bool{false, true} {
			synctest.Test(t, func(t *testing.T) {
				a := New(Options{ReadinessCacheTTL: time.Hour, ShutdownDelay: time.Second})
				var calls []string
				lost := errors.New("lost service")
				service := &testService{fakeComponent: fakeComponent{name: "service", log: &calls}, done: make(chan struct{}), cause: lost}
				a.Register(service)
				release := make(chan struct{})
				a.RegisterReadiness("late", func(context.Context) error { <-release; return nil })
				cancel, run := startApp(t, a)
				defer cancel()
				result := make(chan error, 1)
				go func() { result <- a.Ready(t.Context()) }()
				synctest.Wait()
				if cached {
					close(release)
					if err := <-result; err != nil {
						t.Fatal(err)
					}
				}
				if fatal {
					close(service.done)
				} else {
					cancel()
				}
				synctest.Wait()
				assertDraining := func() {
					t.Helper()
					ok, checks := a.CheckReadiness(t.Context())
					if ok || len(checks) != 1 || checks[0].Error != ErrShuttingDown.Error() || a.probe != nil {
						t.Fatalf("fatal=%v cached=%v results=%v", fatal, cached, checks)
					}
				}
				assertDraining()
				if !cached {
					if err := <-result; err == nil {
						t.Fatal("in-flight request returned ready")
					}
					close(release)
					synctest.Wait()
					assertDraining()
				}
				if err := <-run; errors.Is(err, lost) != fatal || (!fatal && err != nil) {
					t.Fatal(err)
				}
				assertDraining()
			})
		}
	}
}
