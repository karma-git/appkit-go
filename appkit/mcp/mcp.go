// Package mcp provides a Protobuf/Connect MCP adapter for Streamable HTTP.
// It depends on Protobuf and protovalidate. Register tools through
// [RegisterProtoTool], which checks [ServerConfig.AuthScopes] before calling
// the handler and denies the call if authorization is missing or fails.
//
// REST/JSON services without Protobuf should use github.com/modelcontextprotocol/go-sdk
// directly and mount its StreamableHTTPHandler on appkit/httpserver with their
// own authentication and tool authorization.
package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"buf.build/go/protovalidate"
	"connectrpc.com/connect/v2"
	"github.com/karma-git/appkit-go/appkit/internal/background"
	"github.com/karma-git/appkit-go/appkit/rpc"
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

const (
	// ErrorDomain is the AIP-193 error domain emitted by appkit/mcp.
	ErrorDomain = "appkit.mcp"

	// ReasonAuthNotConfigured is emitted when MCP authorization is not configured
	// and a request or tool invocation is rejected fail-closed.
	ReasonAuthNotConfigured = "AUTH_NOT_CONFIGURED"
)

// ErrAuthNotConfigured indicates that MCP authorization has not been configured.
var ErrAuthNotConfigured = errors.New("mcp authorization is not configured (fail-closed)")

// AuthScopeFunc validates whether the caller in ctx is authorized to invoke toolName
// with the declared requiredScopes (from appkit.mcp.v1.tool.scopes).
//
// If AuthScopes is nil, every tool invocation is denied.
type AuthScopeFunc func(ctx context.Context, toolName string, requiredScopes []string) error

// ServerConfig configures the opt-in Streamable HTTP MCP server.
//
// Tool calls require AuthScopes. HTTP requests require both HTTPAuthMiddleware
// and AuthScopes. Missing configuration denies access in every environment.
type ServerConfig struct {
	// Addr is the dedicated MCP listen address. It defaults to ":8083".
	Addr           string
	Name           string
	Version        string
	Logger         *slog.Logger
	TracerProvider trace.TracerProvider
	// AuthScopes enforces per-tool scope authorization. Required; nil fails closed.
	AuthScopes AuthScopeFunc
	// HTTPAuthMiddleware authenticates HTTP requests on /mcp and attaches caller identity
	// to r.Context() before AuthScopes runs. Required for HTTP serving; nil fails closed.
	HTTPAuthMiddleware func(http.Handler) http.Handler
	ReadHeaderTimeout  time.Duration
	// DisableLocalhostProtection disables DNS-rebinding Host checks when running behind tests/proxies.
	DisableLocalhostProtection bool
}

// ToolSpec describes a Protobuf-backed MCP tool.
type ToolSpec struct {
	Name           string
	Description    string
	ReadOnly       bool
	RequiredScopes []string
	InputSchema    json.RawMessage
}

// Server wraps the official modelcontextprotocol/go-sdk Server with Protobuf validation,
// AIP-193 error formatting, unconditional fail-closed scope authorization,
// OpenTelemetry tracing, and a dedicated appkit.Component HTTP listener (:8083/mcp by default).
type Server struct {
	state     background.State
	cfg       ServerConfig
	raw       *sdkmcp.Server
	validator protovalidate.Validator
	tracer    trace.Tracer
	logger    *slog.Logger

	mu         sync.RWMutex
	httpServer *http.Server
	listener   net.Listener
}

