package kafka

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/karma-git/appkit-go/appkit/internal/background"
	"github.com/karma-git/appkit-go/appkit/messaging"
	"google.golang.org/protobuf/proto"
)

// WorkerConfig configures retries and optional synchronous dead-letter publishing.
type WorkerConfig struct {
	Name                 string
	Logger               *slog.Logger
	MaxRetries           int
	InitialRetryInterval time.Duration
	PoisonQueueTopic     string
	PoisonQueuePublisher messaging.Publisher
}

// Handler returns nil to resolve the delivery. The worker owns acknowledgement.
type Handler func(context.Context, messaging.Message) error

// Subscriber supplies Kafka deliveries. Close must be idempotent when
// registering multiple handlers on the same subscriber.
type Subscriber interface {
	Subscribe(context.Context, string) (<-chan *Delivery, error)
	Close() error
}

type consumer struct {
	name, topic string
	sub         Subscriber
	handle      Handler
	stream      <-chan *Delivery
}

// Worker runs registered Kafka consumers as a single-use appkit component.
type Worker struct {
	cfg   WorkerConfig
	state background.State
	work  sync.WaitGroup

	mu        sync.Mutex
	consumers []consumer
	cancel    context.CancelFunc
	stopped   chan struct{}
	stopErr   error
}

const maxRetryInterval = 30 * time.Second

func NewWorker(cfg WorkerConfig) (*Worker, error) {
	if (cfg.PoisonQueueTopic == "") != (cfg.PoisonQueuePublisher == nil) ||
		(cfg.PoisonQueueTopic != "" && strings.TrimSpace(cfg.PoisonQueueTopic) == "") {
		return nil, errors.New("kafka worker: poison queue requires both a nonblank topic and a publisher")
	}
	if cfg.Name == "" {
		cfg.Name = "kafka-worker"
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.InitialRetryInterval <= 0 {
		cfg.InitialRetryInterval = 200 * time.Millisecond
	}
	cfg.InitialRetryInterval = min(cfg.InitialRetryInterval, maxRetryInterval)
	return &Worker{cfg: cfg, stopped: make(chan struct{})}, nil
}

func (w *Worker) Name() string                    { return w.cfg.Name }
func (w *Worker) Done() <-chan struct{}           { return w.state.Done() }
func (w *Worker) Err() error                      { return w.state.Err() }
func (w *Worker) Ready(ctx context.Context) error { return w.state.Ready(ctx) }

// AddConsumerHandler registers a named handler before Start. The worker
// closes its subscribers on exit. Publishers remain caller-owned.
func (w *Worker) AddConsumerHandler(name, topic string, sub Subscriber, handle Handler) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.cancel != nil {
		return errors.New("kafka worker: already started")
	}
	if name == "" || topic == "" || sub == nil || handle == nil {
		return errors.New("kafka worker: missing handler name, topic, subscriber or handler")
	}
	for _, c := range w.consumers {
		if c.name == name {
			return fmt.Errorf("kafka worker: duplicate handler %q", name)
		}
	}
	w.consumers = append(w.consumers, consumer{name: name, topic: topic, sub: sub, handle: handle})
	return nil
}

func (w *Worker) Start(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	w.mu.Lock()
	if w.cancel != nil {
		w.mu.Unlock()
		return errors.New("kafka worker: already started")
	}
	// Follow startup cancellation until subscribed. Then stay live through
	// the application's drain delay and earlier reverse-order stops.
	run, cancel := context.WithCancel(context.WithoutCancel(ctx))
	w.cancel = cancel
	detach := context.AfterFunc(ctx, cancel)
	started := make(chan struct{})
	w.state.Go(func() error {
		defer cancel()
		return w.run(run, started)
	})
	go w.cleanup()
	w.mu.Unlock()

	select {
	case <-started:
		detach()
		if ctx.Err() == nil {
			return nil
		}
		cancel()
	case <-w.Done():
		detach()
	}
	<-w.stopped
	if err := errors.Join(ctx.Err(), w.Err(), w.stopErr); err != nil {
		return err
	}
	return fmt.Errorf("kafka worker %s exited during startup", w.Name())
}

