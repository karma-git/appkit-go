package obs

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/karma-git/appkit-go/appkit"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

func counter(t *testing.T, mp metric.MeterProvider) metric.Int64Counter {
	t.Helper()
	c, err := mp.Meter("test").Int64Counter("operations")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func checkScrape(t *testing.T, tel *Telemetry, want float64) {
	t.Helper()
	families, err := tel.Registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	var got float64
	for _, f := range families {
		if f.GetName() == "operations_total" {
			for _, m := range f.Metric {
				got += m.GetCounter().GetValue()
			}
		}
	}
	if got != want {
		t.Fatalf("scraped operations = %v, want %v", got, want)
	}
}

// The first global installation delegates existing instruments exactly once.
// Restoring old providers between tests cannot reset this process-wide state.
func TestGlobalProviders(t *testing.T) {
	if os.Getenv("APPKIT_OTEL_CHILD") != "1" {
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestGlobalProviders$")
		cmd.Env = append(os.Environ(), "APPKIT_OTEL_CHILD=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("global provider test: %v\n%s", err, out)
		}
		return
	}
	ctx := t.Context()
	install := func(skip bool) (*Telemetry, *tracetest.SpanRecorder) {
		tel, err := InitTelemetry(ctx, TelemetryConfig{SkipGlobals: skip})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := tel.Shutdown(ctx); err != nil {
				t.Error(err)
			}
		})
		rec := tracetest.NewSpanRecorder()
		tel.TracerProvider.RegisterSpanProcessor(rec)
		return tel, rec
	}
	record := func(tr trace.Tracer, c metric.Int64Counter, name string) {
		_, span := tr.Start(ctx, name)
		c.Add(ctx, 1)
		span.End()
	}

	early, earlyCount := otel.Tracer("test"), counter(t, otel.GetMeterProvider())
	record(early, earlyCount, "before")
	first, rec := install(false)
	late, lateCount := otel.Tracer("test"), counter(t, otel.GetMeterProvider())
	record(early, earlyCount, "early")
	record(late, lateCount, "late")
	if spans := rec.Ended(); len(spans) != 2 || spans[0].Name() != "early" || spans[1].Name() != "late" {
		t.Fatalf("first installation: %v", spans)
	}
	checkScrape(t, first, 2)

	second, next := install(false)
	record(early, earlyCount, "early-again")
	record(late, lateCount, "late-again")
	record(otel.Tracer("test"), counter(t, otel.GetMeterProvider()), "new")
	if len(rec.Ended()) != 4 || len(next.Ended()) != 1 || next.Ended()[0].Name() != "new" {
		t.Fatalf("after replacement: first=%v second=%v", rec.Ended(), next.Ended())
	}
	checkScrape(t, first, 4)
	checkScrape(t, second, 1)
	if err := first.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	checkScrape(t, first, 0)

	host := &propagation.TraceContext{}
	otel.SetTextMapPropagator(host)
	checkHost := func() {
		t.Helper()
		if otel.GetTracerProvider() != second.TracerProvider || otel.GetMeterProvider() != second.MeterProvider || otel.GetTextMapPropagator() != host {
			t.Fatal("SkipGlobals changed host telemetry")
		}
	}
	private, local := install(true)
	checkHost()
	record(private.TracerProvider.Tracer("test"), counter(t, private.MeterProvider), "private")
	checkScrape(t, private, 1)
	if err := private.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	checkHost()
	record(otel.Tracer("test"), counter(t, otel.GetMeterProvider()), "host")
	if len(local.Ended()) != 1 || len(next.Ended()) != 2 {
		t.Fatal("unexpected provider after private shutdown")
	}
	checkScrape(t, second, 2)
}

type testExporter struct {
	export  func(context.Context, []sdktrace.ReadOnlySpan) error
	release <-chan struct{}
	stops   atomic.Int32
	stopErr error
}

func (e *testExporter) ExportSpans(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
	return e.export(ctx, spans)
}

func (e *testExporter) Shutdown(context.Context) error {
	e.stops.Add(1)
	if e.release != nil {
		<-e.release // Deliberately ignore the shutdown deadline.
	}
	return e.stopErr
}

type instrumentedService struct {
	tel      *Telemetry
	exporter sdktrace.SpanExporter
	run      context.Context
}

func (*instrumentedService) Name() string { return "service" }

func (s *instrumentedService) Start(ctx context.Context) error {
	if s.tel.TracerProvider == nil || s.tel.MeterProvider == nil {
		return errors.New("telemetry did not start first")
	}
	s.run = ctx
	s.tel.TracerProvider.RegisterSpanProcessor(sdktrace.NewBatchSpanProcessor(s.exporter, sdktrace.WithBatchTimeout(time.Hour)))
	return nil
}

