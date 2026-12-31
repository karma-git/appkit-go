package outbox

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/karma-git/appkit-go/appkit/messaging"
	"go.opentelemetry.io/otel/trace"
)

func testRelay(t *testing.T, pub messaging.Publisher) *Relay {
	t.Helper()
	r, err := NewDeferredRelay(func() *pgxpool.Pool { return nil }, pub, RelayConfig{
		Table: defaultTable, ConcurrencyMode: "skip_locked", BatchSize: 2, MaxAttempts: 2, PollInterval: time.Hour, PublishTimeout: time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestRelayConcurrentLifecycle(t *testing.T) {
	r := testRelay(t, &publisher{})
	if r.Start(t.Context()) == nil || r.Ready(t.Context()) == nil {
		t.Fatal("nil pool admitted")
	}
	var starts, lookups atomic.Int32
	r.pool = func() relayDB { lookups.Add(1); return &testPool{} }
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var wg sync.WaitGroup
	gate := make(chan struct{})
	for range 16 {
		wg.Go(func() {
			<-gate
			if r.Start(ctx) == nil {
				starts.Add(1)
			}
		})
		wg.Go(func() { <-gate; _ = r.Ready(ctx) })
		wg.Go(func() {
			<-gate
			if err := r.Stop(t.Context()); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Go(func() { <-gate; cancel() })
	close(gate)
	wg.Wait()
	if starts.Load() > 1 || lookups.Load() != starts.Load() {
		t.Fatal("duplicate loop")
	}
	assertStopped(t, r)
}

func assertStopped(t *testing.T, r *Relay) {
	t.Helper()
	select {
	case <-r.done:
	default:
		t.Fatal("Stop returned before completion")
	}
	if r.Ready(t.Context()) == nil || r.Start(t.Context()) == nil || r.Stop(t.Context()) != nil {
		t.Fatal("unstable terminal state")
	}
}

type testPool struct {
	*pgxpool.Pool
	tx        testTx
	begins    int
	updates   int
	loseClaim bool
}
type sampleRow struct{}

func (sampleRow) Scan(...any) error                                { return nil }
func (*testPool) QueryRow(context.Context, string, ...any) pgx.Row { return sampleRow{} }
func (db *testPool) Begin(context.Context) (pgx.Tx, error)         { db.begins++; return &db.tx, nil }

func (db *testPool) Exec(ctx context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	db.updates++
	if db.loseClaim {
		return pgconn.NewCommandTag("UPDATE 0"), nil
	}
	return pgconn.NewCommandTag("UPDATE 1"), ctx.Err()
}

type testTx struct {
	pgx.Tx
	commits, cleanups int
}

func (tx *testTx) QueryRow(context.Context, string, ...any) pgx.Row {
	// Simulate two reservations followed by an empty poll.
	return testRow{empty: tx.commits%3 == 2}
}
func (*testTx) Exec(ctx context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, ctx.Err()
}
func (tx *testTx) Commit(ctx context.Context) error { tx.commits++; return ctx.Err() }
func (tx *testTx) Rollback(context.Context) error   { tx.cleanups++; return nil }

type testRow struct{ empty bool }

func (row testRow) Scan(dest ...any) error {
	if row.empty {
		return pgx.ErrNoRows
	}
	*dest[0].(*int64) = 1
	*dest[1].(*string) = "event-id"
	*dest[2].(*string) = "events"
	*dest[3].(*string) = "order-1"
	*dest[4].(*[]byte) = []byte("placed")
	*dest[5].(*map[string]string) = map[string]string{
		"traceparent": "00-01000000000000000000000000000000-0200000000000000-01",
		"custom":      "value",
	}
	*dest[6].(*int) = 1
	return nil
}

type stalledPublisher struct {
	publisher
	entered chan context.Context
	release chan struct{}
}

func (p *stalledPublisher) Publish(ctx context.Context, m Message) error {
	p.entered <- ctx
	<-p.release
	return p.publisher.Publish(ctx, m)
}

func TestRelayDrain(t *testing.T) {
	for _, mode := range []string{"stop", "parent", "deadline"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := &stalledPublisher{entered: make(chan context.Context, 2), release: make(chan struct{})}
				db := &testPool{}
				r := testRelay(t, p)
				r.pool = func() relayDB { return db }
				parent, cancel := context.WithCancel(t.Context())
				defer cancel()
				if err := r.Start(parent); err != nil {
					t.Fatal(err)
				}
				publish := <-p.entered
				if db.tx.commits != 1 || db.tx.cleanups != 1 || db.updates != 0 {
					t.Fatal("publish started before the reservation transaction returned")
				}
				deadline, ok := publish.Deadline()
				if !ok || time.Until(deadline) != r.cfg.PublishTimeout ||
					trace.SpanContextFromContext(publish).TraceID() != (trace.TraceID{1}) {
					t.Fatal("publisher context lost deadline or stored trace")
				}
				if r.Ready(parent) != nil || r.Start(parent) == nil {
					t.Fatal("expected one running relay")
				}
				if mode == "parent" {
					cancel()
					if r.Ready(parent) == nil {
						t.Fatal("ready after parent cancellation")
					}
				}
				budget, stop := context.WithTimeout(t.Context(), time.Second)
				defer stop()
				result := make(chan error, 1)
				go func() { result <- r.Stop(budget) }()
				synctest.Wait()
				if r.Ready(parent) == nil || publish.Err() != nil || len(result) != 0 {
					t.Fatal("expected unready relay draining active publish")
				}
				want := 1
				if mode == "deadline" {
					want = 0
					time.Sleep(time.Second)
					if err := <-result; !errors.Is(err, context.DeadlineExceeded) || publish.Err() == nil {
						t.Fatalf("expected abort, got %v", err)
					}
					synctest.Wait()
					assertStopped(t, r)
					close(p.release)
					synctest.Wait()
				} else {
					close(p.release)
					if err := <-result; err != nil {
						t.Fatal(err)
					}
					synctest.Wait()
					assertStopped(t, r)
				}
				if db.begins != 1 || db.tx.cleanups != 1 || db.updates != want || db.tx.commits != 1 || len(p.messages) != 1 {
					t.Fatalf("begins=%d cleanup=%d updates=%d commits=%d messages=%d", db.begins, db.tx.cleanups, db.updates, db.tx.commits, len(p.messages))
				}
				msg := p.messages[0]
				if msg.MessageID != "event-id" || msg.Topic != "events" || msg.PartitionKey != "order-1" ||
					string(msg.Payload) != "placed" || msg.Headers["custom"] != "value" {
					t.Fatalf("unexpected publication: %+v", msg)
				}
			})
		})
	}
}

type blockedSample struct {
	*testPool
	entered chan struct{}
}

func (db *blockedSample) QueryRow(ctx context.Context, _ string, _ ...any) pgx.Row {
	close(db.entered)
	<-ctx.Done()
	return sampleRow{}
}

func TestRelayCancellationBeforeClaim(t *testing.T) {
	for _, alreadyCanceled := range []bool{false, true} {
		db := &blockedSample{testPool: &testPool{}, entered: make(chan struct{})}
		r := testRelay(t, &publisher{})
		r.pool = func() relayDB { return db }
		ctx, cancel := context.WithCancel(t.Context())
		if alreadyCanceled {
			cancel()
		}
		if err := r.Start(ctx); err != nil {
			cancel()
			t.Fatal(err)
		}
		if !alreadyCanceled {
			<-db.entered
		}
		cancel()
		if r.Ready(ctx) == nil {
			t.Fatal("ready after cancellation")
		}
		select {
		case <-r.done:
		case <-time.After(5 * time.Second):
			t.Fatal("parent cancellation did not stop loop")
		}
		assertStopped(t, r)
		if db.begins != 0 {
			t.Fatal("claimed after cancellation")
		}
	}
}

type stalledSample struct {
	*testPool
	release chan struct{}
}

func (db *stalledSample) QueryRow(context.Context, string, ...any) pgx.Row {
	<-db.release
	return sampleRow{}
}

func TestRelayStopDeadlineDuringSample(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db := &stalledSample{&testPool{}, make(chan struct{})}
		r := testRelay(t, &publisher{})
		r.pool = func() relayDB { return db }
		if err := r.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if err := r.Stop(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
		close(db.release)
		synctest.Wait()
		assertStopped(t, r)
		if db.begins != 0 {
			t.Fatal("started a transaction after shutdown")
		}
	})
}

func TestPublishLease(t *testing.T) {
	for _, mode := range []string{"renew", "loss", "timeout"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := &stalledPublisher{entered: make(chan context.Context, 1), release: make(chan struct{})}
				db := &testPool{loseClaim: mode == "loss"}
				r := testRelay(t, p)
				r.cfg.BatchSize = 1
				if mode == "timeout" {
					r.cfg.PublishTimeout = 5 * time.Second
				}
				done := make(chan error, 1)
				go func() {
					_, err := r.batch(t.Context(), t.Context(), db)
					done <- err
				}()
				ctx := <-p.entered
				if mode != "renew" {
					defer close(p.release)
				}
				switch mode {
				case "renew":
					time.Sleep(leaseDuration + time.Second)
					synctest.Wait()
					if db.updates != 3 || ctx.Err() != nil {
						t.Fatalf("renewals=%d, context=%v", db.updates, ctx.Err())
					}
					close(p.release)
					if err := <-done; err != nil || db.updates != 4 {
						t.Fatalf("completion after renewal: updates=%d err=%v", db.updates, err)
					}
				case "loss":
					time.Sleep(leaseDuration / 3)
					synctest.Wait()
					if err := <-done; !errors.Is(err, errLeaseLost) || !errors.Is(ctx.Err(), context.Canceled) || db.updates != 1 {
						t.Fatalf("lease loss: updates=%d err=%v context=%v", db.updates, err, ctx.Err())
					}
				case "timeout":
					time.Sleep(r.cfg.PublishTimeout)
					synctest.Wait()
					if err := <-done; err != nil || !errors.Is(ctx.Err(), context.DeadlineExceeded) || db.updates != 1 {
						t.Fatalf("timeout: updates=%d err=%v context=%v", db.updates, err, ctx.Err())
					}
				}
			})
		})
	}
}
