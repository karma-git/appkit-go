package obs

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/karma-git/appkit-go/appkit/internal/background"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	otelprom "go.opentelemetry.io/otel/exporters/prometheus"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.34.0"
)

// TelemetryConfig configures an application-owned OpenTelemetry SDK.
type TelemetryConfig struct {
	ServiceName    string
	ServiceVersion string
	OTLPEndpoint   string
	OTLPInsecure   bool
	// SkipGlobals leaves the host's providers and propagator untouched.
	SkipGlobals bool
}

// Telemetry owns only the SDKs it creates. Registry is available immediately
// for wiring the admin server. Read the providers after successful Start.
type Telemetry struct {
	TracerProvider *sdktrace.TracerProvider
	MeterProvider  *sdkmetric.MeterProvider
	Registry       *prometheus.Registry

	cfg            TelemetryConfig
	mu             sync.Mutex
	closeProviders func(context.Context) error
	done           chan struct{}
	stopErr        error
}

// NewTelemetry prepares an optional component for appkit.Options.Telemetry.
// No exporter starts or global changes until the app runs.
func NewTelemetry(cfg TelemetryConfig) *Telemetry {
	reg := prometheus.NewRegistry()
	reg.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
	)
	return &Telemetry{cfg: cfg, Registry: reg}
}

// InitTelemetry starts the SDK eagerly for callers that need providers before
// Run. Arrange one Shutdown, for example via appkit.Options.FinalizeTelemetry.
func InitTelemetry(ctx context.Context, cfg TelemetryConfig) (*Telemetry, error) {
	t := NewTelemetry(cfg)
	if err := t.Start(ctx); err != nil {
		return nil, err
	}
	return t, nil
}

func (*Telemetry) Name() string { return "telemetry" }

// Start installs providers only after both SDKs are ready.
func (t *Telemetry) Start(ctx context.Context) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.Registry == nil {
		return errors.New("telemetry requires a registry from NewTelemetry")
	}
	if t.closeProviders != nil || t.done != nil {
		return errors.New("telemetry already started or stopped")
	}
	cfg := t.cfg
	res := resource.NewSchemaless(
		semconv.ServiceName(cfg.ServiceName),
		semconv.ServiceVersion(cfg.ServiceVersion),
	)
	traceOpts := []sdktrace.TracerProviderOption{sdktrace.WithResource(res)}
	if cfg.OTLPEndpoint != "" {
		expOpts := []otlptracegrpc.Option{otlptracegrpc.WithEndpoint(cfg.OTLPEndpoint)}
		if cfg.OTLPInsecure {
			expOpts = append(expOpts, otlptracegrpc.WithInsecure())
		}
		exporter, err := otlptracegrpc.New(ctx, expOpts...)
		if err != nil {
			return fmt.Errorf("create otlp trace exporter: %w", err)
		}
		traceOpts = append(traceOpts, sdktrace.WithBatcher(exporter))
	}
	tp := sdktrace.NewTracerProvider(traceOpts...)
	promExp, err := otelprom.New(otelprom.WithRegisterer(t.Registry))
	if err != nil {
		cleanup, cancel := context.WithTimeout(context.Background(), defaultShutdownTimeout)
		defer cancel()
		return errors.Join(fmt.Errorf("create prometheus exporter: %w", err), tp.Shutdown(cleanup))
	}
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithResource(res), sdkmetric.WithReader(promExp))
	t.TracerProvider, t.MeterProvider = tp, mp
	t.closeProviders = func(ctx context.Context) error {
		return shutdownProviders(ctx, tp, mp)
	}
	if !cfg.SkipGlobals {
		otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(
			propagation.TraceContext{},
			propagation.Baggage{},
		))
		otel.SetTracerProvider(tp)
		otel.SetMeterProvider(mp)
	}
	return nil
}

const defaultShutdownTimeout = 2 * time.Second

// Shutdown gives standalone callers a fresh two-second window if ctx is
// canceled, expired or unbounded. Otherwise it preserves the supplied deadline.
func (t *Telemetry) Shutdown(ctx context.Context) error {
	deadline, ok := ctx.Deadline()
	if !ok || ctx.Err() != nil || !time.Now().Before(deadline) {
		deadline = time.Now().Add(defaultShutdownTimeout)
	}
	cleanup, cancel := context.WithDeadline(context.WithoutCancel(ctx), deadline)
	defer cancel()
	return t.Stop(cleanup)
}

// Stop uses the app's reserved deadline, even when the total grace period is
// already exhausted. Concurrent calls wait for the same cleanup.
func (t *Telemetry) Stop(ctx context.Context) error {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, defaultShutdownTimeout)
		defer cancel()
	}
	t.mu.Lock()
	if t.done == nil {
		t.done = make(chan struct{})
		go func() {
			defer close(t.done)
			if t.closeProviders != nil {
				t.stopErr = t.closeProviders(ctx)
			}
		}()
	}
	done := t.done
	t.mu.Unlock()
	select {
	case <-done:
		return t.stopErr
	case <-ctx.Done():
		return ctx.Err()
	}
}

func shutdownProviders(ctx context.Context, tp *sdktrace.TracerProvider, mp *sdkmetric.MeterProvider) error {
	// Prometheus scrapes while the admin server is live. There is no final
	// push to force. Release the reader independently of a slow trace export.
	metrics := make(chan error, 1)
	go func() { metrics <- mp.Shutdown(ctx) }()

	// Leave time for processor shutdown even if the exporter stalls. Passing
	// an expired context to the SDK can skip processor shutdown altogether.
	deadline, _ := ctx.Deadline()
	flush, cancel := context.WithTimeout(ctx, time.Until(deadline)/2)
	flushErr := background.Close(flush, func() error { return tp.ForceFlush(flush) })
	cancel()
	var errs []error
	if flushErr != nil {
		errs = append(errs, fmt.Errorf("flush traces: %w", flushErr))
	}
	if err := tp.Shutdown(ctx); err != nil {
		errs = append(errs, fmt.Errorf("shut down tracer provider: %w", err))
	}
	if err := <-metrics; err != nil {
		errs = append(errs, fmt.Errorf("shut down meter provider: %w", err))
	}
	return errors.Join(errs...)
}
