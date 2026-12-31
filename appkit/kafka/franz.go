// Package kafka provides Kafka publishers, subscribers and workers backed by franz-go.
package kafka

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/karma-git/appkit-go/appkit/config"
	"github.com/karma-git/appkit-go/appkit/messaging"
	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/sasl"
	saslaws "github.com/twmb/franz-go/pkg/sasl/aws"
	"github.com/twmb/franz-go/pkg/sasl/scram"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

const (
	// MetadataKeyPartitionKey is reserved for legacy clients. Use Message.PartitionKey.
	MetadataKeyPartitionKey = "kafka_partition_key"
	// MetadataKeyMessageUUID preserves the original message ID header on the wire.
	MetadataKeyMessageUUID = "watermill_uuid"
)

// AuthMode selects the Kafka authentication mechanism.
type AuthMode string

const (
	// AuthModeNone disables SASL authentication (default; plaintext or TLS/mTLS only).
	AuthModeNone AuthMode = "none"
	// AuthModeTLS authenticates with a TLS client certificate and no SASL.
	AuthModeTLS AuthMode = "tls"
	// AuthModeSCRAMSHA256 authenticates using SASL SCRAM-SHA-256.
	AuthModeSCRAMSHA256 AuthMode = "scram-sha-256"
	// AuthModeSCRAMSHA512 authenticates using SASL SCRAM-SHA-512.
	AuthModeSCRAMSHA512 AuthMode = "scram-sha-512"
	// AuthModeAWSMSKIAM authenticates against AWS MSK using AWS_MSK_IAM with ambient AWS credentials.
	AuthModeAWSMSKIAM AuthMode = "aws-msk-iam"
)

// TLSConfig configures optional TLS and mutual TLS (mTLS) for Kafka broker connections.
type TLSConfig struct {
	Enabled  bool
	CAFile   string
	CertFile string
	KeyFile  string
}

// Config configures franz-go Kafka connections for publishers and subscribers.
type Config struct {
	Brokers        []string
	ConsumerGroup  string
	ClientID       string
	TLS            TLSConfig
	AuthMode       AuthMode
	SASLUsername   string
	SASLPassword   string
	AWSRegion      string
	Logger         *slog.Logger
	TracerProvider trace.TracerProvider
	Propagator     propagation.TextMapPropagator

	// AllowAutoTopicCreation lets publishers ask the broker to create
	// missing topics. It defaults to false and requires broker support.
	AllowAutoTopicCreation bool

	// AWSCredsProvider overrides ambient AWS credential loading for aws-msk-iam (primarily for tests).
	AWSCredsProvider aws.CredentialsProvider
}

