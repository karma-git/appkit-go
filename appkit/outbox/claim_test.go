package outbox

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/karma-git/appkit-go/appkit/internal/testpostgres"
)

func postgresDB(t *testing.T, existing ...Message) *pgxpool.Pool {
	t.Helper()
	return testpostgres.Outbox(t, func(db *pgxpool.Pool) {
		for _, m := range existing {
			must(t, Insert(t.Context(), db, m))
		}
	})
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func runBatch(t *testing.T, r *Relay, db relayDB, want int) {
	t.Helper()
	n, err := r.batch(t.Context(), t.Context(), db)
	must(t, err)
	if n != want {
		t.Fatalf("processed %d, want %d", n, want)
	}
}

// At d0fab48 this competing update hit a 200 ms lock timeout in both modes.
// The advisory lock was also unavailable in leader mode.
func TestClaimContention(t *testing.T) {
	for _, mode := range []string{"leader", "skip_locked"} {
		t.Run(mode, func(t *testing.T) {
			db := postgresDB(t)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			for _, key := range []string{"a", "a", "b"} {
				must(t, Insert(ctx, db, Message{Topic: "events", PartitionKey: key}))
			}
			gate := &gatePublisher{entered: make(chan struct{}), release: make(chan struct{})}
			first := testRelay(t, gate)
			p := &publisher{}
			second := testRelay(t, p)
			first.cfg.ConcurrencyMode, second.cfg.ConcurrencyMode = mode, mode
			first.cfg.BatchSize = 1
			done := make(chan error, 1)
			go func() { _, err := first.batch(ctx, ctx, db); done <- err }()
			select {
			case <-gate.entered:
			case err := <-done:
				t.Fatal("exited before publish", err)
			case <-ctx.Done():
				close(gate.release)
				t.Fatal(ctx.Err())
			}
			release := sync.OnceFunc(func() {
				close(gate.release)
				must(t, <-done)
			})
			defer release()

			tx, err := db.Begin(ctx)
			must(t, err)
			defer tx.Rollback(ctx)
			_, err = tx.Exec(ctx, "SET LOCAL lock_timeout='200ms'")
			must(t, err)
			var free bool
			must(t, tx.QueryRow(ctx, "SELECT pg_try_advisory_xact_lock(hashtextextended($1,0))", first.table).Scan(&free))
			start := time.Now()
			tag, err := tx.Exec(ctx, "UPDATE appkit_outbox SET last_error=last_error WHERE id=1 AND claim_token IS NOT NULL")
			must(t, err)
			if !free || tag.RowsAffected() != 1 {
				t.Fatalf("advisory free=%v, competing update=%s", free, tag)
			}
			t.Logf("competing write completed in %s", time.Since(start))
			must(t, tx.Commit(ctx))

			if mode == "leader" {
				runBatch(t, second, db, 0)
			} else {
				runBatch(t, second, db, 1)
				if p.messages[0].PartitionKey != "b" {
					t.Fatal("bypassed unfinished predecessor")
				}
			}
			release()
			runBatch(t, second, db, 2-len(p.messages))
			if len(gate.messages) != 1 || gate.messages[0].PartitionKey != "a" || len(p.messages) != 2 {
				t.Fatal("missing or duplicate publication")
			}
		})
	}
}

type deduplicatingPublisher struct {
	db *pgxpool.Pool
	publisher
}

func (p *deduplicatingPublisher) Publish(ctx context.Context, m Message) error {
	// Model an idempotent consumer whose effect is keyed by durable identity.
	_, err := p.db.Exec(ctx, `INSERT INTO effects VALUES ($1,$2) ON CONFLICT DO NOTHING`, m.MessageID, m.Payload)
	if err != nil {
		return err
	}
	return p.publisher.Publish(ctx, m)
}

func expire(t *testing.T, db relayDB, c *claim) {
	t.Helper()
	tag, err := db.Exec(t.Context(), "UPDATE appkit_outbox SET lease_until=clock_timestamp()-interval '1 second' WHERE claim_token=$1", c.token)
	must(t, err)
	if tag.RowsAffected() != 1 {
		t.Fatal("claim not found")
	}
}

func TestCrashRecovery(t *testing.T) {
	for _, mode := range []string{"leader", "skip_locked"} {
		for _, crash := range []string{"before-send", "after-ack"} {
			t.Run(mode+"/"+crash, func(t *testing.T) {
				db := postgresDB(t)
				ctx := t.Context()
				_, err := db.Exec(ctx, "CREATE TABLE effects (message_id uuid PRIMARY KEY, payload bytea)")
				must(t, err)
				p := &deduplicatingPublisher{db: db}
				first, second := testRelay(t, p), testRelay(t, p)
				first.cfg.ConcurrencyMode, second.cfg.ConcurrencyMode = mode, mode
				event := Message{Topic: "events", MessageID: uuid.NewString(), PartitionKey: "a", Headers: map[string]string{"custom": "v"}, Payload: []byte("placed")}
				must(t, Insert(ctx, db, event))
				old, err := first.reserve(ctx, db)
				must(t, err)
				if old == nil || old.attempts != 1 || !reflect.DeepEqual(old.Message, event) {
					t.Fatalf("bad initial claim: %+v", old)
				}
				want := 1
				if crash == "after-ack" {
					must(t, p.Publish(ctx, old.Message))
					want++
				}
				// Neither crash path finalizes. Advance the database lease only.
				runBatch(t, second, db, 0)
				expire(t, db, old)
				stale := func() {
					t.Helper()
					for _, outcome := range []error{nil, errors.New("late failure")} {
						if err := first.finalize(ctx, db, old, outcome); !errors.Is(err, errLeaseLost) {
							t.Fatalf("stale completion: %v", err)
						}
					}
					if err := first.renew(ctx, db, old); !errors.Is(err, errLeaseLost) {
						t.Fatalf("stale renewal: %v", err)
					}
				}
				stale()
				current, err := second.reserve(ctx, db)
				must(t, err)
				if current == nil || old.token == current.token || current.attempts != 2 || !reflect.DeepEqual(event, current.Message) {
					t.Fatalf("bad replacement claim: %+v", current)
				}
				stale()
				must(t, second.renew(ctx, db, current))
				must(t, second.deliver(ctx, db, current))
				runBatch(t, first, db, 0)
				var effects int
				must(t, db.QueryRow(ctx, `SELECT count(*) FROM effects e JOIN appkit_outbox q USING (message_id)
					WHERE e.payload=q.payload AND published_at IS NOT NULL AND claim_token IS NULL AND lease_until IS NULL`).Scan(&effects))
				if effects != 1 || len(p.messages) != want {
					t.Fatalf("effects=%d publications=%d, want 1 and %d", effects, len(p.messages), want)
				}
			})
		}
	}
}

func TestRetryOrderingAndReplay(t *testing.T) {
	for _, mode := range []string{"leader", "skip_locked"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			head := Message{Topic: "events", PartitionKey: "a", MessageID: uuid.NewString()}
			next := Message{Topic: "events", PartitionKey: "a", MessageID: uuid.NewString()}
			// Upgrade a populated legacy table, including an unclaimed successor.
			db := postgresDB(t, head, next)
			p := &publisher{fail: true}
			r := testRelay(t, p)
			r.cfg.ConcurrencyMode = mode
			r.cfg.BatchSize = 1
			var start time.Time
			must(t, db.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&start))
			runBatch(t, r, db, 1)
			var delayed bool
			must(t, db.QueryRow(ctx, `SELECT attempts=1 AND last_error='broker unavailable'
				AND next_attempt_at >= $1::timestamptz + interval '500 milliseconds'
				AND dead_at IS NULL AND claim_token IS NULL AND lease_until IS NULL
				FROM appkit_outbox WHERE message_id=$2`, start, head.MessageID).Scan(&delayed))
			if !delayed {
				t.Fatal("retry did not record backoff and release the lease")
			}
			// Pin the backoff so the test cannot race the retry deadline.
			_, err := db.Exec(ctx, "UPDATE appkit_outbox SET next_attempt_at='infinity' WHERE message_id=$1", head.MessageID)
			must(t, err)
			runBatch(t, r, db, 0)
			_, err = db.Exec(ctx, "UPDATE appkit_outbox SET next_attempt_at=now() WHERE message_id=$1", head.MessageID)
			must(t, err)
			runBatch(t, r, db, 1)
			var parked bool
			must(t, db.QueryRow(ctx, `SELECT dead_at IS NOT NULL AND attempts=2 AND claim_token IS NULL
				FROM appkit_outbox WHERE message_id=$1`, head.MessageID).Scan(&parked))
			if !parked {
				t.Fatal("exhausted head was not parked")
			}
			later, err := r.reserve(ctx, db)
			must(t, err)
			if later == nil || later.MessageID != next.MessageID {
				t.Fatal("parked predecessor blocked its successor")
			}
			ok, err := Replay(ctx, db, head.MessageID)
			must(t, err)
			if !ok {
				t.Fatal("could not replay parked head")
			}
			// Replay must not race a live successor. After a crash the older
			// event takes precedence again, even over that expired reservation.
			runBatch(t, r, db, 0)
			expire(t, db, later)
			p.fail = false
			runBatch(t, r, db, 1)
			runBatch(t, r, db, 1)
			for i, id := range []string{head.MessageID, head.MessageID, head.MessageID, next.MessageID} {
				if p.messages[i].MessageID != id {
					t.Fatalf("publication %d = %s, want %s", i, p.messages[i].MessageID, id)
				}
			}
		})
	}
}

func TestWriterSequence(t *testing.T) {
	db := postgresDB(t)
	ctx := t.Context()
	tx, err := db.Begin(ctx)
	must(t, err)
	defer tx.Rollback(ctx)
	event := Message{Topic: "events", PartitionKey: "a"}
	must(t, Insert(ctx, tx, event))

	other, err := db.Begin(ctx)
	must(t, err)
	defer other.Rollback(ctx)
	_, err = other.Exec(ctx, "SET LOCAL lock_timeout='100ms'")
	must(t, err)
	must(t, Insert(ctx, other, Message{Topic: "events", PartitionKey: "b"}))
	var locked *pgconn.PgError
	if err := Insert(ctx, other, event); !errors.As(err, &locked) || locked.Code != "55P03" {
		t.Fatalf("concurrent insert bypassed uncommitted predecessor: %v", err)
	}
	must(t, tx.Commit(ctx))
	must(t, Insert(ctx, db, event))
	runBatch(t, testRelay(t, &publisher{}), db, 2)
}
