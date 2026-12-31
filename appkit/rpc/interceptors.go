package rpc

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"time"

	"buf.build/go/protovalidate"
	"connectrpc.com/connect/v2"
	"google.golang.org/protobuf/proto"
)

// AuthFunc authenticates an incoming RPC call and returns a potentially enriched context.
// Return a *connect.Error with connect.CodeUnauthenticated or connect.CodePermissionDenied
// to reject the call.
type AuthFunc func(ctx context.Context, spec connect.Spec) (context.Context, error)

// RecoveryInterceptor catches panics in RPC handlers and converts them to CodeInternal.
func RecoveryInterceptor(logger *slog.Logger) connect.ServerInterceptor {
	if logger == nil {
		logger = slog.Default()
	}
	return func(next connect.ServerFunc) connect.ServerFunc {
		return func(ctx context.Context, spec connect.Spec, stream connect.ServerStream) (retErr error) {
			defer func() {
				if rec := recover(); rec != nil {
					logger.ErrorContext(ctx, "rpc handler panicked",
						slog.String("procedure", spec.Procedure),
						slog.Any("panic", rec),
						slog.String("stack", string(debug.Stack())),
					)
					retErr = NewError(connect.CodeInternal, "appkit.rpc", "INTERNAL_PANIC", "internal server error")
				}
			}()
			return next(ctx, spec, stream)
		}
	}
}

// LoggingInterceptor emits structured, trace-correlated access logs for each RPC.
func LoggingInterceptor(logger *slog.Logger) connect.ServerInterceptor {
	if logger == nil {
		logger = slog.Default()
	}
	return func(next connect.ServerFunc) connect.ServerFunc {
		return func(ctx context.Context, spec connect.Spec, stream connect.ServerStream) error {
			start := time.Now()
			err := next(ctx, spec, stream)
			duration := time.Since(start)

			attrs := []slog.Attr{
				slog.String("procedure", spec.Procedure),
				slog.Float64("duration_ms", float64(duration.Microseconds())/1000.0),
			}
			if err != nil {
				code := connect.CodeOf(err)
				attrs = append(attrs, slog.String("code", code.String()), slog.Any("error", err))
				if info, ok := ErrorInfoOf(err); ok {
					attrs = append(attrs, slog.String("error_reason", info.GetReason()))
				}
				if code == connect.CodeInternal || code == connect.CodeUnknown || code == connect.CodeDataLoss {
					logger.LogAttrs(ctx, slog.LevelError, "rpc call failed", attrs...)
				} else {
					logger.LogAttrs(ctx, slog.LevelWarn, "rpc call rejected", attrs...)
				}
				return err
			}

			attrs = append(attrs, slog.String("code", "ok"))
			logger.LogAttrs(ctx, slog.LevelInfo, "rpc call succeeded", attrs...)
			return nil
		}
	}
}

// AuthInterceptor invokes fn before executing the RPC handler.
func AuthInterceptor(fn AuthFunc) connect.ServerInterceptor {
	return func(next connect.ServerFunc) connect.ServerFunc {
		return func(ctx context.Context, spec connect.Spec, stream connect.ServerStream) error {
			if fn == nil {
				return next(ctx, spec, stream)
			}
			authCtx, err := fn(ctx, spec)
			if err != nil {
				var ce *connect.Error
				if errors.As(err, &ce) {
					return ce
				}
				return NewError(connect.CodeUnauthenticated, "appkit.rpc", "UNAUTHENTICATED", err.Error())
			}
			return next(authCtx, spec, stream)
		}
	}
}

type validatingStream struct {
	connect.ServerStream
	validator protovalidate.Validator
}

func (s *validatingStream) Receive(msg any) error {
	if err := s.ServerStream.Receive(msg); err != nil {
		return err
	}
	pm, ok := msg.(proto.Message)
	if !ok {
		return nil
	}
	if err := s.validator.Validate(pm); err != nil {
		return NewError(
			connect.CodeInvalidArgument,
			"appkit.rpc",
			"VALIDATION_FAILED",
			err.Error(),
		)
	}
	return nil
}

// ValidateInterceptor validates every incoming Protobuf request message with protovalidate.
func ValidateInterceptor() (connect.ServerInterceptor, error) {
	v, err := protovalidate.New()
	if err != nil {
		return nil, fmt.Errorf("init protovalidate: %w", err)
	}
	return func(next connect.ServerFunc) connect.ServerFunc {
		return func(ctx context.Context, spec connect.Spec, stream connect.ServerStream) error {
			return next(ctx, spec, &validatingStream{
				ServerStream: stream,
				validator:    v,
			})
		}
	}, nil
}