// LoadConfig loads Kafka configuration from environment variables
// (KAFKA_BROKERS, KAFKA_CONSUMER_GROUP, KAFKA_ALLOW_AUTO_TOPIC_CREATION,
// KAFKA_TLS_*, KAFKA_AUTH_MODE, KAFKA_SASL_*, KAFKA_AWS_REGION).
func LoadConfig(l *config.Loader, defaultConsumerGroup string) Config {
	brokers := l.CSV("KAFKA_BROKERS", nil)
	if len(brokers) == 0 {
		_ = l.RequiredString("KAFKA_BROKERS")
	}

	authMode := AuthMode(strings.ToLower(l.String("KAFKA_AUTH_MODE", string(AuthModeNone))))
	switch authMode {
	case AuthModeNone, AuthModeTLS, AuthModeSCRAMSHA256, AuthModeSCRAMSHA512, AuthModeAWSMSKIAM:
	default:
		l.Errorf("KAFKA_AUTH_MODE: must be one of %q, %q, %q, %q, %q; got %q",
			AuthModeNone, AuthModeTLS, AuthModeSCRAMSHA256, AuthModeSCRAMSHA512, AuthModeAWSMSKIAM, authMode)
	}

	caFile := l.String("KAFKA_TLS_CA_FILE", "")
	certFile := l.String("KAFKA_TLS_CERT_FILE", "")
	keyFile := l.String("KAFKA_TLS_KEY_FILE", "")
	if (certFile == "") != (keyFile == "") || (authMode == AuthModeTLS && certFile == "") {
		l.Errorf("KAFKA_TLS_CERT_FILE and KAFKA_TLS_KEY_FILE must both be set for mTLS")
	}

	tlsRequired := authMode == AuthModeTLS || authMode == AuthModeAWSMSKIAM
	defaultTLS := tlsRequired || caFile != "" || certFile != "" || keyFile != ""
	tlsEnabled := l.Bool("KAFKA_TLS_ENABLED", defaultTLS)
	if !tlsEnabled && defaultTLS {
		l.Errorf("KAFKA_TLS_ENABLED must be true when TLS files are set or the auth mode requires TLS")
	}

	var saslUser, saslPass string
	if authMode == AuthModeSCRAMSHA256 || authMode == AuthModeSCRAMSHA512 {
		saslUser = l.RequiredString("KAFKA_SASL_USERNAME")
		saslPass = l.RequiredSecret("KAFKA_SASL_PASSWORD")
	}

	awsRegion := l.String("KAFKA_AWS_REGION", l.String("AWS_REGION", ""))

	return Config{
		Brokers:       brokers,
		ConsumerGroup: l.String("KAFKA_CONSUMER_GROUP", defaultConsumerGroup),
		ClientID:      l.String("SERVICE_NAME", defaultConsumerGroup),
		TLS: TLSConfig{
			Enabled:  tlsEnabled,
			CAFile:   caFile,
			CertFile: certFile,
			KeyFile:  keyFile,
		},
		AuthMode:     authMode,
		SASLUsername: saslUser,
		SASLPassword: saslPass,
		AWSRegion:    awsRegion,

		AllowAutoTopicCreation: l.Bool("KAFKA_ALLOW_AUTO_TOPIC_CREATION", false),
	}
}

func (c Config) normalizedAuthMode() AuthMode {
	mode := AuthMode(strings.ToLower(strings.TrimSpace(string(c.AuthMode))))
	if mode == "" {
		return AuthModeNone
	}
	return mode
}

