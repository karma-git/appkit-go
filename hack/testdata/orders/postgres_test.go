package orders

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"net/url"
	"os"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/karma-git/appkit-go/appkit/messaging"
	"github.com/karma-git/appkit-go/appkit/outbox"
	"github.com/karma-git/appkit-go/appkit/postgres"
)

type gatedPublisher struct {
	sent    chan messaging.Message
	confirm chan struct{}
}

func (p gatedPublisher) Publish(ctx context.Context, m messaging.Message) error {
	select {
	case p.sent <- m:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case <-p.confirm:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestOutboxUpgrade(t *testing.T) {
	dsn := os.Getenv("APPKIT_TEST_DSN")
	if os.Getenv("APPKIT_STORAGE_INTEGRATION") == "" {
		t.Skip("set APPKIT_STORAGE_INTEGRATION and APPKIT_TEST_DSN for a disposable database with CREATE SCHEMA")
	}
	if dsn == "" {
		t.Fatal("APPKIT_TEST_DSN is required")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	// Isolate all three connections (migration, service and observer) from
	// any real Outbox tables, including the default schema.
	name := "orders_" + strings.ToLower(rand.Text())
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		u, err := url.Parse(dsn)
		must(t, err)
		query := u.Query()
		query.Set("search_path", name)
		u.RawQuery = query.Encode()
		dsn = u.String()
	} else {
		dsn += " search_path=" + name
	}
	conn, err := pgx.Connect(ctx, dsn)
	must(t, err)
	t.Cleanup(func() { conn.Close(context.Background()) })
	_, err = conn.Exec(ctx, "CREATE SCHEMA "+name)
	must(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err := conn.Exec(ctx, "DROP SCHEMA "+name+" CASCADE")
		must(t, err)
	})
	legacy, err := os.ReadFile("legacy.sql")
	must(t, err)
	_, err = conn.Exec(ctx, string(legacy))
	must(t, err)
	var id string
	must(t, conn.QueryRow(ctx, `INSERT INTO appkit_outbox
		(message_id,topic,partition_key,payload,attempts,dead_at)
		VALUES(gen_random_uuid(),'orders','cart','placed',3,now()) RETURNING message_id::text`).Scan(&id))

	// The distributed SQL is standalone. Let Goose own the transaction.
	const migration = "001_lease_claims.sql"
	sql, err := os.ReadFile(migration)
	must(t, err)
	_, ddl, ok := strings.Cut(string(sql), "BEGIN;")
	if !ok || !strings.HasSuffix(strings.TrimSpace(ddl), "COMMIT;") {
		t.Fatal("review the migration transaction wrapper")
	}
	up := "-- +goose Up\n" + strings.TrimSuffix(strings.TrimSpace(ddl), "COMMIT;")
	cfg := postgres.Config{DSN: dsn}
	// A failed transactional upgrade must leave the legacy schema usable
	// and the same migration pending for the corrected deployment.
	broken := postgres.NewMigratorWithConfig(cfg, fstest.MapFS{
		migration: {Data: []byte(up + "\nSELECT 1/0;")},
	})
	var division *pgconn.PgError
	if err := broken.Up(ctx); !errors.As(err, &division) || division.Code != "22012" {
		t.Fatalf("expected injected division by zero, got %v", err)
	}
	var rolledBack bool
	must(t, conn.QueryRow(ctx, "SELECT to_regclass('appkit_outbox_claimed_key') IS NULL").Scan(&rolledBack))
	if !rolledBack {
		t.Fatal("failed upgrade left a claim index")
	}
	var stdout bytes.Buffer
	app := newApp(baseConfig(t), nil, &stdout)
	app.RegisterMigrator(postgres.NewMigratorWithConfig(cfg, fstest.MapFS{migration: {Data: []byte(up)}}))
	db := postgres.NewClient(cfg)
	pub := gatedPublisher{make(chan messaging.Message), make(chan struct{})}
	must(t, registerRelay(app, db, pub, outbox.RelayConfig{
		Table: "appkit_outbox", ConcurrencyMode: "leader", BatchSize: 1, MaxAttempts: 3,
		PollInterval: time.Second, PublishTimeout: 5 * time.Second,
	}))
	for _, action := range []string{"status", "up", "up", "status"} {
		must(t, app.RunCLI(ctx, []string{"migrate", action}))
	}
	if strings.Join(strings.Fields(stdout.String()), " ") != "=== postgres === pending 1 "+migration+" === postgres === applied 1 "+migration || db.Pool() != nil {
		t.Fatalf("unexpected CLI output or service pool started: %q", stdout.String())
	}
	var preserved bool
	must(t, conn.QueryRow(ctx, `SELECT attempts=3 AND dead_at IS NOT NULL AND claim_token IS NULL
		AND lease_until IS NULL FROM appkit_outbox WHERE message_id=$1`, id).Scan(&preserved))
	if !preserved {
		t.Fatal("migration lost legacy parking state")
	}
	replayed, err := outbox.Replay(ctx, conn, id)
	must(t, err)
	if !replayed {
		t.Fatal("parked event could not be replayed")
	}
	stop, wait := serve(t, app)
	select {
	case m := <-pub.sent:
		if m.MessageID != id || m.PartitionKey != "cart" || string(m.Payload) != "placed" {
			t.Fatalf("replayed message changed: %+v", m)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	var claimed bool
	must(t, conn.QueryRow(ctx, `SELECT attempts=1 AND claim_token IS NOT NULL AND lease_until>clock_timestamp()
		AND published_at IS NULL FROM appkit_outbox WHERE message_id=$1`, id).Scan(&claimed))
	if !claimed {
		t.Fatal("missing committed lease during publication")
	}
	stop()
	close(pub.confirm)
	must(t, wait())
	var finalized bool
	must(t, conn.QueryRow(ctx, `SELECT published_at IS NOT NULL AND claim_token IS NULL AND lease_until IS NULL
		FROM appkit_outbox WHERE message_id=$1`, id).Scan(&finalized))
	if !finalized || db.Pool() != nil {
		t.Fatal("expected finalized replay and stopped pool")
	}
}
