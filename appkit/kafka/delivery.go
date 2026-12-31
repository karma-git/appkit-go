package kafka

import (
	"context"
	"sync"
	"time"

	"github.com/karma-git/appkit-go/appkit/messaging"
	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// Delivery is one attempt at processing a record. Only the first Ack or
// Nack takes effect. Neither can advance an assignment after revocation.
type Delivery struct {
	messaging.Message
	ctx    context.Context
	once   sync.Once
	result chan bool
}

// Context carries the consume span and is canceled on shutdown or revocation.
func (d *Delivery) Context() context.Context { return d.ctx }

// Ack authorizes a commit. The subscriber retries failed commits.
func (d *Delivery) Ack() { d.once.Do(func() { d.result <- true }) }

// Nack leaves the record unresolved for redelivery.
func (d *Delivery) Nack() { d.once.Do(func() { d.result <- false }) }

type partition struct {
	topic string
	id    int32
}

func (p partition) selection() map[string][]int32 { return map[string][]int32{p.topic: {p.id}} }

type deliveryBatch struct {
	cancel     context.CancelFunc
	committing sync.Mutex
}

type deliverySession struct {
	sub    *FranzSubscriber
	out    chan *Delivery
	work   sync.WaitGroup
	commit sync.Mutex
	mu     sync.Mutex
	active map[partition]*deliveryBatch
}

// Poll holds the rebalance gate only through registration. Pausing until
// completion bounds each partition to one fetched batch, even on endless Nack.
func (s *deliverySession) dispatch(ctx context.Context, cl *kgo.Client, fetches kgo.Fetches) {
	batches := make(map[partition][]*kgo.Record)
	fetches.EachRecord(func(r *kgo.Record) {
		p := partition{r.Topic, r.Partition}
		batches[p] = append(batches[p], r)
	})
	for p, records := range batches {
		batchCtx, cancel := context.WithCancel(ctx)
		b := &deliveryBatch{cancel: cancel}
		s.mu.Lock()
		cl.PauseFetchPartitions(p.selection())
		s.active[p] = b
		s.mu.Unlock()
		s.work.Go(func() {
			defer cancel()
			// One outstanding delivery per partition makes the slice cursor the
			// resolved prefix. Kafka offsets can have gaps, so commit the actual
			// record (franz-go adds one), never an offset derived from a count.
			for _, r := range records {
				if !s.deliver(batchCtx, r) || !s.commitRecord(batchCtx, cl, b, r) {
					return
				}
			}
			s.mu.Lock()
			defer s.mu.Unlock()
			if s.active[p] == b {
				delete(s.active, p)
				cl.ResumeFetchPartitions(p.selection())
			}
		})
	}
}

// Revocation and loss both abandon uncommitted work immediately. Never wait
// for handlers or flush on loss. Fence any bounded commit already in progress
// before returning control to the group and allowing reassignment.
func (s *deliverySession) release(_ context.Context, cl *kgo.Client, parts map[string][]int32) {
	var revoked []*deliveryBatch
	s.mu.Lock()
	for topic, ids := range parts {
		for _, id := range ids {
			p := partition{topic, id}
			if b := s.active[p]; b != nil {
				b.cancel()
				revoked = append(revoked, b)
				delete(s.active, p)
				cl.ResumeFetchPartitions(p.selection())
			}
		}
	}
	s.mu.Unlock()
	// Only the batch holding the global commit lock can be in flight.
	// Do not queue behind commits for retained partitions.
	for _, b := range revoked {
		b.committing.Lock()
		b.committing.Unlock()
	}
}

func (s *deliverySession) commitRecord(ctx context.Context, cl *kgo.Client, b *deliveryBatch, r *kgo.Record) bool {
	for ctx.Err() == nil {
		s.commit.Lock()
		b.committing.Lock()
		if ctx.Err() != nil {
			b.committing.Unlock()
			s.commit.Unlock()
			return false
		}
		attempt, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := cl.CommitRecords(attempt, r)
		cancel()
		b.committing.Unlock()
		s.commit.Unlock()
		if err == nil {
			return true
		}
		if ctx.Err() != nil {
			return false
		}
		s.sub.logger.ErrorContext(ctx, "kafka commit failed", "topic", r.Topic, "partition", r.Partition, "offset", r.Offset, "error", err)
		if !retryDelay(ctx) {
			return false
		}
	}
	return false
}

func retryDelay(ctx context.Context) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(200 * time.Millisecond):
		return true
	}
}

func (s *deliverySession) deliver(ctx context.Context, r *kgo.Record) bool {
	for ctx.Err() == nil {
		msg := recordToMessage(ctx, r, s.sub.cfg.propagator())
		spanCtx, span := s.sub.cfg.tracer().Start(msg.Context(), "kafka.consume "+r.Topic,
			trace.WithSpanKind(trace.SpanKindConsumer),
			trace.WithAttributes(attribute.String("messaging.destination.name", r.Topic), attribute.Int64("messaging.kafka.message.offset", r.Offset)))
		msg.ctx = spanCtx
		select {
		case s.out <- msg:
		case <-ctx.Done():
			span.End()
			return false
		}
		select {
		case ack := <-msg.result:
			span.End()
			if ack {
				return true
			}
		case <-ctx.Done():
			span.End()
			return false
		}
		if !retryDelay(ctx) {
			return false
		}
	}
	return false
}
