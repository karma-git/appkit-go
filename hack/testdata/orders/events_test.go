package orders

import (
	"context"
	"errors"
	"io"
	"sync/atomic"
	"testing"
	"time"

	"github.com/karma-git/appkit-go/appkit/kafka"
	"github.com/karma-git/appkit-go/appkit/messaging"
	"github.com/twmb/franz-go/pkg/kfake"
	"github.com/twmb/franz-go/pkg/kgo"
)

type failOnce struct {
	pub    messaging.Publisher
	failed atomic.Bool
}

func (p *failOnce) Publish(ctx context.Context, msg messaging.Message) error {
	if !p.failed.Swap(true) {
		return errors.New("DLQ unavailable")
	}
	return p.pub.Publish(ctx, msg)
}

func TestReplayAfterDLQFailure(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cluster := kfake.MustCluster(kfake.NumBrokers(1), kfake.SeedTopics(1, "orders", "orders.dlq"))
	t.Cleanup(cluster.Close)
	cfg := kafka.Config{Brokers: cluster.ListenAddrs(), ConsumerGroup: "billing"}
	wire, err := kgo.NewClient(kgo.SeedBrokers(cfg.Brokers...), kgo.ConsumeTopics("orders.dlq"))
	must(t, err)
	t.Cleanup(wire.Close)
	// Write a Watermill-compatible record independently of the AppKit encoder.
	must(t, wire.ProduceSync(ctx, &kgo.Record{
		Topic: "orders", Key: []byte("cart"), Value: []byte("placed"),
		Headers: []kgo.RecordHeader{{Key: "watermill_uuid", Value: []byte("A")}},
	}).FirstErr())
	pub, err := kafka.NewPublisher(cfg)
	must(t, err)
	t.Cleanup(func() { must(t, pub.Close()) })
	sub, err := kafka.NewSubscriber(cfg)
	must(t, err)
	// A repeated native write represents replay after an uncertain confirmation.
	for _, id := range []string{"B", "B", "C"} {
		must(t, pub.Publish(ctx, messaging.Message{
			Topic: "orders", MessageID: id, PartitionKey: "cart", Payload: []byte("placed"),
		}))
	}

	app := newApp(baseConfig(t), nil, io.Discard)
	app.RegisterReadiness("broker", pub.Ready)
	attempts := make(chan messaging.Message, 8)
	// One partition, one handler at a time. Use durable transactional receipts
	// instead of this in-memory set across restarts in a real service.
	receipts := make(map[string]bool)
	effects := 0
	apply := func(ctx context.Context, m messaging.Message) error {
		select {
		case attempts <- m:
		case <-ctx.Done():
			return ctx.Err()
		}
		if m.MessageID == "A" {
			return errors.New("invalid order")
		}
		if !receipts[m.MessageID] {
			receipts[m.MessageID] = true
			effects++
		}
		return nil
	}
	must(t, registerWorker(app, sub, &failOnce{pub: pub}, apply))
	stop, wait := serve(t, app)
	// The first DLQ failure must hold B behind A until parking succeeds.
	for _, want := range []string{"A", "A", "B", "B", "C"} {
		select {
		case m := <-attempts:
			if m.MessageID != want || m.PartitionKey != "cart" || string(m.Payload) != "placed" {
				t.Fatalf("want %s, got %+v", want, m)
			}
		case <-ctx.Done():
			t.Fatalf("waiting for %s: %v", want, ctx.Err())
		}
	}
	fetch := wire.PollRecords(ctx, 1)
	must(t, fetch.Err())
	parked := fetch.Records()[0]
	headers := make(map[string]string)
	for _, h := range parked.Headers {
		headers[h.Key] = string(h.Value)
	}
	if headers["watermill_uuid"] != "A" || headers["topic_poisoned"] != "orders" ||
		string(parked.Key) != "cart" || string(parked.Value) != "placed" {
		t.Fatalf("incorrect DLQ record: %+v", parked)
	}
	stop()
	must(t, wait())
	if effects != 2 || !receipts["B"] || !receipts["C"] {
		t.Fatalf("replayed effects: %d, receipts: %v", effects, receipts)
	}
}
