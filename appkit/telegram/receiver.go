package telegram

import (
	"context"
	"errors"
	"sync"

	"github.com/karma-git/appkit-go/appkit/internal/background"
)

// Receiver adapts one polling loop to the AppKit component lifecycle.
type Receiver struct {
	state  background.State
	poller *Poller
	handle func(context.Context, Update) error
	mu     sync.Mutex
	cancel context.CancelFunc
}

// Receiver constructs a single-use component without starting any work.
func (p *Poller) Receiver(handle func(context.Context, Update) error) *Receiver {
	return &Receiver{poller: p, handle: handle}
}

func (*Receiver) Name() string                      { return "telegram" }
func (r *Receiver) Done() <-chan struct{}           { return r.state.Done() }
func (r *Receiver) Err() error                      { return r.state.Err() }
func (r *Receiver) Ready(ctx context.Context) error { return r.state.Ready(ctx) }

func (r *Receiver) Start(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cancel != nil || r.handle == nil || r.poller == nil || r.poller.credentials.token == "" {
		return errors.New("telegram: invalid receiver start")
	}
	ctx, r.cancel = context.WithCancel(ctx)
	r.state.Start()
	r.state.Go(func() error {
		if err := r.poller.Run(ctx, r.handle); err != nil {
			return &receiverError{err}
		}
		return nil
	})
	return nil
}

func (r *Receiver) Stop(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cancel == nil {
		return nil
	}
	r.state.Stop()
	r.cancel()
	select {
	case <-r.Done():
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// App.Run logs terminal errors automatically. Expose causes only through
// explicit inspection, never through the displayed error string.
type receiverError struct{ cause error }

func (*receiverError) Error() string   { return "telegram: receiver failed" }
func (e *receiverError) Unwrap() error { return e.cause }