func buildTLSConfig(cfg TLSConfig) (*tls.Config, error) {
	if (strings.TrimSpace(cfg.CertFile) == "") != (strings.TrimSpace(cfg.KeyFile) == "") {
		return nil, errors.New("kafka tls: both CertFile and KeyFile must be set for mTLS")
	}
	if !cfg.Enabled {
		return nil, nil
	}
	tlsCfg := &tls.Config{
		MinVersion: tls.VersionTLS12,
	}
	if caFile := strings.TrimSpace(cfg.CAFile); caFile != "" {
		caPEM, err := os.ReadFile(caFile)
		if err != nil {
			return nil, fmt.Errorf("kafka tls: read CA file %q: %w", caFile, err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(caPEM) {
			return nil, fmt.Errorf("kafka tls: parse CA file %q: no valid PEM certificates found", caFile)
		}
		tlsCfg.RootCAs = pool
	}
	if certFile := strings.TrimSpace(cfg.CertFile); certFile != "" {
		cert, err := tls.LoadX509KeyPair(certFile, strings.TrimSpace(cfg.KeyFile))
		if err != nil {
			return nil, fmt.Errorf("kafka tls: load client keypair: %w", err)
		}
		tlsCfg.Certificates = []tls.Certificate{cert}
	}
	return tlsCfg, nil
}

func buildSASLMechanism(ctx context.Context, cfg Config) (sasl.Mechanism, error) {
	switch mode := cfg.normalizedAuthMode(); mode {
	case AuthModeNone, AuthModeTLS:
		return nil, nil
	case AuthModeSCRAMSHA256:
		if cfg.SASLUsername == "" || cfg.SASLPassword == "" {
			return nil, fmt.Errorf("kafka sasl: username and password are required for %s", mode)
		}
		return scram.Auth{
			User: cfg.SASLUsername,
			Pass: cfg.SASLPassword,
		}.AsSha256Mechanism(), nil
	case AuthModeSCRAMSHA512:
		if cfg.SASLUsername == "" || cfg.SASLPassword == "" {
			return nil, fmt.Errorf("kafka sasl: username and password are required for %s", mode)
		}
		return scram.Auth{
			User: cfg.SASLUsername,
			Pass: cfg.SASLPassword,
		}.AsSha512Mechanism(), nil
	case AuthModeAWSMSKIAM:
		credsProvider := cfg.AWSCredsProvider
		if credsProvider == nil {
			var awsOpts []func(*awsconfig.LoadOptions) error
			if region := strings.TrimSpace(cfg.AWSRegion); region != "" {
				awsOpts = append(awsOpts, awsconfig.WithRegion(region))
			}
			awsCfg, err := awsconfig.LoadDefaultConfig(ctx, awsOpts...)
			if err != nil {
				return nil, fmt.Errorf("kafka aws-msk-iam: load AWS config: %w", err)
			}
			credsProvider = awsCfg.Credentials
		}
		return saslaws.ManagedStreamingIAM(func(authCtx context.Context) (saslaws.Auth, error) {
			creds, err := credsProvider.Retrieve(authCtx)
			if err != nil {
				return saslaws.Auth{}, fmt.Errorf("kafka aws-msk-iam: retrieve credentials: %w", err)
			}
			return saslaws.Auth{
				AccessKey:    creds.AccessKeyID,
				SecretKey:    creds.SecretAccessKey,
				SessionToken: creds.SessionToken,
			}, nil
		}), nil
	default:
		return nil, fmt.Errorf("kafka sasl: unsupported auth mode %q", cfg.AuthMode)
	}
}

func buildClientOpts(ctx context.Context, cfg Config) ([]kgo.Opt, error) {
	if len(cfg.Brokers) == 0 {
		return nil, errors.New("Brokers is empty")
	}
	opts := []kgo.Opt{
		kgo.SeedBrokers(cfg.Brokers...),
	}
	if cfg.ClientID != "" {
		opts = append(opts, kgo.ClientID(cfg.ClientID))
	}
	mode := cfg.normalizedAuthMode()
	if mode == AuthModeTLS && (strings.TrimSpace(cfg.TLS.CertFile) == "" || strings.TrimSpace(cfg.TLS.KeyFile) == "") {
		return nil, errors.New("kafka tls: both CertFile and KeyFile must be set for mTLS")
	}
	if !cfg.TLS.Enabled && (mode == AuthModeTLS || mode == AuthModeAWSMSKIAM ||
		cfg.TLS.CAFile != "" || cfg.TLS.CertFile != "" || cfg.TLS.KeyFile != "") {
		return nil, errors.New("kafka tls: TLS must be enabled when TLS files are set or the auth mode requires TLS")
	}
	tlsCfg, err := buildTLSConfig(cfg.TLS)
	if err != nil {
		return nil, err
	}
	if tlsCfg != nil {
		opts = append(opts, kgo.DialTLSConfig(tlsCfg))
	}
	mech, err := buildSASLMechanism(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if mech != nil {
		opts = append(opts, kgo.SASL(mech))
	}
	return opts, nil
}

func (c Config) tracer() trace.Tracer {
	if c.TracerProvider != nil {
		return c.TracerProvider.Tracer("appkit/kafka")
	}
	return otel.GetTracerProvider().Tracer("appkit/kafka")
}

func (c Config) propagator() propagation.TextMapPropagator {
	if c.Propagator != nil {
		return c.Propagator
	}
	return otel.GetTextMapPropagator()
}

type recordHeaderCarrier []kgo.RecordHeader

func (c *recordHeaderCarrier) Get(key string) string {
	for _, h := range *c {
		if h.Key == key {
			return string(h.Value)
		}
	}
	return ""
}

func (c *recordHeaderCarrier) Set(key, val string) {
	for i := range *c {
		if (*c)[i].Key == key {
			(*c)[i].Value = []byte(val)
			return
		}
	}
	*c = append(*c, kgo.RecordHeader{Key: key, Value: []byte(val)})
}

func (c *recordHeaderCarrier) Keys() []string {
	keys := make([]string, len(*c))
	for i, h := range *c {
		keys[i] = h.Key
	}
	return keys
}

func messageToRecord(ctx context.Context, msg messaging.Message, prop propagation.TextMapPropagator) *kgo.Record {
	var key []byte
	if msg.PartitionKey != "" {
		key = []byte(msg.PartitionKey)
	}
	headers := make(recordHeaderCarrier, 0, len(msg.Headers)+3)
	headers.Set(MetadataKeyMessageUUID, msg.MessageID)
	for k, v := range msg.Headers {
		if k != MetadataKeyPartitionKey && k != MetadataKeyMessageUUID {
			headers.Set(k, v)
		}
	}
	if prop != nil {
		prop.Inject(ctx, &headers)
	}
	// The client may retain an in-flight record after Publish is canceled.
	return &kgo.Record{Topic: msg.Topic, Key: key, Value: bytes.Clone(msg.Payload), Headers: headers}
}

func recordToMessage(baseCtx context.Context, rec *kgo.Record, prop propagation.TextMapPropagator) *Delivery {
	carrier := recordHeaderCarrier(rec.Headers)
	id := carrier.Get(MetadataKeyMessageUUID)
	if id == "" {
		id = fmt.Sprintf("kafka:%s:%d:%d", rec.Topic, rec.Partition, rec.Offset)
	}
	headers := make(map[string]string, len(rec.Headers))
	for _, h := range rec.Headers {
		if h.Key != MetadataKeyMessageUUID && h.Key != MetadataKeyPartitionKey {
			headers[h.Key] = string(h.Value)
		}
	}
	if prop != nil {
		baseCtx = prop.Extract(baseCtx, &carrier)
	}
	return &Delivery{
		Message: messaging.Message{
			MessageID: id, Topic: rec.Topic, PartitionKey: string(rec.Key),
			Payload: bytes.Clone(rec.Value), Headers: headers,
		},
		ctx: baseCtx, result: make(chan bool, 1),
	}
}

// FranzPublisher synchronously confirms each message with Kafka.
type FranzPublisher struct {
	client *kgo.Client
	cfg    Config
}

// NewPublisher creates a Kafka publisher backed by twmb/franz-go.
func NewPublisher(cfg Config, extraOpts ...kgo.Opt) (*FranzPublisher, error) {
	opts, err := buildClientOpts(context.Background(), cfg)
	if err != nil {
		return nil, fmt.Errorf("kafka publisher: %w", err)
	}
	if cfg.AllowAutoTopicCreation {
		opts = append(opts, kgo.AllowAutoTopicCreation())
	}
	opts = append(opts, extraOpts...)

	cl, err := kgo.NewClient(opts...)
	if err != nil {
		return nil, fmt.Errorf("kafka publisher: init franz-go client: %w", err)
	}
	if cl.OptValue(kgo.RequiredAcks) == kgo.NoAck() {
		cl.Close()
		return nil, errors.New("kafka publisher: broker acknowledgements are required")
	}
	return &FranzPublisher{client: cl, cfg: cfg}, nil
}

// Publish waits for broker confirmation. Cancellation after sending is
// ambiguous and must never be treated as confirmation by a relay or DLQ.
func (p *FranzPublisher) Publish(ctx context.Context, msg messaging.Message) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ctx, span := p.cfg.tracer().Start(ctx, "kafka.publish "+msg.Topic,
		trace.WithSpanKind(trace.SpanKindProducer),
		trace.WithAttributes(attribute.String("messaging.destination.name", msg.Topic)),
	)
	defer span.End()
	rec := messageToRecord(ctx, msg, p.cfg.propagator())
	result := make(chan error, 1)
	p.client.Produce(ctx, rec, func(_ *kgo.Record, err error) { result <- err })
	select {
	case err := <-result:
		if err == nil {
			return nil
		}
		if errors.Is(err, kerr.UnknownTopicOrPartition) || errors.Is(err, kerr.UnknownTopicID) {
			hint := "provision the topic or opt in with AllowAutoTopicCreation (KAFKA_ALLOW_AUTO_TOPIC_CREATION=true)"
			if p.client.OptValue(kgo.AllowAutoTopicCreation) == true {
				hint = "provision the topic or check the broker's auto-creation policy"
			}
			err = fmt.Errorf("%s: %w", hint, err)
		}
		span.RecordError(err)
		return fmt.Errorf("kafka publish %s: %w", msg.Topic, err)
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Ready checks broker connectivity with Ping.
func (p *FranzPublisher) Ready(ctx context.Context) error {
	return p.client.Ping(ctx)
}

// Close flushes and closes the underlying franz-go client.
func (p *FranzPublisher) Close() error {
	p.client.Close()
	return nil
}

type activeSubscription struct {
	cancel context.CancelFunc
	done   chan struct{}
}

// FranzSubscriber delivers records with explicit offset commits after Ack.
type FranzSubscriber struct {
	cfg       Config
	baseOpts  []kgo.Opt
	extraOpts []kgo.Opt
	logger    *slog.Logger

	mu     sync.Mutex
	subs   []activeSubscription
	closed bool
}

// NewSubscriber creates a Kafka consumer-group subscriber backed by twmb/franz-go.
func NewSubscriber(cfg Config, extraOpts ...kgo.Opt) (*FranzSubscriber, error) {
	if cfg.ConsumerGroup == "" {
		return nil, errors.New("kafka subscriber: ConsumerGroup is empty")
	}
	baseOpts, err := buildClientOpts(context.Background(), cfg)
	if err != nil {
		return nil, fmt.Errorf("kafka subscriber: %w", err)
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &FranzSubscriber{
		cfg:       cfg,
		baseOpts:  baseOpts,
		extraOpts: extraOpts,
		logger:    logger,
	}, nil
}

// Subscribe consumes messages from topic using a dedicated franz-go consumer group client.
// Offsets are committed only after Ack. Nack retries the same record.
func (s *FranzSubscriber) Subscribe(ctx context.Context, topic string) (<-chan *Delivery, error) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, errors.New("kafka subscriber is closed")
	}
	opts := make([]kgo.Opt, 0, len(s.baseOpts)+3+len(s.extraOpts))
	opts = append(opts, s.baseOpts...)
	opts = append(opts,
		kgo.ConsumerGroup(s.cfg.ConsumerGroup),
		kgo.ConsumeTopics(topic),
		kgo.DisableAutoCommit(),
	)
	opts = append(opts, s.extraOpts...)
	delivery := &deliverySession{sub: s, out: make(chan *Delivery), active: make(map[partition]*deliveryBatch)}
	// Reserve these callbacks so extra options cannot disable assignment fencing.
	opts = append(opts, kgo.BlockRebalanceOnPoll(), kgo.OnPartitionsRevoked(delivery.release), kgo.OnPartitionsLost(delivery.release))

	cl, err := kgo.NewClient(opts...)
	if err != nil {
		s.mu.Unlock()
		return nil, fmt.Errorf("kafka subscriber %s: init franz-go: %w", topic, err)
	}
	subCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	s.subs = append(s.subs, activeSubscription{cancel: cancel, done: done})
	s.mu.Unlock()

	go func() {
		defer close(done)
		defer close(delivery.out)
		defer cl.CloseAllowingRebalance()
		defer delivery.work.Wait()
		defer cancel()
		for {
			fetches := cl.PollFetches(subCtx)
			if errs := fetches.Errors(); len(errs) > 0 {
				if subCtx.Err() != nil || fetches.IsClientClosed() {
					return
				}
				for _, fe := range errs {
					s.logger.ErrorContext(subCtx, "kafka fetch error",
						slog.String("topic", fe.Topic),
						slog.Int("partition", int(fe.Partition)),
						slog.Any("error", fe.Err),
					)
				}
			}

			delivery.dispatch(subCtx, cl, fetches)
			cl.AllowRebalance()
		}
	}()
	return delivery.out, nil
}

// Close cancels and waits for all active consumer clients to close cleanly.
func (s *FranzSubscriber) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	subs := s.subs
	s.subs = nil
	s.mu.Unlock()

	for _, sub := range subs {
		sub.cancel()
	}
	for _, sub := range subs {
		<-sub.done
	}
	return nil
}
