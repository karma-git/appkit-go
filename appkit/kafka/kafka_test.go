package kafka

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/karma-git/appkit-go/appkit/config"
	"github.com/karma-git/appkit-go/appkit/messaging"
	"github.com/karma-git/appkit-go/appkit/obs"
	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kfake"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

func mapLookup(env map[string]string) config.LookupFunc {
	return func(k string) (string, bool) {
		v, ok := env[k]
		return v, ok
	}
}

type syntheticPKI struct {
	caFile         string
	clientCertFile string
	clientKeyFile  string
	caPool         *x509.CertPool
	serverCert     tls.Certificate
}

func generateSyntheticPKI(t *testing.T) syntheticPKI {
	t.Helper()
	dir := t.TempDir()

	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate CA key: %v", err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "kafka-ca.example.org"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("create CA cert: %v", err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatalf("parse CA cert: %v", err)
	}
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})
	caFile := filepath.Join(dir, "ca.pem")
	if err := os.WriteFile(caFile, caPEM, 0o600); err != nil {
		t.Fatalf("write CA pem: %v", err)
	}
	caPool := x509.NewCertPool()
	caPool.AddCert(caCert)

	signLeaf := func(cn string, extUsage x509.ExtKeyUsage, ips []net.IP, dns []string) (tls.Certificate, string, string) {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatalf("generate leaf key %s: %v", cn, err)
		}
		tmpl := &x509.Certificate{
			SerialNumber: big.NewInt(time.Now().UnixNano()),
			Subject:      pkix.Name{CommonName: cn},
			NotBefore:    time.Now().Add(-time.Hour),
			NotAfter:     time.Now().Add(24 * time.Hour),
			KeyUsage:     x509.KeyUsageDigitalSignature,
			ExtKeyUsage:  []x509.ExtKeyUsage{extUsage},
			IPAddresses:  ips,
			DNSNames:     dns,
		}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, caCert, &key.PublicKey, caKey)
		if err != nil {
			t.Fatalf("create leaf cert %s: %v", cn, err)
		}
		certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
		keyDER, err := x509.MarshalECPrivateKey(key)
		if err != nil {
			t.Fatalf("marshal leaf key %s: %v", cn, err)
		}
		keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})

		certFile := filepath.Join(dir, cn+".crt")
		keyFile := filepath.Join(dir, cn+".key")
		if err := os.WriteFile(certFile, certPEM, 0o600); err != nil {
			t.Fatalf("write leaf cert: %v", err)
		}
		if err := os.WriteFile(keyFile, keyPEM, 0o600); err != nil {
			t.Fatalf("write leaf key: %v", err)
		}
		pair, err := tls.X509KeyPair(certPEM, keyPEM)
		if err != nil {
			t.Fatalf("load leaf keypair: %v", err)
		}
		return pair, certFile, keyFile
	}

	serverCert, _, _ := signLeaf("broker", x509.ExtKeyUsageServerAuth, []net.IP{net.ParseIP("127.0.0.1")}, []string{"localhost"})
	_, clientCertFile, clientKeyFile := signLeaf("orders-client", x509.ExtKeyUsageClientAuth, nil, nil)

	return syntheticPKI{
		caFile:         caFile,
		clientCertFile: clientCertFile,
		clientKeyFile:  clientKeyFile,
		caPool:         caPool,
		serverCert:     serverCert,
	}
}

