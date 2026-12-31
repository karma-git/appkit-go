package outbox

import (
	"context"
	"errors"
	"math/rand/v2"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"go.opentelemetry.io/otel/propagation"
)

const leaseDuration = 15 * time.Second

var errLeaseLost = errors.New("outbox: claim no longer owned")

type claim struct {
	Message
	id       int64
	token    string
	attempts int
	// A conservative local deadline measured from before the SQL call.
	// PostgreSQL alone decides whether the lease is valid.
	until time.Time
}

// Reserve only the next send. Queuing a batch behind a slow publisher would
// consume leases on work that has not even started.
func (r *Relay) batch(claims, work context.Context, db relayDB) (int, error) {
	for n := 0; n < r.cfg.BatchSize; n++ {
		if err := claims.Err(); err != nil {
			return n, err
		}
		c, err := r.reserve(claims, db)
		if err != nil || c == nil {
			return n, err
		}
		if err := claims.Err(); err != nil {
			// Stop raced the commit. Leave the unsent claim for recovery.
			return n, err
		}
		if err := r.deliver(work, db, c); err != nil {
			return n, err
		}
	}
	return r.cfg.BatchSize, nil
}

func (r *Relay) reserve(ctx context.Context, db relayDB) (*claim, error) {
	tx, err := db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	// A leader serializes reservation transactions and admits only one
	// outstanding send. Parallel relays exclude just the candidate's key.
	conflict := " AND coalesce(active.partition_key,'') = coalesce(q.partition_key,'')"
	if r.cfg.ConcurrencyMode == "leader" {
		var ok bool
		if err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock(hashtextextended($1,0))`, r.table).Scan(&ok); err != nil || !ok {
			return nil, err
		}
		conflict = ""
	}

	// Clear abandoned claims separately. A replayed predecessor can now be
	// the head of a key whose expired reservation belongs to a later row.
	_, err = tx.Exec(ctx, `UPDATE `+r.table+` SET claim_token=NULL, lease_until=NULL
		WHERE id IN (SELECT id FROM `+r.table+`
			WHERE lease_until <= statement_timestamp()
			ORDER BY lease_until LIMIT 100 FOR UPDATE SKIP LOCKED)`)
	if err != nil {
		return nil, err
	}

	c := &claim{token: uuid.NewString(), until: time.Now().Add(leaseDuration)}
	err = tx.QueryRow(ctx, `UPDATE `+r.table+`
		SET claim_token=$1, lease_until=clock_timestamp()+$2::interval, attempts=attempts+1
		WHERE id = (
			SELECT q.id FROM `+r.table+` q
			WHERE q.published_at IS NULL AND q.dead_at IS NULL
				AND q.claim_token IS NULL AND q.next_attempt_at <= statement_timestamp()
				AND NOT EXISTS (
					SELECT FROM `+r.table+` active WHERE active.claim_token IS NOT NULL`+conflict+`)
				AND NOT EXISTS (
					SELECT FROM `+r.table+` prev
					WHERE coalesce(prev.partition_key,'') = coalesce(q.partition_key,'')
						AND prev.id < q.id AND prev.published_at IS NULL AND prev.dead_at IS NULL)
			ORDER BY q.id LIMIT 1 FOR UPDATE OF q SKIP LOCKED)
		RETURNING id, message_id::text, topic, coalesce(partition_key,''), payload, headers, attempts`,
		c.token, leaseDuration).Scan(&c.id, &c.MessageID, &c.Topic, &c.PartitionKey, &c.Payload, &c.Headers, &c.attempts)
	if errors.Is(err, pgx.ErrNoRows) {
		c = nil
	} else if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return c, nil
}

// Each renewal or completion is a single implicit transaction. Check the
// database clock AFTER locking, even if a competing writer made us wait.
func (r *Relay) update(ctx context.Context, db relayDB, c *claim, set string, args ...any) error {
	ctx, cancel := context.WithDeadline(ctx, c.until)
	defer cancel()
	tag, err := db.Exec(ctx, `WITH owned AS (
			SELECT id, lease_until FROM `+r.table+`
			WHERE id=$1 AND claim_token=$2 FOR UPDATE)
		UPDATE `+r.table+` AS q SET `+set+`
		FROM owned WHERE q.id=owned.id AND q.claim_token=$2
			AND owned.lease_until > clock_timestamp()`, append([]any{c.id, c.token}, args...)...)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errLeaseLost
	}
	return nil
}

func (r *Relay) renew(ctx context.Context, db relayDB, c *claim) error {
	until := time.Now().Add(leaseDuration)
	if err := r.update(ctx, db, c, `lease_until=clock_timestamp()+$3::interval`, leaseDuration); err != nil {
		return err
	}
	c.until = until
	return nil
}

func (r *Relay) deliver(work context.Context, db relayDB, c *claim) error {
	if !time.Now().Before(c.until) {
		return errLeaseLost
	}
	ctx, cancel := context.WithTimeout(work, r.cfg.PublishTimeout)
	defer cancel()
	ctx = propagation.TraceContext{}.Extract(ctx, propagation.MapCarrier(c.Headers))
	// Only the relay loop touches the pool, including when a publisher
	// is still unwinding after the shutdown deadline.
	result := make(chan error, 1)
	go func() { result <- r.pub.Publish(ctx, c.Message) }()

	deadline, _ := ctx.Deadline()
	for {
		// Avoid racing the publish timeout with an unnecessary renewal.
		var renew <-chan time.Time
		if deadline.After(c.until.Add(-leaseDuration / 3)) {
			renew = time.After(time.Until(c.until) - 2*leaseDuration/3)
		}
		select {
		case err := <-result:
			return r.finalize(work, db, c, err)
		case <-ctx.Done():
			return r.finalize(work, db, c, ctx.Err())
		case <-renew:
			if err := r.renew(ctx, db, c); err != nil {
				return err
			}
		}
	}
}

func (r *Relay) finalize(ctx context.Context, db relayDB, c *claim, outcome error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	const release = `claim_token=NULL, lease_until=NULL, `
	if outcome == nil {
		if err := r.update(ctx, db, c, release+`published_at=clock_timestamp()`); err != nil {
			return err
		}
		r.metrics.published.Add(ctx, 1)
		return nil
	}

	delay := time.Second << min(c.attempts-1, 8)
	delay = delay/2 + rand.N(delay/2)
	park := c.attempts >= r.cfg.MaxAttempts
	if err := r.update(ctx, db, c, release+`last_error=$3,
		next_attempt_at=clock_timestamp()+$4::interval,
		dead_at=CASE WHEN $5 THEN clock_timestamp() END`, outcome.Error(), delay, park); err != nil {
		return err
	}
	r.metrics.failed.Add(ctx, 1)
	if park {
		r.metrics.parked.Add(ctx, 1)
	}
	return nil
}
