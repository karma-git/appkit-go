package appkit

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
)

type stopComponent struct {
	fakeComponent
	stop func(context.Context) error
}

func (s stopComponent) Stop(ctx context.Context) error { return s.stop(ctx) }

func TestShutdownEnvelope(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls []string
		now := time.Now()
		checkBudget := func(ctx context.Context, start, budget time.Duration) {
			t.Helper()
			deadline, ok := ctx.Deadline()
			if ctx.Err() != nil || !ok || time.Since(now) != start || time.Until(deadline) != budget {
				t.Errorf("start=%v remaining=%v err=%v", time.Since(now), time.Until(deadline), ctx.Err())
			}
		}
		release := make(chan struct{})
		a := New(Options{
			ShutdownTimeout: 10 * time.Second, ShutdownDelay: 2 * time.Second, TelemetryTimeout: 2 * time.Second,
			FinalizeTelemetry: func(ctx context.Context) error {
				checkBudget(ctx, 8*time.Second, 2*time.Second)
				<-release
				return nil
			},
		})
		a.Register(
			&stopComponent{fakeComponent{name: "db", log: &calls}, func(ctx context.Context) error {
				checkBudget(ctx, 5*time.Second, 3*time.Second)
				<-ctx.Done()
				return ctx.Err()
			}},
			&stopComponent{fakeComponent{name: "server", log: &calls}, func(ctx context.Context) error {
				checkBudget(ctx, 2*time.Second, 3*time.Second)
				<-release
				return nil
			}},
		)
		cancel, run := startApp(t, a)
		cancel()
		err := <-run
		close(release)
		if !errors.Is(err, context.DeadlineExceeded) || time.Since(now) != 10*time.Second {
			t.Fatalf("elapsed=%v err=%v", time.Since(now), err)
		}
		for _, name := range []string{"stop server", "stop db", "finalize telemetry"} {
			if !strings.Contains(err.Error(), name) {
				t.Fatalf("missing %s in %v", name, err)
			}
		}
	})
}

func TestInvalidShutdownEnvelope(t *testing.T) {
	a := New(Options{
		ShutdownDelay: time.Second, ShutdownTimeout: 2 * time.Second,
		TelemetryTimeout: time.Second, FinalizeTelemetry: func(context.Context) error { return nil },
	})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := a.Run(ctx); err == nil {
		t.Fatal("accepted shutdown settings without cleanup budget")
	}
}

func TestSecondSignalSkipsDelay(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires POSIX signals")
	}
	if os.Getenv("APPKIT_SIGNAL_CHILD") == "1" {
		a := New(Options{ShutdownDelay: time.Minute, ShutdownTimeout: 2 * time.Minute})
		var calls []string
		a.Register(&testService{fakeComponent: fakeComponent{name: "listener", log: &calls}, start: func(ctx context.Context) error {
			go func() {
				fmt.Println("listening")
				<-ctx.Done()
				fmt.Println("draining")
			}()
			return nil
		}})
		if err := a.Run(t.Context()); err != nil {
			t.Fatal(err)
		}
		if strings.Join(calls, ",") != "start:listener,stop:listener" {
			t.Fatal(calls)
		}
		return
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestSecondSignalSkipsDelay$")
	cmd.Env = append(os.Environ(), "APPKIT_SIGNAL_CHILD=1")
	cmd.Stderr = os.Stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	scanner := bufio.NewScanner(stdout)
	for _, stage := range []string{"listening", "draining"} {
		if !scanner.Scan() || scanner.Text() != stage {
			t.Fatalf("waiting for %s, got %q (%v)", stage, scanner.Text(), scanner.Err())
		}
		if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("second signal failed to trigger cleanup: %v", err)
	}
}

func TestFatalRollbackRedistributesUnusedTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls []string
		fatal, cleanup, flush := errors.New("startup"), errors.New("cleanup"), errors.New("flush")
		start := time.Now()
		a := New(Options{
			Signals: []os.Signal{}, ShutdownTimeout: 10 * time.Second, ShutdownDelay: 3 * time.Second,
			FinalizeTelemetry: func(ctx context.Context) error {
				d, _ := ctx.Deadline()
				if ctx.Err() != nil || time.Until(d) != 2*time.Second || time.Since(start) != time.Second {
					t.Errorf("unexpected telemetry budget %v", time.Until(d))
				}
				return flush
			},
		})
		a.Register(
			&stopComponent{fakeComponent{name: "db", log: &calls}, func(ctx context.Context) error {
				d, _ := ctx.Deadline()
				if time.Until(d) != 7*time.Second {
					t.Errorf("remaining budget %v", time.Until(d))
				}
				return cleanup
			}},
			&stopComponent{fakeComponent{name: "server", log: &calls}, func(ctx context.Context) error {
				time.Sleep(time.Second)
				return nil
			}},
			&fakeComponent{name: "broken", log: &calls, startErr: fatal},
		)
		err := a.Run(t.Context())
		if !errors.Is(err, fatal) || !errors.Is(err, cleanup) || !errors.Is(err, flush) {
			t.Fatal(err)
		}
	})
}

func TestOptionalTelemetryStartFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls []string
		failure := errors.New("exporter unavailable")
		a := New(Options{Telemetry: &fakeComponent{name: "otel", log: &calls, startErr: failure}})
		a.Register(&fakeComponent{name: "service", log: &calls})
		cancel, run := startApp(t, a)
		defer cancel()
		ok, checks := a.CheckReadiness(t.Context())
		if !ok || len(checks) != 2 || !checks[0].Optional || checks[0].OK || checks[0].Error != failure.Error() || !checks[1].OK {
			t.Fatalf("readiness = %v, checks = %v", ok, checks)
		}
		cancel()
		if err := <-run; err != nil || strings.Join(calls, ",") != "start:otel,start:service,stop:service" {
			t.Fatalf("calls=%v err=%v", calls, err)
		}
	})
}

func TestTelemetryReserveOnRollback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls []string
		fatal, flush := errors.New("startup"), errors.New("flush")
		start := time.Now()
		a := New(Options{
			Signals: []os.Signal{}, ShutdownTimeout: 10 * time.Second, TelemetryTimeout: 3 * time.Second,
			Telemetry: &stopComponent{fakeComponent{name: "otel", log: &calls}, func(ctx context.Context) error {
				calls = append(calls, "stop:otel")
				end, _ := ctx.Deadline()
				if ctx.Err() != nil || time.Since(start) != 7*time.Second || time.Until(end) != 3*time.Second {
					t.Errorf("unexpected final context: %v", ctx)
				}
				return flush
			}},
		})
		a.Register(
			&stopComponent{fakeComponent{name: "service", log: &calls}, func(ctx context.Context) error {
				<-ctx.Done()
				return ctx.Err()
			}},
			&fakeComponent{name: "broken", log: &calls, startErr: fatal},
		)
		err := a.Run(t.Context())
		if !errors.Is(err, fatal) || !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, flush) {
			t.Fatal(err)
		}
		if strings.Join(calls, ",") != "start:otel,start:service,start:broken,stop:otel" {
			t.Fatal(calls)
		}
	})
}

func TestConflictingTelemetryOwnership(t *testing.T) {
	a := New(Options{Telemetry: &fakeComponent{}, FinalizeTelemetry: func(context.Context) error { return nil }})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := a.Run(ctx); err == nil {
		t.Fatal("accepted both telemetry owners")
	}
}
