package outbox

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/karma-git/appkit-go/appkit/config"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

type publisher struct {
	fail     bool
	messages []Message
}

func (p *publisher) Publish(_ context.Context, m Message) error {
	p.messages = append(p.messages, m)
	if p.fail {
		return errors.New("broker unavailable")
	}
	return nil
}

type gatePublisher struct {
	publisher
	entered, release chan struct{}
}

func (p *gatePublisher) Publish(ctx context.Context, m Message) error {
	if len(p.messages) == 0 {
		close(p.entered)
		<-p.release
	}
	return p.publisher.Publish(ctx, m)
}

func TestInvalidIdentifier(t *testing.T) {
	for _, name := range []string{"", "x.y", "x;drop", strings.Repeat("x", 64)} {
		if _, err := tableName([]InsertOption{WithTable(name)}); err == nil {
			t.Fatal(name)
		}
	}
}

func TestPostgres(t *testing.T) {
	db := postgresDB(t)
	ctx := trace.ContextWithSpanContext(t.Context(), trace.NewSpanContext(trace.SpanContextConfig{TraceID: trace.TraceID{1}, SpanID: trace.SpanID{2}}))
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	p := &publisher{}
	cfg := LoadConfig(config.NewLoaderWithLookup(func(string) (string, bool) { return "", false }))
	cfg.MaxAttempts = 2
	cfg.Retention = time.Hour
	r, err := NewRelay(db, p, cfg)
	check(err)
	batch := func(want int) {
		n, err := r.batch(ctx, ctx, db)
		check(err)
		if n != want {
			t.Fatalf("processed %d, want %d", n, want)
		}
	}
	tx, err := db.Begin(ctx)
	check(err)
	check(InsertProto(ctx, tx, "events", "order-1", wrapperspb.String("placed")))
	check(tx.Rollback(ctx))
	batch(0)
	first := &gatePublisher{entered: make(chan struct{}), release: make(chan struct{})}
	leader, err := NewRelay(db, first, cfg)
	check(err)
	for _, key := range []string{"first", "second"} {
		check(Insert(ctx, db, Message{Topic: "events", PartitionKey: key}))
	}
	result := make(chan error, 1)
	go func() { _, err := leader.batch(ctx, ctx, db); result <- err }()
	select {
	case <-first.entered:
	case err := <-result:
		t.Fatal("batch exited before publishing", err)
	case <-time.After(5 * time.Second):
		close(first.release)
		t.Fatal("leader did not publish")
	}
	n, err := r.batch(ctx, ctx, db)
	close(first.release)
	check(<-result)
	check(err)
	if n != 0 || len(first.messages) != 2 || first.messages[0].PartitionKey != "first" || first.messages[1].PartitionKey != "second" {
		t.Fatal("leaders double-claimed or reordered batch")
	}
	// PostgreSQL channels span schemas. Verify the notification came from
	// our writer, even when the Kafka and orders suites run concurrently.
	listener, err := db.Acquire(ctx)
	check(err)
	defer listener.Release()
	_, err = listener.Exec(ctx, "LISTEN appkit_outbox")
	check(err)
	writer, err := db.Begin(ctx)
	check(err)
	defer writer.Rollback(ctx)
	pid := writer.Conn().PgConn().PID()
	check(InsertProto(ctx, writer, "events", "order-1", wrapperspb.String("placed")))
	check(writer.Commit(ctx))
	wait, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	for {
		n, err := listener.Conn().WaitForNotification(wait)
		check(err)
		if n.PID == pid && n.Channel == defaultTable {
			break
		}
	}
	p.fail = true
	batch(1)
	batch(0)
	id := p.messages[0].MessageID
	_, err = db.Exec(ctx, `UPDATE appkit_outbox SET next_attempt_at=now() WHERE message_id=$1`, id)
	check(err)
	batch(1)
	batch(0)
	results := make(chan bool, 2)
	for range 2 {
		go func() {
			ok, err := Replay(ctx, db, id)
			if err != nil {
				t.Error(err)
			}
			results <- ok
		}()
	}
	if (<-results) == (<-results) {
		t.Fatal("expected exactly one successful replay")
	}
	batch(1)
	_, err = db.Exec(ctx, `UPDATE appkit_outbox SET next_attempt_at=now() WHERE message_id=$1`, id)
	check(err)
	batch(1)
	tag, err := db.Exec(ctx, `UPDATE appkit_outbox SET attempts=0,next_attempt_at=now(),dead_at=NULL WHERE message_id=$1 AND dead_at IS NOT NULL AND published_at IS NULL`, id)
	check(err)
	if tag.RowsAffected() != 1 {
		t.Fatal("SQL replay failed")
	}
	p.fail = false
	batch(1)
	if len(p.messages) != 5 {
		t.Fatalf("publish attempts = %d, want 5", len(p.messages))
	}
	for _, msg := range p.messages {
		if msg.MessageID != id || msg.Topic != "events" || msg.Headers["proto_type"] != "google.protobuf.StringValue" || msg.PartitionKey != "order-1" || msg.Headers["traceparent"] == "" || !bytes.Equal(msg.Payload, p.messages[0].Payload) {
			t.Fatal("lost event identity, payload or metadata on retry or replay")
		}
	}
	ok, err := Replay(ctx, db, id)
	check(err)
	if ok {
		t.Fatal("replayed published row")
	}
	check(r.sample(ctx, db))
	_, err = db.Exec(ctx, `UPDATE appkit_outbox SET published_at=now()-interval '2 hours'`)
	check(err)
	check(r.Start(ctx))
	defer r.Stop(ctx)
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		var count int
		check(db.QueryRow(ctx, `SELECT count(*) FROM appkit_outbox`).Scan(&count))
		if count == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("published row not pruned")
}
