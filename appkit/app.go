// Package appkit coordinates service startup, readiness checks, migrations and graceful shutdown.
package appkit

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// ErrShuttingDown is returned by App.Ready once graceful shutdown has started.
var ErrShuttingDown = errors.New("service is shutting down")

// Component is a lifecycle-managed runtime unit (RPC server, admin server,
// database pool, Kafka consumer router, background worker).
type Component interface {
	Name() string
	Start(ctx context.Context) error
	Stop(ctx context.Context) error
}

// TerminalResult reports the first background exit after successful Start.
// Done must be stable and close after publishing Err. Any exit before
// cancellation or Stop is unexpected, even when Err returns nil.
type TerminalResult interface {
	Done() <-chan struct{}
	Err() error
}

// ErrUnexpectedExit identifies an unscheduled exit without an error.
var ErrUnexpectedExit = errors.New("component exited unexpectedly")

func exitError(t TerminalResult) error {
	if err := t.Err(); err != nil {
		return err
	}
	return ErrUnexpectedExit
}

// FailurePolicy controls whether failure affects the whole application.
type FailurePolicy int

const (
	Critical FailurePolicy = iota
	Optional
)

type registration struct {
	Component
	policy       FailurePolicy
	startFailure atomic.Pointer[error]
}

func (r *registration) failure() error {
	if failure := r.startFailure.Load(); failure != nil {
		return *failure
	}
	if t, ok := r.Component.(TerminalResult); ok {
		select {
		case <-t.Done():
			return exitError(t)
		default:
		}
	}
	return nil
}

func (r *registration) check(ctx context.Context) error {
	if err := r.failure(); err != nil {
		return err
	}
	if rc, ok := r.Component.(ReadinessChecker); ok {
		return rc.Ready(ctx)
	}
	return nil
}

// ReadinessChecker is optionally implemented by Components that contribute to /readyz.
type ReadinessChecker interface {
	Ready(ctx context.Context) error
}

// Migrator executes idempotent database schema migrations for a storage backend.
type Migrator interface {
	Name() string
	Up(ctx context.Context) error
	Status(ctx context.Context) (string, error)
}

// ReadinessResult captures the outcome of an individual readiness probe.
type ReadinessResult struct {
	Optional bool   `json:"optional,omitempty"`
	Name     string `json:"name"`
	OK       bool   `json:"ok"`
	Error    string `json:"error,omitempty"`
}

// Options configures App lifecycle behavior.
type Options struct {
	Name   string
	Logger *slog.Logger
	// ShutdownTimeout includes delay, reverse cleanup and final telemetry.
	ShutdownTimeout time.Duration
	ShutdownDelay   time.Duration
	// Telemetry starts first as an Optional component. Its Stop runs last
	// in the reserved window, including on startup rollback.
	Telemetry Component
	// FinalizeTelemetry is an alternative for already initialized telemetry.
	// Set at most one of Telemetry and FinalizeTelemetry.
	FinalizeTelemetry func(context.Context) error
	// The reserve defaults to the smaller of two seconds and a fifth of
	// ShutdownTimeout when either form of telemetry is configured.
	TelemetryTimeout time.Duration
	// Defaults are four concurrent checks, one second per check and no cache.
	ReadinessConcurrency int
	ReadinessTimeout     time.Duration
	ReadinessCacheTTL    time.Duration
	// Signals defaults to SIGINT and SIGTERM. An empty slice disables signals.
	Signals []os.Signal
	Stdout  io.Writer
}

type namedCheck struct {
	component *registration
	policy    FailurePolicy
	name      string
	fn        func(context.Context) error
}

// App coordinates startup, readiness reporting, migrations, and graceful shutdown.
type App struct {
	name              string
	logger            *slog.Logger
	shutdownTimeout   time.Duration
	shutdownDelay     time.Duration
	telemetry         *registration
	finalizeTelemetry func(context.Context) error
	telemetryTimeout  time.Duration
	checkSlots        chan struct{}
	checkTimeout      time.Duration
	cacheTTL          time.Duration
	signals           []os.Signal
	stdout            io.Writer

	mu         sync.RWMutex
	components []*registration
	checks     []namedCheck
	migrators  []Migrator
	serving    context.Context
	shutdownAt time.Time
	probe      *readinessProbe
}