func TestLoadConfigAndTraceHeaderRoundTrip(t *testing.T) {
	env := map[string]string{
		"KAFKA_BROKERS":        "kafka-1:9092, kafka-2:9092",
		"KAFKA_CONSUMER_GROUP": "orders-cg",
	}
	l := config.NewLoaderWithLookup(mapLookup(env))
	cfg := LoadConfig(l, "fallback")
	if err := l.Err(); err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if len(cfg.Brokers) != 2 || cfg.ConsumerGroup != "orders-cg" {
		t.Fatalf("unexpected kafka config: %+v", cfg)
	}
	if cfg.AuthMode != AuthModeNone || cfg.TLS.Enabled {
		t.Fatalf("unexpected default auth/tls: auth=%q tls=%+v", cfg.AuthMode, cfg.TLS)
	}

	tel, err := obs.InitTelemetry(context.Background(), obs.TelemetryConfig{
		ServiceName: "kafka-test",
		SkipGlobals: true,
	})
	if err != nil {
		t.Fatalf("InitTelemetry: %v", err)
	}
	defer func() { _ = tel.Shutdown(context.Background()) }()

	prop := propagation.TraceContext{}
	ctx, span := tel.TracerProvider.Tracer("test").Start(context.Background(), "publish")
	defer span.End()

	origMsg := messaging.Message{MessageID: "uuid-1", Topic: "orders.events.v1", PartitionKey: "order-42", Payload: []byte("payload")}
	rec := messageToRecord(ctx, origMsg, prop)
	if string(rec.Key) != "order-42" {
		t.Fatalf("record key = %q, want order-42", string(rec.Key))
	}

	decoded := recordToMessage(context.Background(), rec, prop)
	if decoded.MessageID != "uuid-1" {
		t.Fatalf("decoded UUID = %q, want uuid-1", decoded.MessageID)
	}
	extractedSC := trace.SpanContextFromContext(decoded.Context())
	if extractedSC.TraceID() != span.SpanContext().TraceID() {
		t.Fatalf("trace_id mismatch: got %s, want %s", extractedSC.TraceID(), span.SpanContext().TraceID())
	}
}

func TestLoadConfigDualBackendMatrix(t *testing.T) {
	disposable := rand.Text()
	pwFile := filepath.Join(t.TempDir(), "sasl-pass")
	if err := os.WriteFile(pwFile, []byte(disposable+"\n"), 0o600); err != nil {
		t.Fatalf("write sasl password file: %v", err)
	}

	t.Run("aws msk iam defaults tls on and falls back to AWS_REGION", func(t *testing.T) {
		env := map[string]string{
			"KAFKA_BROKERS":   "b-1.orders.c1.kafka.eu-west-1.amazonaws.com:9098",
			"KAFKA_AUTH_MODE": "aws-msk-iam",
			"AWS_REGION":      "eu-west-1",
		}
		l := config.NewLoaderWithLookup(mapLookup(env))
		cfg := LoadConfig(l, "orders-worker")
		if err := l.Err(); err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		if cfg.AuthMode != AuthModeAWSMSKIAM || !cfg.TLS.Enabled || cfg.AWSRegion != "eu-west-1" {
			t.Fatalf("unexpected msk config: %+v", cfg)
		}
	})

	t.Run("in-cluster scram-sha-512 with password file and CA", func(t *testing.T) {
		env := map[string]string{
			"KAFKA_BROKERS":            "kafka.example.org:9093",
			"KAFKA_AUTH_MODE":          "scram-sha-512",
			"KAFKA_SASL_USERNAME":      "orders-svc",
			"KAFKA_SASL_PASSWORD_FILE": pwFile,
			"KAFKA_TLS_CA_FILE":        "/etc/kafka/ca.crt",
		}
		l := config.NewLoaderWithLookup(mapLookup(env))
		cfg := LoadConfig(l, "orders-worker")
		if err := l.Err(); err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		if cfg.AuthMode != AuthModeSCRAMSHA512 || !cfg.TLS.Enabled || cfg.SASLUsername != "orders-svc" || cfg.SASLPassword != disposable {
			t.Fatal("unexpected Strimzi SCRAM configuration")
		}
	})

	t.Run("validation errors", func(t *testing.T) {
		cases := []struct {
			name string
			env  map[string]string
			want string
		}{
			{
				name: "invalid auto-creation opt-in",
				env: map[string]string{
					"KAFKA_BROKERS":                   "kafka:9092",
					"KAFKA_ALLOW_AUTO_TOPIC_CREATION": "invalid",
				},
				want: "KAFKA_ALLOW_AUTO_TOPIC_CREATION",
			},
			{
				name: "Strimzi mTLS requires a client identity",
				env: map[string]string{
					"KAFKA_BROKERS":   "kafka.example.org:9093",
					"KAFKA_AUTH_MODE": "tls",
				},
				want: "KAFKA_TLS_CERT_FILE",
			},
			{
				name: "MSK IAM requires TLS",
				env: map[string]string{
					"KAFKA_BROKERS":     "broker.example.org:9098",
					"KAFKA_AUTH_MODE":   "aws-msk-iam",
					"KAFKA_TLS_ENABLED": "false",
				},
				want: "KAFKA_TLS_ENABLED",
			},
			{
				name: "unsupported auth mode",
				env: map[string]string{
					"KAFKA_BROKERS":   "kafka:9092",
					"KAFKA_AUTH_MODE": "plain",
				},
				want: "KAFKA_AUTH_MODE",
			},
			{
				name: "scram missing creds",
				env: map[string]string{
					"KAFKA_BROKERS":   "kafka:9093",
					"KAFKA_AUTH_MODE": "scram-sha-256",
				},
				want: "KAFKA_SASL_USERNAME",
			},
			{
				name: "mtls missing key file",
				env: map[string]string{
					"KAFKA_BROKERS":       "kafka:9093",
					"KAFKA_TLS_CERT_FILE": "/etc/kafka/client.crt",
				},
				want: "KAFKA_TLS_CERT_FILE",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				l := config.NewLoaderWithLookup(mapLookup(tc.env))
				_ = LoadConfig(l, "orders-worker")
				err := l.Err()
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("expected error containing %q, got %v", tc.want, err)
				}
			})
		}
	})
}

