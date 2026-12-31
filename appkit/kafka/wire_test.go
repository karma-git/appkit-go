package kafka

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/karma-git/appkit-go/appkit/messaging"
	"github.com/twmb/franz-go/pkg/kfake"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/kmsg"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
)

// Captured with the pre-migration Watermill adapter at 9c5fef6. Check the
// broker record independently of our decoder, including reserved headers.
func TestLegacyWire(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	parent := trace.NewSpanContext(trace.SpanContextConfig{
		TraceID: trace.TraceID{1}, SpanID: trace.SpanID{2}, TraceFlags: trace.FlagsSampled,
	})
	headers := map[string]string{
		"watermill_uuid": "id-A", "proto_type": "google.protobuf.StringValue", "custom": "v",
		"traceparent": "00-01000000000000000000000000000000-0200000000000000-01",
	}
	cluster := kfake.MustCluster(kfake.NumBrokers(1), kfake.SeedTopics(1, "orders"))
	defer cluster.Close()
	cfg := Config{Brokers: cluster.ListenAddrs(), TracerProvider: noop.NewTracerProvider(), Propagator: propagation.TraceContext{}}
	pub, err := NewPublisher(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pub.Close()
	msg := messaging.Message{
		Topic: "orders", MessageID: "id-A", PartitionKey: "key-A", Payload: []byte{10, 1, 65},
		Headers: map[string]string{
			"custom": "v", "proto_type": "google.protobuf.StringValue",
			"watermill_uuid": "spoofed", "kafka_partition_key": "spoofed", "traceparent": "stale",
		},
	}
	if err := pub.Publish(trace.ContextWithSpanContext(ctx, parent), msg); err != nil {
		t.Fatal(err)
	}
	reader, err := kgo.NewClient(kgo.SeedBrokers(cfg.Brokers...), kgo.ConsumeTopics("orders"))
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	fetch := reader.PollRecords(ctx, 1)
	if err := fetch.Err(); err != nil {
		t.Fatal(err)
	}
	rec := fetch.Records()[0]
	got := make(map[string]string)
	for _, h := range rec.Headers {
		got[h.Key] = string(h.Value)
	}
	if rec.Topic != "orders" || string(rec.Key) != "key-A" || !bytes.Equal(rec.Value, []byte{10, 1, 65}) ||
		len(rec.Headers) != len(headers) || !maps.Equal(got, headers) {
		t.Fatalf("wire mismatch: %+v, headers %v", rec, got)
	}
	d := recordToMessage(ctx, rec, cfg.Propagator)
	if d.MessageID != msg.MessageID || d.PartitionKey != msg.PartitionKey ||
		!trace.SpanContextFromContext(d.Context()).Equal(parent.WithRemote(true)) ||
		d.Headers["custom"] != "v" || msg.Headers["traceparent"] != "stale" {
		t.Fatal("lost identity or trace, or mutated caller headers")
	}
}

func TestPublisherRequiresConfirmation(t *testing.T) {
	f := seedDelivery(t, "")
	if p, err := NewPublisher(f.cfg, kgo.DisableIdempotentWrite(), kgo.RequiredAcks(kgo.NoAck())); err == nil {
		_ = p.Close()
		t.Fatal("accepted unconfirmed writes")
	}
	p, err := NewPublisher(f.cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	entered, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	f.cluster.ControlKey(int16(kmsg.Produce), func(kmsg.Request) (kmsg.Response, error, bool) {
		close(entered)
		<-release
		return nil, nil, false
	})
	ctx, cancel := context.WithCancel(f.ctx)
	defer cancel()
	result := make(chan error, 1)
	go func() {
		result <- p.Publish(ctx, messaging.Message{Topic: deliveryTopic, MessageID: "id", PartitionKey: "key", Payload: []byte("value")})
	}()
	select {
	case <-entered:
	case err := <-result:
		t.Fatalf("returned before produce: %v", err)
	case <-f.ctx.Done():
		t.Fatal(f.ctx.Err())
	}
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("unconfirmed publish returned %v", err)
		}
	case <-f.ctx.Done():
		t.Fatal("publish ignored cancellation")
	}
}

func TestKafkaProviderSelection(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	if os.Getenv("APPKIT_KAFKA_OTEL_CHILD") != "1" {
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestKafkaProviderSelection$")
		cmd.Env = append(os.Environ(), "APPKIT_KAFKA_OTEL_CHILD=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("provider selection: %v\n%s", err, out)
		}
		return
	}
	host, explicit := tracetest.NewSpanRecorder(), tracetest.NewSpanRecorder()
	globalTP := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(host))
	localTP := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(explicit))
	defer globalTP.Shutdown(context.Background())
	defer localTP.Shutdown(context.Background())
	otel.SetTracerProvider(globalTP)
	otel.SetTextMapPropagator(propagation.TraceContext{})
	for _, tt := range []struct {
		name string
		cfg  Config
		want *tracetest.SpanRecorder
	}{
		{"global", Config{}, host},
		{"explicit", Config{TracerProvider: localTP, Propagator: propagation.TraceContext{}}, explicit},
		{"disabled", Config{TracerProvider: noop.NewTracerProvider(), Propagator: propagation.NewCompositeTextMapPropagator()}, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cluster := kfake.MustCluster(kfake.NumBrokers(1), kfake.SeedTopics(1, deliveryTopic))
			defer cluster.Close()
			cfg := tt.cfg
			cfg.Brokers, cfg.ConsumerGroup = cluster.ListenAddrs(), deliveryGroup
			pub, err := NewPublisher(cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer pub.Close()
			sub, err := NewSubscriber(cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer sub.Close()
			if err := pub.Publish(ctx, messaging.Message{Topic: deliveryTopic, MessageID: "id", Payload: []byte("A")}); err != nil {
				t.Fatal(err)
			}
			stream, err := sub.Subscribe(ctx, deliveryTopic)
			if err != nil {
				t.Fatal(err)
			}
			select {
			case d := <-stream:
				if d == nil || (d.Headers["traceparent"] != "") != (tt.want != nil) {
					t.Fatal("unexpected propagation")
				}
				d.Ack()
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if err := sub.Close(); err != nil {
				t.Fatal(err)
			}
			for _, recorder := range []*tracetest.SpanRecorder{host, explicit} {
				spans := recorder.Ended()
				if recorder != tt.want {
					if len(spans) != 0 {
						t.Fatal("unexpected provider used")
					}
					continue
				}
				if len(spans) != 2 || spans[0].SpanKind() != trace.SpanKindProducer || spans[1].SpanKind() != trace.SpanKindConsumer ||
					!spans[1].Parent().Equal(spans[0].SpanContext().WithRemote(true)) {
					t.Fatalf("unexpected producer/consumer spans: %v", spans)
				}
				recorder.Reset()
			}
		})
	}
}