// New creates a new App lifecycle manager.
func New(opts Options) *App {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	timeout := opts.ShutdownTimeout
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	telemetry := opts.TelemetryTimeout
	if opts.Telemetry == nil && opts.FinalizeTelemetry == nil {
		telemetry = 0
	} else if telemetry <= 0 {
		telemetry = min(2*time.Second, timeout/5)
	}
	limit := opts.ReadinessConcurrency
	if limit <= 0 {
		limit = 4
	}
	checkTimeout := opts.ReadinessTimeout
	if checkTimeout <= 0 {
		checkTimeout = time.Second
	}
	sigs := opts.Signals
	if sigs == nil {
		sigs = []os.Signal{syscall.SIGINT, syscall.SIGTERM}
	}
	stdout := opts.Stdout
	if stdout == nil {
		stdout = os.Stdout
	}
	a := &App{
		name:              opts.Name,
		logger:            logger,
		shutdownTimeout:   timeout,
		shutdownDelay:     max(0, opts.ShutdownDelay),
		telemetryTimeout:  telemetry,
		finalizeTelemetry: opts.FinalizeTelemetry,
		checkSlots:        make(chan struct{}, limit),
		checkTimeout:      checkTimeout,
		cacheTTL:          opts.ReadinessCacheTTL,
		signals:           sigs,
		stdout:            stdout,
	}
	if opts.Telemetry != nil {
		a.telemetry = a.register(Optional, opts.Telemetry)
	}
	return a
}

// Register adds one or more lifecycle components.
// Components are started in registration order and stopped in reverse order.
// Any component implementing ReadinessChecker is automatically wired into Ready.
func (a *App) Register(components ...Component) {
	a.RegisterWithPolicy(Critical, components...)
}

// RegisterWithPolicy applies policy to each component and its readiness contribution.
func (a *App) RegisterWithPolicy(policy FailurePolicy, components ...Component) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, c := range components {
		if c == nil {
			continue
		}
		a.register(policy, c)
	}
}

func (a *App) register(policy FailurePolicy, c Component) *registration {
	r := &registration{Component: c, policy: policy}
	a.components = append(a.components, r)
	_, checks := c.(ReadinessChecker)
	_, reports := c.(TerminalResult)
	if checks || reports || policy == Optional {
		a.checks = append(a.checks, namedCheck{name: c.Name(), fn: r.check, policy: policy, component: r})
	}
	return r
}

// RegisterReadiness registers a critical standalone readiness check.
func (a *App) RegisterReadiness(name string, fn func(context.Context) error) {
	a.RegisterReadinessWithPolicy(Critical, name, fn)
}

// RegisterReadinessWithPolicy includes optional failures in diagnostics only.
func (a *App) RegisterReadinessWithPolicy(policy FailurePolicy, name string, fn func(context.Context) error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.checks = append(a.checks, namedCheck{name: name, fn: fn, policy: policy})
}

// RegisterMigrator registers a database migrator used by `migrate up` / `migrate status`.
func (a *App) RegisterMigrator(migrators ...Migrator) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, m := range migrators {
		if m != nil {
			a.migrators = append(a.migrators, m)
		}
	}
}