func TestBuildTLSConfigAndErrors(t *testing.T) {
	pki := generateSyntheticPKI(t)

	if cfg, err := buildTLSConfig(TLSConfig{Enabled: false}); err != nil || cfg != nil {
		t.Fatalf("expected nil tls config when disabled, got (%v, %v)", cfg, err)
	}

	sysCfg, err := buildTLSConfig(TLSConfig{Enabled: true})
	if err != nil || sysCfg == nil || sysCfg.MinVersion != tls.VersionTLS12 || sysCfg.RootCAs != nil {
		t.Fatalf("unexpected system-roots TLS config: (%+v, %v)", sysCfg, err)
	}

	mtlsCfg, err := buildTLSConfig(TLSConfig{
		Enabled:  true,
		CAFile:   pki.caFile,
		CertFile: pki.clientCertFile,
		KeyFile:  pki.clientKeyFile,
	})
	if err != nil {
		t.Fatalf("buildTLSConfig mTLS: %v", err)
	}
	if mtlsCfg.RootCAs == nil || len(mtlsCfg.Certificates) != 1 {
		t.Fatalf("expected RootCAs and 1 client cert, got %+v", mtlsCfg)
	}

	badCA := filepath.Join(t.TempDir(), "not-a-cert.pem")
	_ = os.WriteFile(badCA, []byte("not pem data"), 0o600)
	if _, err := buildTLSConfig(TLSConfig{Enabled: true, CAFile: badCA}); err == nil {
		t.Fatal("expected error for invalid CA PEM")
	}
	if _, err := buildTLSConfig(TLSConfig{Enabled: true, CAFile: filepath.Join(t.TempDir(), "missing.pem")}); err == nil {
		t.Fatal("expected error for missing CA file")
	}
	if _, err := buildTLSConfig(TLSConfig{Enabled: true, CertFile: pki.clientCertFile}); err == nil {
		t.Fatal("expected error when KeyFile is missing")
	}
}

func TestBuildSASLMechanismAWSMskIAM(t *testing.T) {
	var retrieveCalls atomic.Int32
	provider := aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
		retrieveCalls.Add(1)
		return aws.Credentials{
			AccessKeyID:     "synthetic-msk-access-key",
			SecretAccessKey: "synthetic-secret-key-for-msk-iam-test",
			SessionToken:    "synthetic-session-token",
		}, nil
	})

	mech, err := buildSASLMechanism(context.Background(), Config{
		AuthMode:         AuthModeAWSMSKIAM,
		AWSRegion:        "us-east-1",
		AWSCredsProvider: provider,
	})
	if err != nil {
		t.Fatalf("buildSASLMechanism aws-msk-iam: %v", err)
	}
	if mech.Name() != "AWS_MSK_IAM" {
		t.Fatalf("mechanism name = %q, want AWS_MSK_IAM", mech.Name())
	}
	_, payload, err := mech.Authenticate(context.Background(), "b-1.orders.c1.kafka.us-east-1.amazonaws.com:9098")
	if err != nil {
		t.Fatalf("Authenticate: %v", err)
	}
	if len(payload) == 0 || !strings.Contains(string(payload), "AWS4-HMAC-SHA256") {
		t.Fatalf("expected SigV4 payload from AWS_MSK_IAM, got %q", string(payload))
	}
	if retrieveCalls.Load() != 1 {
		t.Fatalf("expected 1 credentials retrieval, got %d", retrieveCalls.Load())
	}

	// Verify credential provider error propagation.
	failMech, err := buildSASLMechanism(context.Background(), Config{
		AuthMode: AuthModeAWSMSKIAM,
		AWSCredsProvider: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
			return aws.Credentials{}, errors.New("imds timeout")
		}),
	})
	if err != nil {
		t.Fatalf("buildSASLMechanism failing provider: %v", err)
	}
	if _, _, err := failMech.Authenticate(context.Background(), "b-1.orders.c1.kafka.us-east-1.amazonaws.com:9098"); err == nil || !strings.Contains(err.Error(), "imds timeout") {
		t.Fatalf("expected credentials error, got %v", err)
	}
}

