package s3

import (
	"context"

	"github.com/aws/smithy-go/middleware"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
)

// Instrument operations rather than URLs: object keys, credentials and signed
// query strings must never become metric labels or span attributes.
func instrument(tp trace.TracerProvider, mp metric.MeterProvider) func(*middleware.Stack) error {
	if tp == nil {
		tp = otel.GetTracerProvider()
	}
	if mp == nil {
		mp = otel.GetMeterProvider()
	}
	tracer := tp.Tracer("appkit/s3")
	counter, _ := mp.Meter("appkit/s3").Int64Counter("appkit_s3_requests")
	mw := middleware.InitializeMiddlewareFunc("AppkitTelemetry", func(ctx context.Context, in middleware.InitializeInput, next middleware.InitializeHandler) (middleware.InitializeOutput, middleware.Metadata, error) {
		op := middleware.GetOperationName(ctx)
		ctx, span := tracer.Start(ctx, "s3."+op)
		defer span.End()
		out, meta, err := next.HandleInitialize(ctx, in)
		counter.Add(ctx, 1, metric.WithAttributes(attribute.String("operation", op), attribute.Bool("failed", err != nil)))
		return out, meta, err
	})
	return func(stack *middleware.Stack) error {
		return stack.Initialize.Add(mw, middleware.Before)
	}
}