func (s *instrumentedService) Stop(context.Context) error {
	if s.run.Err() == nil {
		return errors.New("expected canceled run context")
	}
	_, span := s.tel.TracerProvider.Tracer("service").Start(s.run, "stopping")
	span.End()
	return nil
}

func TestFinalExport(t *testing.T) {
	for _, mode := range []string{"record", "fail", "stuck"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				tel := NewTelemetry(TelemetryConfig{SkipGlobals: true})
				app := appkit.New(appkit.Options{
					Signals: []os.Signal{}, Telemetry: tel, ShutdownTimeout: 10 * time.Second, TelemetryTimeout: 2 * time.Second,
				})
				release := make(chan struct{})
				exported := make(chan string, 1)
				failure := errors.New("export failed")
				exp := &testExporter{export: func(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
					if ctx.Err() != nil || len(spans) != 1 {
						t.Errorf("export context = %v, spans = %d", ctx.Err(), len(spans))
						return ctx.Err()
					}
					exported <- spans[0].Name()
					switch mode {
					case "fail":
						return failure
					case "stuck":
						<-ctx.Done()
						return ctx.Err()
					}
					return nil
				}}
				if mode == "stuck" {
					exp.release = release
				}
				app.Register(&instrumentedService{tel: tel, exporter: exp})
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				result := make(chan error, 1)
				go func() { result <- app.Run(ctx) }()
				synctest.Wait()
				if ok, checks := app.CheckReadiness(ctx); !ok || len(checks) != 1 || !checks[0].Optional || !checks[0].OK {
					t.Fatalf("readiness = %v, %v", ok, checks)
				}
				start := time.Now()
				cancel()
				err := <-result
				// Even a blocked trace shutdown must not strand the reader.
				if _, ok := tel.MeterProvider.Meter("after-stop").(metricnoop.Meter); !ok {
					t.Error("meter provider still active")
				}
				close(release)
				synctest.Wait()
				if len(exported) != 1 || <-exported != "stopping" || exp.stops.Load() != 1 {
					t.Fatalf("missing final span or duplicate shutdown: stops=%d, err=%v", exp.stops.Load(), err)
				}
				switch mode {
				case "record":
					if err != nil {
						t.Fatal(err)
					}
				case "fail":
					if !errors.Is(err, failure) {
						t.Fatalf("missing export error: %v", err)
					}
				case "stuck":
					if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != 2*time.Second {
						t.Fatalf("elapsed=%v err=%v", time.Since(start), err)
					}
				}
			})
		})
	}
}

func TestStandaloneShutdownOnce(t *testing.T) {
	for _, mode := range []string{"canceled", "expired"} {
		t.Run(mode, func(t *testing.T) {
			tel, err := InitTelemetry(t.Context(), TelemetryConfig{SkipGlobals: true})
			if err != nil {
				t.Fatal(err)
			}
			var exported atomic.Int32
			exp := &testExporter{export: func(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
				exported.Add(int32(len(spans)))
				if _, ok := ctx.Deadline(); !ok || ctx.Err() != nil {
					t.Errorf("missing fresh export budget: %v", ctx)
				}
				return nil
			}}
			tel.TracerProvider.RegisterSpanProcessor(sdktrace.NewBatchSpanProcessor(exp))
			_, span := tel.TracerProvider.Tracer("test").Start(t.Context(), "last")
			span.End()
			counter(t, tel.MeterProvider).Add(t.Context(), 1)
			checkScrape(t, tel, 1)
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			if mode == "expired" {
				ctx, cancel = context.WithTimeout(t.Context(), 0)
				defer cancel()
			}
			var group sync.WaitGroup
			for range 8 {
				group.Go(func() {
					if err := tel.Shutdown(ctx); err != nil {
						t.Error(err)
					}
				})
			}
			group.Wait()
			if exported.Load() != 1 || exp.stops.Load() != 1 {
				t.Fatalf("exported spans = %d, shutdown calls = %d", exported.Load(), exp.stops.Load())
			}
			checkScrape(t, tel, 0)
		})
	}
}

type failingReader struct {
	sdkmetric.Reader
	err error
}

func (r failingReader) Shutdown(ctx context.Context) error {
	return errors.Join(r.Reader.Shutdown(ctx), r.err)
}

func TestBothProviderErrors(t *testing.T) {
	traceErr, meterErr := errors.New("tracer"), errors.New("meter")
	tp := sdktrace.NewTracerProvider(sdktrace.WithBatcher(&testExporter{stopErr: traceErr}))
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(failingReader{sdkmetric.NewManualReader(), meterErr}))
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if err := shutdownProviders(ctx, tp, mp); !errors.Is(err, traceErr) || !errors.Is(err, meterErr) {
		t.Fatalf("missing shutdown failures: %v", err)
	}
}
