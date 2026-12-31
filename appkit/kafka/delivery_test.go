package kafka

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/karma-git/appkit-go/appkit/messaging"
	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kfake"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/kmsg"
)

const deliveryTopic = "events"
const deliveryGroup = "delivery"

type deliveryFixture struct {
	t       *testing.T
	ctx     context.Context
	cluster *kfake.Cluster
	cfg     Config
}

func seedDelivery(t *testing.T, partitions ...string) *deliveryFixture {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	t.Cleanup(cancel)
	cluster, err := kfake.NewCluster(kfake.NumBrokers(1))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cluster.Close)
	if err := cluster.CreateTopic(deliveryTopic, int32(len(partitions)), map[string]string{"cleanup.policy": "compact"}); err != nil {
		t.Fatal(err)
	}
	cfg := Config{Brokers: cluster.ListenAddrs(), ConsumerGroup: deliveryGroup}
	client, err := kgo.NewClient(kgo.SeedBrokers(cfg.Brokers...), kgo.RecordPartitioner(kgo.ManualPartitioner()))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	var records []*kgo.Record
	for p, values := range partitions {
		for _, v := range values {
			records = append(records, &kgo.Record{
				Topic: deliveryTopic, Partition: int32(p),
				Value: []byte(string(v)), Key: []byte("key-" + string(v)),
				Headers: []kgo.RecordHeader{{Key: MetadataKeyMessageUUID, Value: []byte("id-" + string(v))}},
			})
		}
	}
	for _, record := range records {
		if err := client.ProduceSync(ctx, record).FirstErr(); err != nil {
			t.Fatal(err)
		}
	}
	return &deliveryFixture{t, ctx, cluster, cfg}
}

func (f *deliveryFixture) subscribe() (*FranzSubscriber, <-chan *Delivery) {
	f.t.Helper()
	sub, err := NewSubscriber(f.cfg)
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { _ = sub.Close() })
	ch, err := sub.Subscribe(f.ctx, deliveryTopic)
	if err != nil {
		f.t.Fatal(err)
	}
	return sub, ch
}

func (f *deliveryFixture) next(ch <-chan *Delivery) *Delivery {
	f.t.Helper()
	select {
	case m := <-ch:
		if m == nil {
			f.t.Fatal("subscription closed")
		}
		if m.MessageID != "id-"+string(m.Payload) || m.PartitionKey != "key-"+string(m.Payload) {
			f.t.Fatalf("lost identity for %s", m.Payload)
		}
		return m
	case <-f.ctx.Done():
		f.t.Fatal(f.ctx.Err())
	}
	return nil
}

func (f *deliveryFixture) offset(p int32) int64 {
	if c, ok := f.cluster.GroupInfo(deliveryGroup).Commits[deliveryTopic][p]; ok {
		return c.Offset
	}
	return -1
}

func TestNackRestart(t *testing.T) {
	f := seedDelivery(t, "ABC")
	sub, ch := f.subscribe()
	a := f.next(ch)
	if string(a.Payload) != "A" {
		t.Fatalf("first = %s", a.Payload)
	}
	a.Nack()
	a.Ack() // A conflicting late completion cannot override the Nack.
	next := f.next(ch)
	if string(next.Payload) == "B" {
		next.Ack()
		// The old subscriber synchronously commits B before delivering C.
		if c := f.next(ch); string(c.Payload) != "C" {
			t.Fatalf("barrier = %s", c.Payload)
		}
		t.Error("advanced to B before resolving A")
	} else if string(next.Payload) != "A" {
		t.Fatalf("retry = %s", next.Payload)
	}
	if err := sub.Close(); err != nil {
		t.Fatal(err)
	}
	if offset := f.offset(0); offset > 0 {
		t.Errorf("committed %d past unresolved A", offset)
	}
	_, restart := f.subscribe()
	if got := f.next(restart); string(got.Payload) != "A" {
		t.Errorf("restart delivered %s, want A", got.Payload)
	}
}