// Run observes background exits throughout startup and service. Start must
// honor cancellation and unwind partial work before returning an error.
func (a *App) Run(ctx context.Context) error {
	if a.telemetry != nil && a.finalizeTelemetry != nil {
		return errors.New("set only one of Telemetry and FinalizeTelemetry")
	}
	if a.shutdownDelay >= a.shutdownTimeout-a.telemetryTimeout {
		return errors.New("shutdown delay and telemetry reserve must leave time for component cleanup")
	}
	signals := make(chan os.Signal, 2)
	if len(a.signals) > 0 {
		signal.Notify(signals, a.signals...)
		defer signal.Stop(signals)
	}
	runCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	a.mu.RLock()
	components := append([]*registration(nil), a.components...)
	a.mu.RUnlock()

	var watchers sync.WaitGroup
	// Consume only the first signal here. The delay can then observe a
	// second signal even if it arrived while Start was unwinding.
	watchers.Go(func() {
		select {
		case <-signals:
			a.beginDrain()
			cancel(nil)
		case <-runCtx.Done():
			a.beginDrain()
		}
	})
	var fatal atomic.Pointer[error]
	fail := func(r *registration, err error) {
		if r.policy != Optional {
			a.beginDrain()
			fatal.CompareAndSwap(nil, &err)
			cancel(*fatal.Load())
		}
		a.logger.Error("component failed", "component", r.Name(), "optional", r.policy == Optional, "error", err)
	}
	started := make([]*registration, 0, len(components))
	for _, r := range components {
		if runCtx.Err() != nil {
			break
		}
		a.logger.InfoContext(runCtx, "starting component", "component", r.Name())
		if err := r.Start(runCtx); err != nil {
			if runCtx.Err() != nil {
				break
			}
			r.startFailure.Store(&err)
			fail(r, fmt.Errorf("start %s: %w", r.Name(), err))
			continue
		}
		started = append(started, r)
		if t, ok := r.Component.(TerminalResult); ok {
			observe := func() {
				select {
				case <-runCtx.Done():
				case <-t.Done():
					if runCtx.Err() == nil {
						fail(r, fmt.Errorf("run %s: %w", r.Name(), exitError(t)))
					}
				}
			}
			select {
			case <-t.Done():
				observe()
			default:
				watchers.Go(observe)
			}
		}
	}

	if runCtx.Err() == nil {
		a.mu.Lock()
		a.serving = runCtx
		a.mu.Unlock()
		a.logger.InfoContext(runCtx, "application started", "service", a.name)
	}
	<-runCtx.Done()
	a.beginDrain()
	watchers.Wait()
	if failure := fatal.Load(); failure != nil {
		return errors.Join(*failure, a.shutdown(started, nil))
	}
	return a.shutdown(started, signals)
}

// RunCLI dispatches the standard single-binary modes:
//   - (no args) or `serve`: runs the application lifecycle.
//   - `migrate up`: runs all registered migrators idempotently.
//   - `migrate status`: prints migration status for all registered migrators.
func (a *App) RunCLI(ctx context.Context, args []string) error {
	if len(args) == 0 || args[0] == "serve" {
		return a.Run(ctx)
	}
	if args[0] == "migrate" {
		if len(args) < 2 {
			return errors.New("usage: migrate <up|status>")
		}
		return a.runMigrate(ctx, args[1])
	}
	return fmt.Errorf("unknown command %q (expected serve or migrate)", args[0])
}

func (a *App) runMigrate(ctx context.Context, action string) error {
	a.mu.RLock()
	migrators := append([]Migrator(nil), a.migrators...)
	a.mu.RUnlock()

	if len(migrators) == 0 {
		return errors.New("no migrators registered")
	}

	switch action {
	case "up":
		for _, m := range migrators {
			a.logger.InfoContext(ctx, "running migrations", slog.String("migrator", m.Name()))
			if err := m.Up(ctx); err != nil {
				return fmt.Errorf("migrate up %s: %w", m.Name(), err)
			}
			a.logger.InfoContext(ctx, "migrations complete", slog.String("migrator", m.Name()))
		}
		return nil
	case "status":
		for _, m := range migrators {
			status, err := m.Status(ctx)
			if err != nil {
				return fmt.Errorf("migrate status %s: %w", m.Name(), err)
			}
			fmt.Fprintf(a.stdout, "=== %s ===\n%s\n", m.Name(), status)
		}
		return nil
	default:
		return fmt.Errorf("unknown migrate action %q (expected up or status)", action)
	}
}
