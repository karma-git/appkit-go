package appkit

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"
)

// Start the grace clock once, including time spent unwinding startup.
func (a *App) beginDrain() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.shutdownAt.IsZero() {
		a.shutdownAt = time.Now()
		if a.probe != nil && a.probe.cancel != nil {
			a.probe.cancel()
		}
		a.probe = nil
	}
}

func (a *App) shutdown(started []*registration, interrupt <-chan os.Signal) error {
	finalize := a.finalizeTelemetry
	if len(started) > 0 && started[0] == a.telemetry {
		finalize = started[0].Stop
		started = started[1:]
	}
	end := a.shutdownAt.Add(a.shutdownTimeout)
	cleanupEnd := end
	if finalize != nil {
		cleanupEnd = end.Add(-a.telemetryTimeout)
	}
	if interrupt != nil && a.shutdownDelay > 0 {
		select {
		case <-time.After(time.Until(a.shutdownAt.Add(a.shutdownDelay))):
		case <-interrupt:
		}
	}

	var errs []error
	for i := len(started) - 1; i >= 0; i-- {
		c := started[i]
		a.logger.Info("stopping component", "component", c.Name())
		// Redistribute unused time, preserving an equal share for each
		// remaining dependency even if a callback ignores cancellation.
		now := time.Now()
		deadline := now.Add(cleanupEnd.Sub(now) / time.Duration(i+1))
		if err := stopBy(deadline, c.Stop); err != nil {
			a.logger.Error("component stop failed", "component", c.Name(), "error", err)
			errs = append(errs, fmt.Errorf("stop %s: %w", c.Name(), err))
		}
	}
	if finalize != nil {
		deadline := time.Now().Add(a.telemetryTimeout)
		if end.Before(deadline) {
			deadline = end
		}
		if err := stopBy(deadline, finalize); err != nil {
			errs = append(errs, fmt.Errorf("finalize telemetry: %w", err))
		}
	}
	return errors.Join(errs...)
}

func stopBy(deadline time.Time, stop func(context.Context) error) error {
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- stop(ctx) }()
	select {
	case err := <-done:
		if !time.Now().Before(deadline) && !errors.Is(err, context.DeadlineExceeded) {
			return errors.Join(err, context.DeadlineExceeded)
		}
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}