func TestPartitionProgressAndCancellation(t *testing.T) {
	f := seedDelivery(t, "AB", "XY")
	sub, ch := f.subscribe()
	first, other := f.next(ch), f.next(ch)
	if string(first.Payload) == "X" {
		first, other = other, first
	}
	if string(first.Payload) != "A" || string(other.Payload) != "X" {
		t.Fatal("expected one delivery per partition")
	}
	first.Nack()
	other.Ack()
	retry, progress := f.next(ch), f.next(ch)
	if string(retry.Payload) == "Y" {
		retry, progress = progress, retry
	}
	if string(retry.Payload) != "A" || string(progress.Payload) != "Y" || f.offset(0) > 0 || f.offset(1) != 1 {
		t.Fatal("partitions advanced incorrectly")
	}
	_ = sub.Close()
	retry.Ack()
	progress.Ack()
	_, restart := f.subscribe()
	a, b := f.next(restart), f.next(restart)
	if got := string(a.Payload) + string(b.Payload); got != "AY" && got != "YA" {
		t.Fatalf("restart = %s", got)
	}
}

func TestReassignmentDuringRetry(t *testing.T) {
	f := seedDelivery(t, "AB", "XY")
	_, ch := f.subscribe()
	f.next(ch).Nack()
	f.next(ch).Nack()
	a, b := f.next(ch), f.next(ch)
	_, second := f.subscribe()
	moved := f.next(second)
	if moved.MessageID != a.MessageID {
		a, b = b, a
	}
	if moved.MessageID != a.MessageID {
		t.Fatalf("reassigned record = %s", moved.Payload)
	}
	select {
	case <-a.Context().Done():
	case <-f.ctx.Done():
		t.Fatal("revoked delivery still live")
	}
	a.Ack()
	b.Ack()
	// The retained partition's commit is a barrier for the old member.
	next := f.next(ch)
	if string(next.Payload) != "B" && string(next.Payload) != "Y" {
		t.Fatalf("retained partition = %s", next.Payload)
	}
	var p int32
	if string(moved.Payload) == "X" {
		p = 1
	}
	if offset := f.offset(p); offset > 0 {
		t.Fatalf("late Ack committed %d", offset)
	}
	moved.Nack()
	if retry := f.next(second); retry.MessageID != moved.MessageID {
		t.Fatal("new owner skipped unresolved work")
	}
}

func TestCommitFailureRestart(t *testing.T) {
	f := seedDelivery(t, "AB")
	failed := make(chan int64, 2)
	f.cluster.ControlKey(int16(kmsg.OffsetCommit), func(req kmsg.Request) (kmsg.Response, error, bool) {
		f.cluster.KeepControl()
		topic := req.(*kmsg.OffsetCommitRequest).Topics[0]
		select {
		case failed <- topic.Partitions[0].Offset:
		default:
		}
		resp := req.ResponseKind().(*kmsg.OffsetCommitResponse)
		resp.Topics = []kmsg.OffsetCommitResponseTopic{{
			Topic: topic.Topic, TopicID: topic.TopicID,
			Partitions: []kmsg.OffsetCommitResponseTopicPartition{{Partition: 0, ErrorCode: kerr.GroupAuthorizationFailed.Code}},
		}}
		return resp, nil, true
	})
	sub, ch := f.subscribe()
	f.next(ch).Ack()
	for range 2 {
		select {
		case offset := <-failed:
			if offset != 1 {
				t.Fatalf("attempted offset %d", offset)
			}
		case <-ch:
			t.Fatal("advanced after failed commit")
		case <-f.ctx.Done():
			t.Fatal("missing commit attempt")
		}
	}
	_ = sub.Close()
	if f.offset(0) > 0 {
		t.Fatal("failed commit advanced offset")
	}
	_, restart := f.subscribe()
	if got := f.next(restart); string(got.Payload) != "A" {
		t.Fatal("failed commit skipped A")
	}
}

type testDLQ struct {
	err    error
	writes atomic.Int32
}

func (d *testDLQ) Publish(ctx context.Context, m messaging.Message) error {
	if m.Topic != "dlq" || m.MessageID != "id-A" || m.PartitionKey != "key-A" || string(m.Payload) != "A" ||
		m.Headers["reason_poisoned"] != "handler failure" || m.Headers["topic_poisoned"] != deliveryTopic ||
		m.Headers["handler_poisoned"] != "test" || m.Headers["subscriber_poisoned"] != "kafka.FranzSubscriber" {
		return errors.New("wrong DLQ identity or headers")
	}
	d.writes.Add(1)
	// The publication carries no means of acknowledging the source delivery.
	return d.err
}

