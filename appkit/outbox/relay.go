package outbox

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/karma-git/appkit-go/appkit/config"
	"github.com/karma-git/appkit-go/appkit/messaging"
	"go.opentelemetry.io/otel/metric"
)

type RelayConfig struct {
	Listen                                  bool
	Table, ConcurrencyMode                  string
	BatchSize, MaxAttempts                  int
	PollInterval, PublishTimeout, Retention time.Duration
	MeterProvider                           metric.MeterProvider
}

func LoadConfig(l *config.Loader) RelayConfig {
	return RelayConfig{
		Listen:          l.Bool("OUTBOX_LISTEN", false),
		Table:           l.String("OUTBOX_TABLE", defaultTable),
		ConcurrencyMode: l.String("OUTBOX_CONCURRENCY_MODE", "leader"),
		BatchSize:       l.Int("OUTBOX_BATCH_SIZE", 100),
		MaxAttempts:     l.Int("OUTBOX_MAX_ATTEMPTS", 10),
		PollInterval:    l.Duration("OUTBOX_POLL_INTERVAL", 250*time.Millisecond),
		PublishTimeout:  l.Duration("OUTBOX_PUBLISH_TIMEOUT", 5*time.Second),
		Retention:       l.Duration("OUTBOX_RETENTION", 72*time.Hour),
	}
}

type relayDB interface {
	Begin(context.Context) (pgx.Tx, error)
	QueryRow(context.Context, string, ...any) pgx.Row
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
	Config() *pgxpool.Config
}

type Relay struct {
	metrics relayMetrics
	pool    func() relayDB
	pub     messaging.Publisher
	cfg     RelayConfig
	table   string

	mu          sync.Mutex
	stopped     bool
	claims      context.Context
	terminalErr error
	cancel      context.CancelFunc
	abort       context.CancelFunc
	done        chan struct{}
}

func NewRelay(pool *pgxpool.Pool, pub messaging.Publisher, cfg RelayConfig) (*Relay, error) {
	if pool == nil {
		return nil, errors.New("outbox: missing pool")
	}
	return NewDeferredRelay(func() *pgxpool.Pool { return pool }, pub, cfg)
}

// NewDeferredRelay resolves the pool after the postgres component starts.
func NewDeferredRelay(pool func() *pgxpool.Pool, pub messaging.Publisher, cfg RelayConfig) (*Relay, error) {
	table, err := tableName([]InsertOption{WithTable(cfg.Table)})
	if err != nil {
		return nil, err
	}
	if pool == nil || pub == nil || cfg.BatchSize < 1 || cfg.MaxAttempts < 1 || cfg.PollInterval <= 0 || cfg.PublishTimeout <= 0 || cfg.Retention < 0 || (cfg.ConcurrencyMode != "leader" && cfg.ConcurrencyMode != "skip_locked") {
		return nil, errors.New("invalid outbox relay configuration")
	}
	resolve := func() relayDB {
		if db := pool(); db != nil {
			return db
		}
		return nil
	}
	return &Relay{metrics: newMetrics(cfg.MeterProvider), pool: resolve, pub: pub, cfg: cfg, table: table, done: make(chan struct{})}, nil
}
func (*Relay) Name() string { return "outbox" }

// Start runs a single loop. A failed pool lookup leaves the relay retryable.
func (r *Relay) Start(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.claims != nil || r.stopped {
		return errors.New("outbox: relay already started or stopped")
	}
	db := r.pool()
	if db == nil {
		return errors.New("outbox: postgres not started")
	}
	r.claims, r.cancel = context.WithCancel(ctx)
	work, abort := context.WithCancel(context.WithoutCancel(ctx))
	r.abort = abort
	go r.run(r.claims, work, db)
	return nil
}

