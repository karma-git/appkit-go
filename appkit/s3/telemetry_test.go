package s3

import (
	"context"
	"os"
	"os/exec"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
)

func TestBorrowedProviders(t *testing.T) {
	if os.Getenv("APPKIT_S3_OTEL_CHILD") != "1" {
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestBorrowedProviders$")
		cmd.Env = append(os.Environ(), "APPKIT_S3_OTEL_CHILD=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("provider selection: %v\n%s", err, out)
		}
		return
	}
	ctx := t.Context()
	providers := func() (*sdktrace.TracerProvider, *sdkmetric.MeterProvider, *tracetest.SpanRecorder, *sdkmetric.ManualReader) {
		rec := tracetest.NewSpanRecorder()
		reader := sdkmetric.NewManualReader()
		tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
		mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
		t.Cleanup(func() {
			if err := tp.Shutdown(context.Background()); err != nil {
				t.Error(err)
			}
			if err := mp.Shutdown(context.Background()); err != nil {
				t.Error(err)
			}
		})
		return tp, mp, rec, reader
	}
	hostTP, hostMP, hostSpans, hostReader := providers()
	otel.SetTracerProvider(hostTP)
	otel.SetMeterProvider(hostMP)
	tp, mp, spans, reader := providers()
	request := func(tracer trace.TracerProvider, meter metric.MeterProvider) {
		t.Helper()
		c, err := NewClient(ctx, Config{
			Bucket: "files", Region: "us-east-1", PresignTTL: time.Minute,
			AccessKeyID: t.Name(), SecretAccessKey: t.Name(), TracerProvider: tracer, MeterProvider: meter,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.PresignGet(ctx, "key"); err != nil {
			t.Fatal(err)
		}
		if err := c.Stop(ctx); err != nil {
			t.Fatal(err)
		}
	}
	check := func(rec *tracetest.SpanRecorder, r *sdkmetric.ManualReader, wantSpans int, wantRequests int64) {
		t.Helper()
		if got := len(rec.Ended()); got != wantSpans {
			t.Fatalf("spans = %d, want %d", got, wantSpans)
		}
		var rm metricdata.ResourceMetrics
		if err := r.Collect(ctx, &rm); err != nil {
			t.Fatal(err)
		}
		var got int64
		for _, scope := range rm.ScopeMetrics {
			for _, m := range scope.Metrics {
				if m.Name == "appkit_s3_requests" {
					for _, point := range m.Data.(metricdata.Sum[int64]).DataPoints {
						got += point.Value
					}
				}
			}
		}
		if got != wantRequests {
			t.Fatalf("requests = %d, want %d", got, wantRequests)
		}
	}

	request(nil, nil)
	check(hostSpans, hostReader, 1, 1)
	request(tp, mp)
	check(spans, reader, 1, 1)
	request(tracenoop.NewTracerProvider(), metricnoop.NewMeterProvider())
	check(hostSpans, hostReader, 1, 1)
	check(spans, reader, 1, 1)

	// A later client can still use both sets of providers after Stop.
	request(tp, nil)
	request(nil, mp)
	check(hostSpans, hostReader, 2, 2)
	check(spans, reader, 2, 2)
}