func TestPublisherTopicCreation(t *testing.T) {
	for _, tc := range []struct {
		name         string
		topic        string
		optIn        bool
		brokerDenies bool
		wantHint     string
	}{
		{name: "missing by default", topic: "orders.dlq", wantHint: "KAFKA_ALLOW_AUTO_TOPIC_CREATION=true"},
		{name: "existing by default", topic: "orders"},
		{name: "missing with opt-in", topic: "orders.dlq", optIn: true},
		{name: "existing with opt-in", topic: "orders", optIn: true},
		{name: "broker denies opt-in", topic: "orders.dlq", optIn: true, brokerDenies: true, wantHint: "broker"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			opts := []kfake.Opt{kfake.NumBrokers(1), kfake.DefaultNumPartitions(1), kfake.SeedTopics(1, "orders")}
			if !tc.brokerDenies {
				opts = append(opts, kfake.AllowAutoTopicCreation())
			}
			cluster := kfake.MustCluster(opts...)
			defer cluster.Close()
			env := map[string]string{"KAFKA_BROKERS": cluster.ListenAddrs()[0]}
			if tc.optIn {
				env["KAFKA_ALLOW_AUTO_TOPIC_CREATION"] = "true"
			}
			l := config.NewLoaderWithLookup(mapLookup(env))
			cfg := LoadConfig(l, "orders")
			if err := l.Err(); err != nil {
				t.Fatal(err)
			}
			if cfg.AllowAutoTopicCreation != tc.optIn {
				t.Fatalf("AllowAutoTopicCreation = %t, want %t", cfg.AllowAutoTopicCreation, tc.optIn)
			}
			pub, err := NewPublisher(cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer pub.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			err = pub.Publish(ctx, messaging.Message{Topic: tc.topic, MessageID: "id", Payload: []byte("order")})
			if tc.wantHint != "" {
				if !errors.Is(err, kerr.UnknownTopicOrPartition) || !strings.Contains(err.Error(), tc.topic) ||
					!strings.Contains(err.Error(), "provision") || !strings.Contains(err.Error(), tc.wantHint) {
					t.Fatalf("want missing topic %q and provisioning advice including %q, got %v", tc.topic, tc.wantHint, err)
				}
				if cluster.TopicInfo(tc.topic) != nil {
					t.Fatalf("unexpectedly created %q", tc.topic)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if p := cluster.PartitionInfo(tc.topic, 0); p == nil || p.HighWatermark != 1 {
				t.Fatalf("expected one record on %q, got %+v", tc.topic, p)
			}
		})
	}
}

func TestPublisherSubscriberParityOverTLSAndSASL(t *testing.T) {
	pki := generateSyntheticPKI(t)

	runRoundTrip := func(t *testing.T, serverOpts []kfake.Opt, cfg Config) {
		t.Helper()
		cluster, err := kfake.NewCluster(append([]kfake.Opt{
			kfake.NumBrokers(1),
			kfake.SeedTopics(1, "orders.events.v1"),
		}, serverOpts...)...)
		if err != nil {
			t.Fatalf("kfake.NewCluster: %v", err)
		}
		defer cluster.Close()

		cfg.Brokers = cluster.ListenAddrs()
		cfg.ConsumerGroup = "orders-test-cg"
		cfg.ClientID = "orders-test"
		cfg.Logger = obs.NewLogger("error", "json", io.Discard)

		pub, err := NewPublisher(cfg)
		if err != nil {
			t.Fatalf("NewPublisher: %v", err)
		}
		defer func() { _ = pub.Close() }()

		sub, err := NewSubscriber(cfg)
		if err != nil {
			t.Fatalf("NewSubscriber: %v", err)
		}
		defer func() { _ = sub.Close() }()

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		if err := pub.Ready(ctx); err != nil {
			t.Fatalf("pub.Ready: %v", err)
		}

		msgCh, err := sub.Subscribe(ctx, "orders.events.v1")
		if err != nil {
			t.Fatalf("sub.Subscribe: %v", err)
		}

		if err := PublishProto(ctx, pub, "orders.events.v1", "ord-99", wrapperspb.String("dual-backend-ok")); err != nil {
			t.Fatalf("PublishProto: %v", err)
		}

		select {
		case msg := <-msgCh:
			msg.Ack()
			var ev wrapperspb.StringValue
			if err := ProtoHandler(func() *wrapperspb.StringValue { return &ev }, func(_ context.Context, _ *wrapperspb.StringValue) error {
				return nil
			})(msg.Context(), msg.Message); err != nil {
				t.Fatalf("unmarshal received event: %v", err)
			}
			if ev.GetValue() != "dual-backend-ok" {
				t.Fatalf("got payload %q, want dual-backend-ok", ev.GetValue())
			}
		case <-ctx.Done():
			t.Fatal("timed out waiting for message from subscriber")
		}
	}

	t.Run("mTLS", func(t *testing.T) {
		serverTLS := &tls.Config{
			MinVersion:   tls.VersionTLS12,
			Certificates: []tls.Certificate{pki.serverCert},
			ClientCAs:    pki.caPool,
			ClientAuth:   tls.RequireAndVerifyClientCert,
		}
		for _, mode := range []AuthMode{AuthModeNone, AuthModeTLS} {
			t.Run(string(mode), func(t *testing.T) {
				l := config.NewLoaderWithLookup(mapLookup(map[string]string{
					"KAFKA_BROKERS":       "kafka.example.org:9093",
					"KAFKA_AUTH_MODE":     string(mode),
					"KAFKA_TLS_CA_FILE":   pki.caFile,
					"KAFKA_TLS_CERT_FILE": pki.clientCertFile,
					"KAFKA_TLS_KEY_FILE":  pki.clientKeyFile,
				}))
				cfg := LoadConfig(l, "orders-worker")
				if err := l.Err(); err != nil {
					t.Fatalf("load Strimzi mTLS configuration: %v", err)
				}
				runRoundTrip(t, []kfake.Opt{kfake.TLS(serverTLS)}, cfg)
			})
		}
	})

	t.Run("TLS with SCRAM-SHA-256", func(t *testing.T) {
		password := rand.Text()
		serverTLS := &tls.Config{
			MinVersion:   tls.VersionTLS12,
			Certificates: []tls.Certificate{pki.serverCert},
		}
		runRoundTrip(t, []kfake.Opt{
			kfake.TLS(serverTLS),
			kfake.EnableSASL(),
			kfake.Superuser("SCRAM-SHA-256", "orders-user", password),
		}, Config{
			TLS:          TLSConfig{Enabled: true, CAFile: pki.caFile},
			AuthMode:     AuthModeSCRAMSHA256,
			SASLUsername: "orders-user",
			SASLPassword: password,
		})
	})

	t.Run("TLS with SCRAM-SHA-512", func(t *testing.T) {
		password := rand.Text()
		serverTLS := &tls.Config{
			MinVersion:   tls.VersionTLS12,
			Certificates: []tls.Certificate{pki.serverCert},
		}
		runRoundTrip(t, []kfake.Opt{
			kfake.TLS(serverTLS),
			kfake.EnableSASL(),
			kfake.Superuser("SCRAM-SHA-512", "orders-user", password),
		}, Config{
			TLS:          TLSConfig{Enabled: true, CAFile: pki.caFile},
			AuthMode:     AuthModeSCRAMSHA512,
			SASLUsername: "orders-user",
			SASLPassword: password,
		})
	})

	t.Run("both publisher and subscriber reject invalid auth/tls eagerly", func(t *testing.T) {
		badCfg := Config{
			Brokers:       []string{"127.0.0.1:9093"},
			ConsumerGroup: "orders-cg",
			AuthMode:      AuthModeSCRAMSHA256,
		}
		if _, err := NewPublisher(badCfg); err == nil {
			t.Fatal("expected NewPublisher to fail on missing SCRAM credentials")
		}
		if _, err := NewSubscriber(badCfg); err == nil {
			t.Fatal("expected NewSubscriber to fail on missing SCRAM credentials")
		}
	})
}

func TestWorkerProtoHandlerRetryAndPoisonQueue(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	logger := obs.NewLogger("error", "json", io.Discard)
	cluster := kfake.MustCluster(kfake.NumBrokers(1), kfake.SeedTopics(1, "orders.created", "orders.broken", "orders.dlq"))
	defer cluster.Close()
	cfg := Config{Brokers: cluster.ListenAddrs(), ConsumerGroup: "orders", Logger: logger}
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
	dlq, err := NewSubscriber(Config{Brokers: cluster.ListenAddrs(), ConsumerGroup: "parked"})
	if err != nil {
		t.Fatal(err)
	}
	defer dlq.Close()
	dlqSub, err := dlq.Subscribe(ctx, "orders.dlq")
	if err != nil {
		t.Fatalf("subscribe dlq: %v", err)
	}

	worker, err := NewWorker(WorkerConfig{
		Name:                 "test-worker",
		Logger:               logger,
		MaxRetries:           1,
		InitialRetryInterval: 10 * time.Millisecond,
		PoisonQueueTopic:     "orders.dlq",
		PoisonQueuePublisher: pub,
	})
	if err != nil {
		t.Fatalf("NewWorker: %v", err)
	}

	gotCh := make(chan string, 1)
	if err := worker.AddConsumerHandler(
		"ok-handler",
		"orders.created",
		sub,
		ProtoHandler(
			func() *wrapperspb.StringValue { return &wrapperspb.StringValue{} },
			func(_ context.Context, ev *wrapperspb.StringValue) error {
				gotCh <- ev.GetValue()
				return nil
			},
		),
	); err != nil {
		t.Fatal(err)
	}

	var attempts atomic.Int32
	if err := worker.AddConsumerHandler(
		"fail-handler",
		"orders.broken",
		sub,
		ProtoHandler(
			func() *wrapperspb.StringValue { return &wrapperspb.StringValue{} },
			func(_ context.Context, _ *wrapperspb.StringValue) error {
				attempts.Add(1)
				return errors.New("permanent failure")
			},
		),
	); err != nil {
		t.Fatal(err)
	}

	if err := worker.Start(ctx); err != nil {
		t.Fatalf("worker.Start: %v", err)
	}
	defer func() { _ = worker.Stop(ctx) }()

	if err := worker.Ready(ctx); err != nil {
		t.Fatalf("expected worker Ready: %v", err)
	}

	if err := PublishProto(ctx, pub, "orders.created", "ord-1", wrapperspb.String("hello-proto")); err != nil {
		t.Fatalf("PublishProto ok: %v", err)
	}
	select {
	case v := <-gotCh:
		if v != "hello-proto" {
			t.Fatalf("got %q, want hello-proto", v)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for proto event")
	}

	if err := PublishProto(ctx, pub, "orders.broken", "ord-2", wrapperspb.String("bad")); err != nil {
		t.Fatalf("PublishProto broken: %v", err)
	}
	select {
	case dlqMsg := <-dlqSub:
		if dlqMsg == nil || dlqMsg.PartitionKey != "ord-2" || dlqMsg.MessageID == "" ||
			dlqMsg.Headers["proto_type"] != "google.protobuf.StringValue" ||
			dlqMsg.Headers["reason_poisoned"] != "permanent failure" || string(dlqMsg.Payload) != "\x0a\x03bad" {
			t.Fatalf("unexpected DLQ event: %+v", dlqMsg)
		}
		dlqMsg.Ack()
		if attempts.Load() != 2 {
			t.Fatalf("expected initial attempt + retry (2), got %d", attempts.Load())
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for poison queue message")
	}
}