// Stop closes admission even if it races the first Start. All callers join
// the same loop until their deadline. An expired budget aborts in-flight
// work. A later Stop can join any outstanding driver cleanup.
func (r *Relay) Stop(ctx context.Context) error {
	r.mu.Lock()
	if r.stopped {
		defer r.mu.Unlock()
		return r.terminalErr
	}
	if r.claims == nil {
		r.stopped = true
		close(r.done)
		r.mu.Unlock()
		return nil
	}
	r.cancel()
	r.mu.Unlock()
	select {
	case <-r.done:
		return r.terminalErr
	case <-ctx.Done():
		r.abort()
		return ctx.Err()
	}
}

func (r *Relay) Ready(context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.claims == nil {
		return errors.New("outbox not started")
	}
	if r.terminalErr != nil {
		return r.terminalErr
	}
	if r.claims.Err() != nil {
		return errors.New("outbox stopping or stopped")
	}
	return nil
}

func (r *Relay) run(ctx, work context.Context, db relayDB) {
	defer func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		// Publish the terminal result before signaling completion. Transient
		// polling errors are retried and do not terminate the relay.
		if ctx.Err() == nil {
			r.terminalErr = errors.New("outbox: relay exited unexpectedly")
		}
		r.cancel()
		r.abort()
		r.stopped = true
		close(r.done)
	}()
	wake := make(chan struct{}, 1)
	if r.cfg.Listen {
		listenerDone := make(chan struct{})
		listenerCtx, cancel := context.WithCancel(ctx)
		go func() { defer close(listenerDone); r.listen(listenerCtx, db, wake) }()
		defer func() { cancel(); <-listenerDone }()
	}
	nextPrune := time.Now()
	var nextSample time.Time
	for ctx.Err() == nil {
		if !time.Now().Before(nextSample) {
			if err := r.sample(ctx, db); err != nil {
				slog.ErrorContext(ctx, "outbox metrics", "error", err)
			}
			nextSample = time.Now().Add(10 * time.Second)
		}
		if ctx.Err() == nil && r.cfg.Retention > 0 && !time.Now().Before(nextPrune) {
			_, err := db.Exec(ctx, `DELETE FROM `+r.table+` WHERE id IN (SELECT id FROM `+r.table+` WHERE published_at < now()-$1::interval ORDER BY published_at LIMIT 1000)`, r.cfg.Retention)
			if err != nil {
				slog.ErrorContext(ctx, "outbox prune", "error", err)
			}
			nextPrune = time.Now().Add(10 * time.Minute)
		}
		n, err := r.batch(ctx, work, db)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			slog.ErrorContext(ctx, "outbox batch", "error", err)
		} else if n == r.cfg.BatchSize {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(r.cfg.PollInterval):
		case <-wake:
		}
	}
}

// LISTEN requires a dedicated session; never keep a pooled application
// connection checked out between batches. Polling remains authoritative.
func (r *Relay) listen(ctx context.Context, db relayDB, wake chan<- struct{}) {
	for ctx.Err() == nil {
		err := r.listenSession(ctx, db.Config(), wake)
		if ctx.Err() != nil {
			return
		}
		slog.WarnContext(ctx, "outbox listener disconnected; polling remains active", "error", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
}

// Pool.Config returns a fresh copy for each attempt. Run the pool's auth
// hook on that copy so short-lived credentials never persist across sessions.
func (r *Relay) listenSession(ctx context.Context, cfg *pgxpool.Config, wake chan<- struct{}) error {
	if cfg.BeforeConnect != nil {
		if err := cfg.BeforeConnect(ctx, cfg.ConnConfig); err != nil {
			return err
		}
	}
	conn, err := pgx.ConnectConfig(ctx, cfg.ConnConfig)
	if err != nil {
		return err
	}
	// Closing the owned session drops all subscriptions before we retry.
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		_ = conn.Close(closeCtx)
	}()
	if _, err := conn.Exec(ctx, "LISTEN "+r.table); err != nil {
		return err
	}
	for {
		if _, err := conn.WaitForNotification(ctx); err != nil {
			return err
		}
		select {
		case wake <- struct{}{}:
		default:
		}
	}
}