// NewServer constructs an opt-in MCP server ready for tool registration and standalone listening.
//
// NewServer allows construction even if AuthScopes or HTTPAuthMiddleware is unset, but the
// resulting Server strictly fails closed: HTTPHandler rejects requests with 403 Forbidden
// until both HTTPAuthMiddleware and AuthScopes are configured, and RegisterProtoTool rejects
// every tool invocation until AuthScopes is configured.
func NewServer(cfg ServerConfig) (*Server, error) {
	if cfg.Addr == "" {
		cfg.Addr = ":8083"
	}
	if cfg.Name == "" {
		cfg.Name = "appkit-service"
	}
	if cfg.Version == "" {
		cfg.Version = "dev"
	}
	if cfg.ReadHeaderTimeout <= 0 {
		cfg.ReadHeaderTimeout = 10 * time.Second
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	tp := cfg.TracerProvider
	if tp == nil {
		tp = otel.GetTracerProvider()
	}
	v, err := protovalidate.New()
	if err != nil {
		return nil, fmt.Errorf("mcp: init protovalidate: %w", err)
	}
	raw := sdkmcp.NewServer(&sdkmcp.Implementation{
		Name:    cfg.Name,
		Version: cfg.Version,
	}, nil)

	if cfg.AuthScopes == nil || cfg.HTTPAuthMiddleware == nil {
		logger.Warn("mcp server initialized without complete authorization; all requests and tool calls will fail closed",
			slog.Bool("auth_scopes_configured", cfg.AuthScopes != nil),
			slog.Bool("http_auth_middleware_configured", cfg.HTTPAuthMiddleware != nil),
		)
	}

	return &Server{
		cfg:       cfg,
		raw:       raw,
		validator: v,
		tracer:    tp.Tracer("appkit/mcp"),
		logger:    logger,
	}, nil
}

// Name implements appkit.Component.
func (s *Server) Name() string                    { return "mcp" }
func (s *Server) Done() <-chan struct{}           { return s.state.Done() }
func (s *Server) Err() error                      { return s.state.Err() }
func (s *Server) Ready(ctx context.Context) error { return s.state.Ready(ctx) }

// Addr returns the bound MCP listener address after Start (or configured Addr beforehand).
func (s *Server) Addr() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.listener != nil {
		return s.listener.Addr().String()
	}
	return s.cfg.Addr
}

// Start binds the dedicated MCP port (:8083 default) serving Streamable HTTP on /mcp.
func (s *Server) Start(_ context.Context) error {
	mux := http.NewServeMux()
	mux.Handle("/mcp", s.HTTPHandler())

	srv := &http.Server{
		Addr:              s.cfg.Addr,
		Handler:           mux,
		ReadHeaderTimeout: s.cfg.ReadHeaderTimeout,
	}
	ln, err := net.Listen("tcp", s.cfg.Addr)
	if err != nil {
		return fmt.Errorf("mcp listen %s: %w", s.cfg.Addr, err)
	}

	s.mu.Lock()
	s.httpServer = srv
	s.listener = ln
	s.mu.Unlock()

	s.state.Start()
	s.state.Go(func() error { return srv.Serve(ln) })
	return nil
}

// Stop gracefully shuts down the dedicated MCP HTTP server.
func (s *Server) Stop(ctx context.Context) error {
	s.mu.RLock()
	srv := s.httpServer
	s.mu.RUnlock()
	return s.state.ShutdownHTTP(ctx, srv)
}

// HTTPHandler returns a stateless Streamable HTTP handler for /mcp.
//
// HTTPHandler rejects requests with 403 Forbidden and AUTH_NOT_CONFIGURED if
// AuthScopes or HTTPAuthMiddleware is absent or the middleware returns nil.
func (s *Server) HTTPHandler() http.Handler {
	if s.cfg.AuthScopes == nil || s.cfg.HTTPAuthMiddleware == nil {
		return failClosedHTTPHandler("mcp HTTP authorization is not configured (fail-closed)")
	}

	var h http.Handler = sdkmcp.NewStreamableHTTPHandler(
		func(*http.Request) *sdkmcp.Server { return s.raw },
		&sdkmcp.StreamableHTTPOptions{
			Stateless:                  true,
			JSONResponse:               true,
			Logger:                     s.logger,
			DisableLocalhostProtection: s.cfg.DisableLocalhostProtection,
		},
	)
	wrapped := s.cfg.HTTPAuthMiddleware(h)
	if wrapped == nil {
		return failClosedHTTPHandler("mcp HTTPAuthMiddleware returned nil handler (fail-closed)")
	}
	return wrapped
}

