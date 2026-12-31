package appkit

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"
)

// ErrStarting indicates that Run has not completed startup.
var ErrStarting = errors.New("service has not completed startup")

// One probe serves both concurrent callers and (optionally) the cache.
// Closing done publishes immutable results, always copied before returning.
type readinessProbe struct {
	done    chan struct{}
	cancel  context.CancelFunc
	results []ReadinessResult
	expires time.Time
}

// readinessError requires a.mu. Consult the run context directly so that
// cancellation is visible even before the shutdown goroutine gets scheduled.
func (a *App) readinessError() error {
	if !a.shutdownAt.IsZero() || (a.serving != nil && a.serving.Err() != nil) {
		return ErrShuttingDown
	}
	if a.serving == nil {
		return ErrStarting
	}
	return nil
}

// CheckReadiness coalesces concurrent calls. The initiating request sets
// the shared budget. Each waiter can abandon the probe independently.
func (a *App) CheckReadiness(ctx context.Context) (bool, []ReadinessResult) {
	results, err := a.readiness(ctx)
	if err != nil {
		return false, []ReadinessResult{{Name: "app", Error: err.Error()}}
	}
	for _, result := range results {
		if !result.OK && !result.Optional {
			return false, results
		}
	}
	return true, results
}

func (a *App) readiness(ctx context.Context) ([]ReadinessResult, error) {
	a.mu.Lock()
	if err := a.readinessError(); err != nil {
		a.mu.Unlock()
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		a.mu.Unlock()
		return nil, err
	}
	checks := a.checks
	p := a.probe
	if p == nil || (!p.expires.IsZero() && !time.Now().Before(p.expires)) {
		probeCtx, cancel := context.WithCancel(ctx)
		p = &readinessProbe{done: make(chan struct{}), cancel: cancel}
		a.probe = p
		a.mu.Unlock()

		p.results = a.runChecks(probeCtx, checks)
		cancel()
		a.mu.Lock()
		p.cancel = nil // Avoid retaining the request context in the cache.
		if a.probe == p {
			if a.cacheTTL > 0 && ctx.Err() == nil {
				p.expires = time.Now().Add(a.cacheTTL)
			} else {
				a.probe = nil
			}
		}
		close(p.done)
		a.mu.Unlock()
	} else {
		a.mu.Unlock()
		select {
		case <-p.done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}

	results := slices.Clone(p.results)
	for i := range results {
		// A terminal exit supersedes a cached or in-flight success, even
		// before the lifecycle watcher has observed Done.
		if r := checks[i].component; r != nil {
			if err := r.failure(); err != nil {
				results[i].OK, results[i].Error = false, err.Error()
			}
		}
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	return results, a.readinessError()
}

func (a *App) runChecks(ctx context.Context, checks []namedCheck) []ReadinessResult {
	results := make([]ReadinessResult, len(checks))
	jobs := make(chan int)
	var workers sync.WaitGroup
	for range min(len(checks), cap(a.checkSlots)) {
		workers.Go(func() {
			for i := range jobs {
				check := checks[i]
				result := ReadinessResult{Name: check.name, Optional: check.policy == Optional, OK: true}
				if err := a.runCheck(ctx, check); err != nil {
					result.OK, result.Error = false, err.Error()
				}
				results[i] = result
			}
		})
	}
	for i := range checks {
		jobs <- i
	}
	close(jobs)
	workers.Wait()
	return results
}

func (a *App) runCheck(parent context.Context, check namedCheck) error {
	if err := parent.Err(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(parent, a.checkTimeout)
	defer cancel()
	select {
	case a.checkSlots <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	// The callback owns its slot until it actually returns, including
	// across timeouts and later probes. Never block sending a late result.
	done := make(chan error, 1)
	go func() {
		err := ctx.Err()
		if err == nil {
			err = check.fn(ctx)
		}
		<-a.checkSlots
		done <- err
	}()
	select {
	case err := <-done:
		if cause := ctx.Err(); cause != nil {
			return cause
		}
		// The deadline timer and a late result can become runnable together.
		if deadline, ok := ctx.Deadline(); ok && !time.Now().Before(deadline) {
			return context.DeadlineExceeded
		}
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Ready reports lifecycle and critical check failures.
func (a *App) Ready(ctx context.Context) error {
	results, err := a.readiness(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, r := range results {
		if !r.OK && !r.Optional {
			errs = append(errs, fmt.Errorf("%s: %s", r.Name, r.Error))
		}
	}
	return errors.Join(errs...)
}
