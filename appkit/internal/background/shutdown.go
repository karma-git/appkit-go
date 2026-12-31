package background

import (
	"context"
	"errors"
	"net/http"
	"sync"
)

// Close starts cleanup even for an expired context. Libraries with no
// cancellable Close method may finish after the caller's deadline.
func Close(ctx context.Context, closeFn func() error) error {
	done := make(chan error, 1)
	go func() { done <- closeFn() }()
	select {
	case err := <-done:
		return errors.Join(err, ctx.Err())
	case <-ctx.Done():
		return ctx.Err()
	}
}

// ShutdownHTTP stops admission on all listeners together. Force-close
// remaining connections when graceful shutdown runs out of time.
func (s *State) ShutdownHTTP(ctx context.Context, servers ...*http.Server) error {
	s.Stop()
	return Close(ctx, func() error {
		errs := make([]error, len(servers))
		var wg sync.WaitGroup
		for i, srv := range servers {
			if srv == nil {
				continue
			}
			wg.Go(func() {
				if err := srv.Shutdown(ctx); err != nil {
					errs[i] = errors.Join(err, srv.Close())
				}
			})
		}
		wg.Wait()
		s.Wait()
		return errors.Join(errs...)
	})
}