func (w *Worker) run(ctx context.Context, started chan<- struct{}) error {
	for i := range w.consumers {
		c := &w.consumers[i]
		stream, err := c.sub.Subscribe(ctx, c.topic)
		if err != nil {
			return fmt.Errorf("subscribe %s: %w", c.topic, err)
		}
		if stream == nil {
			return fmt.Errorf("subscribe %s: missing stream", c.topic)
		}
		c.stream = stream
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	w.state.Start()
	close(started)
	for _, c := range w.consumers {
		w.work.Go(func() { w.consume(ctx, c) })
	}
	<-ctx.Done()
	return nil
}

func (w *Worker) consume(ctx context.Context, c consumer) {
	// A single stream ending terminates the worker, even if other
	// subscriptions or user callbacks are still active.
	defer w.cancel()
	for {
		select {
		case <-ctx.Done():
			return
		case d, ok := <-c.stream:
			if !ok || d == nil {
				return
			}
			// The subscriber gates each partition on the result.
			w.work.Go(func() { w.process(c, d) })
		}
	}
}

// Publish the terminal result before waiting for potentially slow cleanup.
// Optional workers also release resources immediately on unexpected exit.
func (w *Worker) cleanup() {
	defer close(w.stopped)
	w.state.Wait()
	for _, c := range w.consumers {
		w.stopErr = errors.Join(w.stopErr, c.sub.Close())
	}
	w.work.Wait()
}

// Stop cancels all subscriptions. Later callers can join the same cleanup
// if a previous caller's deadline expired.
func (w *Worker) Stop(ctx context.Context) error {
	w.mu.Lock()
	cancel := w.cancel
	w.mu.Unlock()
	if cancel == nil {
		return nil
	}
	w.state.Stop()
	cancel()
	select {
	case <-w.stopped:
		return errors.Join(w.stopErr, ctx.Err())
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (w *Worker) process(c consumer, d *Delivery) {
	ctx := d.Context()
	defer func() {
		if v := recover(); v != nil {
			w.cfg.Logger.ErrorContext(ctx, "kafka handler panic", "handler", c.name, "panic", v)
			d.Nack()
		}
	}()
	err := w.handle(ctx, c, d.Message)
	if ctx.Err() != nil {
		return
	}
	if err != nil && w.cfg.PoisonQueuePublisher != nil {
		err = w.park(ctx, c, d.Message, err)
		if err != nil {
			w.cfg.Logger.ErrorContext(ctx, "kafka poison queue publish failed", "message_id", d.MessageID, "error", err)
		}
	}
	if err != nil {
		d.Nack()
		return
	}
	d.Ack()
}

func (w *Worker) handle(ctx context.Context, c consumer, original messaging.Message) error {
	delay := w.cfg.InitialRetryInterval
	for attempt := 0; ctx.Err() == nil; attempt++ {
		// Isolate each attempt and preserve the original event for the DLQ.
		msg := original
		msg.Headers = maps.Clone(original.Headers)
		msg.Payload = bytes.Clone(original.Payload)
		err := c.handle(ctx, msg)
		if err == nil || ctx.Err() != nil {
			return err
		}
		w.cfg.Logger.ErrorContext(ctx, "kafka handler failed", "handler", c.name,
			"message_id", msg.MessageID, "attempt", attempt+1, "error", err)
		if attempt >= w.cfg.MaxRetries {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
			delay = min(2*delay, maxRetryInterval)
		}
	}
	return ctx.Err()
}

func (w *Worker) park(ctx context.Context, c consumer, msg messaging.Message, cause error) error {
	headers := make(map[string]string, len(msg.Headers)+4)
	maps.Copy(headers, msg.Headers)
	msg.Headers = headers
	msg.Headers["reason_poisoned"] = cause.Error()
	msg.Headers["topic_poisoned"] = c.topic
	msg.Headers["handler_poisoned"] = c.name
	msg.Headers["subscriber_poisoned"] = strings.TrimPrefix(fmt.Sprintf("%T", c.sub), "*")
	msg.Topic = w.cfg.PoisonQueueTopic
	return w.cfg.PoisonQueuePublisher.Publish(ctx, msg)
}

// PublishProto marshals one Protobuf event with a new UUID and optional partition key.
func PublishProto(ctx context.Context, pub messaging.Publisher, topic, partitionKey string, event proto.Message) error {
	if event == nil {
		return errors.New("kafka: missing event")
	}
	payload, err := proto.Marshal(event)
	if err != nil {
		return fmt.Errorf("marshal proto event: %w", err)
	}
	return pub.Publish(ctx, messaging.Message{
		MessageID: uuid.NewString(), Topic: topic, PartitionKey: partitionKey, Payload: payload,
		Headers: map[string]string{"proto_type": string(event.ProtoReflect().Descriptor().FullName())},
	})
}

// ProtoHandler decodes each attempt into a fresh Protobuf event.
func ProtoHandler[T proto.Message](newMsg func() T, fn func(context.Context, T) error) Handler {
	return func(ctx context.Context, msg messaging.Message) error {
		ev := newMsg()
		if err := proto.Unmarshal(msg.Payload, ev); err != nil {
			return fmt.Errorf("unmarshal proto event: %w", err)
		}
		return fn(ctx, ev)
	}
}