func TestWorkerDelivery(t *testing.T) {
	for _, cfg := range []WorkerConfig{{PoisonQueueTopic: "dlq"}, {PoisonQueuePublisher: &testDLQ{}}, {PoisonQueueTopic: " ", PoisonQueuePublisher: &testDLQ{}}} {
		if _, err := NewWorker(cfg); err == nil {
			t.Fatal("accepted incomplete DLQ")
		}
	}
	for _, mode := range []string{"absent", "failed", "ambiguous", "confirmed"} {
		t.Run(mode, func(t *testing.T) {
			f := seedDelivery(t, "AB")
			sub, err := NewSubscriber(f.cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer sub.Close()
			dlq := &testDLQ{}
			cfg := WorkerConfig{MaxRetries: 1, InitialRetryInterval: time.Millisecond}
			if mode != "absent" {
				cfg.PoisonQueuePublisher = dlq
				cfg.PoisonQueueTopic = "dlq"
			}
			switch mode {
			case "failed":
				dlq.err = errors.New("rejected")
			case "ambiguous":
				dlq.err = context.DeadlineExceeded
			}
			worker, err := NewWorker(cfg)
			if err != nil {
				t.Fatal(err)
			}
			attempts := make(chan string, 3)
			hold := make(chan struct{})
			var count atomic.Int32
			err = worker.AddConsumerHandler("test", deliveryTopic, sub, func(ctx context.Context, m messaging.Message) error {
				select {
				case attempts <- m.MessageID:
				case <-ctx.Done():
				}
				if count.Add(1) == 3 {
					<-hold
				}
				return errors.New("handler failure")
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := worker.Start(f.ctx); err != nil {
				t.Fatal(err)
			}
			defer worker.Stop(f.ctx)
			defer close(hold)
			for i := range 3 {
				want := "id-A"
				if mode == "confirmed" && i == 2 {
					want = "id-B"
				}
				select {
				case got := <-attempts:
					if got != want {
						t.Fatalf("attempt %d = %s, want %s", i, got, want)
					}
				case <-f.ctx.Done():
					t.Fatal(f.ctx.Err())
				}
			}
			if mode != "absent" && dlq.writes.Load() != 1 {
				t.Fatalf("DLQ attempts = %d", dlq.writes.Load())
			}
			if offset := f.offset(0); (mode == "confirmed" && offset != 1) || (mode != "confirmed" && offset > 0) {
				t.Fatalf("offset = %d", offset)
			}
		})
	}
}

func TestCompactedOffsets(t *testing.T) {
	f := seedDelivery(t, "ABBC")
	f.cluster.Compact() // Remaining offsets are 0, 2 and 3.
	_, ch := f.subscribe()
	for _, want := range []string{"A", "B", "C"} {
		m := f.next(ch)
		if string(m.Payload) != want {
			t.Fatalf("got %s, want %s", m.Payload, want)
		}
		if want == "C" {
			if offset := f.offset(0); offset != 3 {
				t.Fatalf("commit after B = %d, want 3", offset)
			}
			return
		}
		m.Ack()
	}
}

func TestHeaderlessRedelivery(t *testing.T) {
	r := &kgo.Record{Topic: deliveryTopic, Partition: 2, Offset: 45, Value: []byte("original")}
	first := recordToMessage(t.Context(), r, nil)
	first.Payload[0] = 'X'
	retry := recordToMessage(t.Context(), r, nil)
	if retry.MessageID == "" || retry.MessageID != first.MessageID || string(retry.Payload) != "original" {
		t.Fatal("redelivery changed identity or payload")
	}
}

func TestWorkerBackoffAndRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w, err := NewWorker(WorkerConfig{MaxRetries: 3, InitialRetryInterval: 10 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		d := recordToMessage(t.Context(), &kgo.Record{Topic: deliveryTopic, Value: []byte("A")}, nil)
		start := time.Now()
		var attempts []time.Duration
		w.process(consumer{handle: func(ctx context.Context, m messaging.Message) error {
			if string(m.Payload) != "A" || m.Headers["changed"] != "" {
				t.Fatal("retry saw changes from earlier attempt")
			}
			m.Payload[0] = 'B'
			m.Headers["changed"] = "yes"
			attempts = append(attempts, time.Since(start))
			if len(attempts) == 4 {
				return nil
			}
			return errors.New("temporary")
		}}, d)
		if !<-d.result || !slices.Equal(attempts, []time.Duration{0, 10 * time.Second, 30 * time.Second, 60 * time.Second}) {
			t.Fatalf("expected success after bounded retries, got %v", attempts)
		}

		d = recordToMessage(t.Context(), &kgo.Record{Topic: deliveryTopic}, nil)
		w.process(consumer{handle: func(context.Context, messaging.Message) error { panic("handler panic") }}, d)
		if <-d.result {
			t.Fatal("acknowledged a panic")
		}
	})
}
