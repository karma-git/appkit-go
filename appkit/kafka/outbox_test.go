package kafka_test

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/karma-git/appkit-go/appkit/internal/testpostgres"
	"github.com/karma-git/appkit-go/appkit/kafka"
	"github.com/karma-git/appkit-go/appkit/outbox"
	"github.com/twmb/franz-go/pkg/kfake"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

// Keep the cross-adapter test here so even Outbox tests need no broker imports.
func TestOutboxReplayToKafka(t *testing.T) {
	db := testpostgres.Outbox(t, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	parent := trace.NewSpanContext(trace.SpanContextConfig{TraceID: trace.TraceID{1}, SpanID: trace.SpanID{2}})
	check(outbox.InsertProto(trace.ContextWithSpanContext(ctx, parent), db, "events", "order-1", wrapperspb.String("placed")))
	var id string
	check(db.QueryRow(ctx, "UPDATE appkit_outbox SET dead_at=now() RETURNING message_id::text").Scan(&id))
	ok, err := outbox.Replay(ctx, db, id)
	check(err)
	if !ok {
		t.Fatal("parked event was not replayed")
	}

	broker := kafka.Config{ConsumerGroup: "replay", Propagator: propagation.TraceContext{}}
	if addr := os.Getenv("APPKIT_TEST_KAFKA_ADDR"); addr != "" {
		broker.Brokers = []string{addr}
	} else {
		cluster := kfake.MustCluster(kfake.NumBrokers(1), kfake.SeedTopics(1, "events"))
		defer cluster.Close()
		broker.Brokers = cluster.ListenAddrs()
	}
	pub, err := kafka.NewPublisher(broker)
	check(err)
	defer pub.Close()
	sub, err := kafka.NewSubscriber(broker)
	check(err)
	defer sub.Close()
	stream, err := sub.Subscribe(ctx, "events")
	check(err)
	relay, err := outbox.NewRelay(db, pub, outbox.RelayConfig{
		Table: "appkit_outbox", ConcurrencyMode: "skip_locked", BatchSize: 1, MaxAttempts: 1,
		PollInterval: time.Second, PublishTimeout: 5 * time.Second,
	})
	check(err)
	check(relay.Start(ctx))
	defer relay.Stop(ctx)
	select {
	case d := <-stream:
		if d == nil || d.MessageID != id || d.PartitionKey != "order-1" || string(d.Payload) != "\x0a\x06placed" ||
			d.Headers["proto_type"] != "google.protobuf.StringValue" || trace.SpanContextFromContext(d.Context()).TraceID() != parent.TraceID() {
			t.Fatalf("replayed delivery lost identity, payload or trace: %+v", d)
		}
		d.Ack()
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	check(relay.Stop(ctx))
	var published bool
	check(db.QueryRow(ctx, "SELECT published_at IS NOT NULL FROM appkit_outbox WHERE message_id=$1", id).Scan(&published))
	if !published {
		t.Fatal("confirmed publication was not finalized")
	}
}