func failClosedHTTPHandler(message string) http.Handler {
	payload, _ := json.Marshal(map[string]any{
		"code":    connect.CodePermissionDenied.String(),
		"domain":  ErrorDomain,
		"reason":  ReasonAuthNotConfigured,
		"message": message,
	})
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write(payload)
	})
}

// RegisterProtoTool registers a single Protobuf RPC method as an MCP tool.
// Generated *_mcp.pb.go files call this function only for methods explicitly annotated
// with option (appkit.mcp.v1.tool) = { enabled: true }.
//
// If AuthScopes is nil, every invocation returns PermissionDenied
// (AUTH_NOT_CONFIGURED) without calling fn.
func RegisterProtoTool[Req proto.Message, Resp proto.Message](
	s *Server,
	spec ToolSpec,
	newReq func() Req,
	fn func(context.Context, Req) (Resp, error),
) {
	schema := spec.InputSchema
	if len(schema) == 0 {
		schema = json.RawMessage(`{"type":"object"}`)
	}
	tool := &sdkmcp.Tool{
		Name:        spec.Name,
		Description: spec.Description,
		InputSchema: schema,
		Annotations: &sdkmcp.ToolAnnotations{
			ReadOnlyHint: spec.ReadOnly,
		},
	}

	s.raw.AddTool(tool, func(ctx context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
		ctx, span := s.tracer.Start(ctx, "mcp.tool "+spec.Name,
			trace.WithAttributes(
				attribute.String("mcp.tool", spec.Name),
				attribute.Bool("mcp.read_only", spec.ReadOnly),
			),
		)
		defer span.End()

		if s.cfg.AuthScopes == nil {
			return errorToolResult(rpc.NewError(
				connect.CodePermissionDenied,
				ErrorDomain,
				ReasonAuthNotConfigured,
				ErrAuthNotConfigured.Error(),
			)), nil
		}
		if err := s.cfg.AuthScopes(ctx, spec.Name, spec.RequiredScopes); err != nil {
			return errorToolResult(err), nil
		}

		msg := newReq()
		rawArgs := req.Params.Arguments
		if len(rawArgs) > 0 && string(rawArgs) != "null" {
			if err := (protojson.UnmarshalOptions{DiscardUnknown: false}).Unmarshal(rawArgs, msg); err != nil {
				return errorToolResult(rpc.NewError(
					connect.CodeInvalidArgument,
					ErrorDomain,
					"INVALID_ARGUMENTS",
					err.Error(),
				)), nil
			}
		}

		if err := s.validator.Validate(msg); err != nil {
			return errorToolResult(rpc.NewError(
				connect.CodeInvalidArgument,
				ErrorDomain,
				"VALIDATION_FAILED",
				err.Error(),
			)), nil
		}

		resp, err := fn(ctx, msg)
		if err != nil {
			return errorToolResult(err), nil
		}

		out, err := protojson.Marshal(resp)
		if err != nil {
			return errorToolResult(err), nil
		}

		return &sdkmcp.CallToolResult{
			Content: []sdkmcp.Content{
				&sdkmcp.TextContent{Text: string(out)},
			},
		}, nil
	})
}

func errorToolResult(err error) *sdkmcp.CallToolResult {
	payload := map[string]any{
		"code":    connect.CodeOf(err).String(),
		"message": err.Error(),
	}
	if info, ok := rpc.ErrorInfoOf(err); ok {
		payload["reason"] = info.GetReason()
		payload["domain"] = info.GetDomain()
		if len(info.GetMetadata()) > 0 {
			payload["metadata"] = info.GetMetadata()
		}
	}
	raw, _ := json.Marshal(payload)
	return &sdkmcp.CallToolResult{
		IsError: true,
		Content: []sdkmcp.Content{
			&sdkmcp.TextContent{Text: string(raw)},
		},
	}
}
