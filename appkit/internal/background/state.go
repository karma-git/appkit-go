// Package background tracks single-use component lifetimes.
package background

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
)

// State publishes the first exit across one or more serving goroutines.
type State struct {
	workers  sync.WaitGroup
	init     sync.Once
	done     chan struct{}
	once     sync.Once
	live     atomic.Bool
	stopping atomic.Bool
	err      error
}

func (s *State) Done() <-chan struct{} {
	s.init.Do(func() { s.done = make(chan struct{}) })
	return s.done
}

func (s *State) Err() error {
	select {
	case <-s.Done():
		return s.err
	default:
		return nil
	}
}

func (s *State) Ready(context.Context) error {
	if !s.live.Load() || s.stopping.Load() {
		return errors.New("component is not running")
	}
	return nil
}

func (s *State) Start() { s.live.Store(true) }
func (s *State) Stop()  { s.stopping.Store(true) }
func (s *State) Wait()  { s.workers.Wait() }

func (s *State) Go(run func() error) {
	s.workers.Go(func() {
		err := run()

		s.once.Do(func() {
			s.Done()
			s.live.Store(false)
			if !s.stopping.Load() {
				s.err = err
			}
			close(s.done)
		})
	})
}
