package mcp

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"connectrpc.com/connect/v2"
	"github.com/karma-git/appkit-go/appkit/obs"
	"github.com/karma-git/appkit-go/appkit/rpc"
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
)

func TestServerKeepsSDKServerPrivate(t *testing.T) {
	for method := range reflect.TypeFor[*Server]().Methods() {
		for result := range method.Type.Outs() {
			if result == reflect.TypeFor[*sdkmcp.Server]() {
				t.Errorf("Server.%s allows direct SDK tool registration without AuthScopes", method.Name)
			}
		}
	}
}

func TestMCPStreamableHTTPEndToEnd(t *testing.T) {
	ctx := context.Background()
	logger := obs.NewLogger("error", "json", io.Discard)

	type ctxKey struct{}
	var invocations atomic.Int32
	srv, err := NewServer(ServerConfig{
		Name:    "orders",
		Version: "1.0.0",
		Logger:  logger,
		HTTPAuthMiddleware: func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				scope := r.Header.Get("X-Test-Scope")
				next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, scope)))
			})
		},
		AuthScopes: func(ctx context.Context, _ string, required []string) error {
			got, _ := ctx.Value(ctxKey{}).(string)
			for _, req := range required {
				if got != req {
					return rpc.NewError(connect.CodePermissionDenied, ErrorDomain, "MISSING_SCOPE", "missing scope "+req)
				}
			}
			return nil
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	RegisterProtoTool(
		srv,
		ToolSpec{
			Name:           "lookup_info",
			Description:    "Looks up domain info",
			ReadOnly:       true,
			RequiredScopes: []string{"orders:read"},
			InputSchema:    json.RawMessage(`{"type":"object","properties":{"reason":{"type":"string"},"domain":{"type":"string"}}}`),
		},
		func() *errdetails.ErrorInfo { return &errdetails.ErrorInfo{} },
		func(_ context.Context, req *errdetails.ErrorInfo) (*errdetails.ErrorInfo, error) {
			invocations.Add(1)
			if req.GetReason() == "missing" {
				return nil, rpc.NewError(connect.CodeNotFound, "orders.v1", "ORDER_NOT_FOUND", "not found")
			}
			return &errdetails.ErrorInfo{
				Reason: "OK:" + req.GetReason(),
				Domain: req.GetDomain(),
			}, nil
		},
	)

	httpSrv := httptest.NewServer(srv.HTTPHandler())
	defer httpSrv.Close()

	// Client with valid scope header
	authHTTPClient := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			req2 := req.Clone(req.Context())
			req2.Header.Set("X-Test-Scope", "orders:read")
			return http.DefaultTransport.RoundTrip(req2)
		}),
	}
	client := sdkmcp.NewClient(&sdkmcp.Implementation{Name: "test-client", Version: "1.0.0"}, nil)
	session, err := client.Connect(ctx, &sdkmcp.StreamableClientTransport{
		Endpoint:             httpSrv.URL,
		HTTPClient:           authHTTPClient,
		DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		t.Fatalf("client.Connect: %v", err)
	}
	defer func() { _ = session.Close() }()

	// 1. List tools
	tools, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	if len(tools.Tools) != 1 || tools.Tools[0].Name != "lookup_info" {
		t.Fatalf("unexpected tools: %+v", tools.Tools)
	}
	if tools.Tools[0].Annotations == nil || !tools.Tools[0].Annotations.ReadOnlyHint {
		t.Fatal("expected ReadOnlyHint=true")
	}

	// 2. Call tool successfully
	res, err := session.CallTool(ctx, &sdkmcp.CallToolParams{
		Name:      "lookup_info",
		Arguments: map[string]any{"reason": "hello", "domain": "orders.v1"},
	})
	if err != nil {
		t.Fatalf("CallTool ok: %v", err)
	}
	if res.IsError {
		t.Fatalf("unexpected tool error: %s", res.Content[0].(*sdkmcp.TextContent).Text)
	}
	txt := res.Content[0].(*sdkmcp.TextContent).Text
	if !strings.Contains(txt, "OK:hello") || !strings.Contains(txt, "orders.v1") {
		t.Fatalf("unexpected tool output %q", txt)
	}

	// 3. Call tool returning AIP-193 typed error
	resErr, err := session.CallTool(ctx, &sdkmcp.CallToolParams{
		Name:      "lookup_info",
		Arguments: map[string]any{"reason": "missing"},
	})
	if err != nil {
		t.Fatalf("CallTool missing: %v", err)
	}
	if !resErr.IsError {
		t.Fatal("expected IsError=true")
	}
	errTxt := resErr.Content[0].(*sdkmcp.TextContent).Text
	if !strings.Contains(errTxt, "ORDER_NOT_FOUND") {
		t.Fatalf("expected AIP-193 reason in error payload, got %s", errTxt)
	}

	// 4. Unauthorized client (missing scope) rejected with MISSING_SCOPE and handler NOT invoked
	beforeDenied := invocations.Load()
	unauthClient := sdkmcp.NewClient(&sdkmcp.Implementation{Name: "unauth-client", Version: "1.0.0"}, nil)
	unauthSession, err := unauthClient.Connect(ctx, &sdkmcp.StreamableClientTransport{
		Endpoint:             httpSrv.URL,
		DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		t.Fatalf("unauth Connect: %v", err)
	}
	defer func() { _ = unauthSession.Close() }()

	deniedRes, err := unauthSession.CallTool(ctx, &sdkmcp.CallToolParams{
		Name:      "lookup_info",
		Arguments: map[string]any{"reason": "hello"},
	})
	if err != nil {
		t.Fatalf("unauth CallTool: %v", err)
	}
	if !deniedRes.IsError || !strings.Contains(deniedRes.Content[0].(*sdkmcp.TextContent).Text, "MISSING_SCOPE") {
		t.Fatalf("expected MISSING_SCOPE error, got %+v", deniedRes.Content[0].(*sdkmcp.TextContent).Text)
	}
	if invocations.Load() != beforeDenied {
		t.Fatalf("expected tool handler not to be invoked on unauthorized call")
	}
}

func TestMCPFailClosedWhenUnconfigured(t *testing.T) {
	ctx := context.Background()
	logger := obs.NewLogger("error", "json", io.Discard)

	t.Run("unconfigured tool call rejected fail-closed over in-memory transport", func(t *testing.T) {
		srv, err := NewServer(ServerConfig{
			Name:    "unconfigured",
			Version: "1.0.0",
			Logger:  logger,
		})
		if err != nil {
			t.Fatalf("NewServer: %v", err)
		}

		var called atomic.Bool
		RegisterProtoTool(
			srv,
			ToolSpec{Name: "ping", Description: "ping tool", ReadOnly: true},
			func() *errdetails.ErrorInfo { return &errdetails.ErrorInfo{} },
			func(_ context.Context, req *errdetails.ErrorInfo) (*errdetails.ErrorInfo, error) {
				called.Store(true)
				return &errdetails.ErrorInfo{Reason: "pong:" + req.GetReason()}, nil
			},
		)

		clientTransport, serverTransport := sdkmcp.NewInMemoryTransports()
		serverSession, err := srv.raw.Connect(ctx, serverTransport, nil)
		if err != nil {
			t.Fatalf("server Connect: %v", err)
		}
		defer func() { _ = serverSession.Close() }()

		client := sdkmcp.NewClient(&sdkmcp.Implementation{Name: "inmem-client", Version: "1.0.0"}, nil)
		clientSession, err := client.Connect(ctx, clientTransport, nil)
		if err != nil {
			t.Fatalf("client Connect: %v", err)
		}
		defer func() { _ = clientSession.Close() }()

		res, err := clientSession.CallTool(ctx, &sdkmcp.CallToolParams{
			Name:      "ping",
			Arguments: map[string]any{"reason": "should-fail"},
		})
		if err != nil {
			t.Fatalf("CallTool transport error: %v", err)
		}
		if !res.IsError {
			t.Fatalf("expected fail-closed IsError=true, got %+v", res)
		}
		txt := res.Content[0].(*sdkmcp.TextContent).Text
		if !strings.Contains(txt, ReasonAuthNotConfigured) || !strings.Contains(txt, "permission_denied") {
			t.Fatalf("expected %s permission_denied payload, got %s", ReasonAuthNotConfigured, txt)
		}
		if called.Load() {
			t.Fatal("tool handler MUST NOT be invoked when AuthScopes is nil")
		}
	})

	cases := []struct {
		name string
		cfg  ServerConfig
	}{
		{
			name: "neither AuthScopes nor HTTPAuthMiddleware configured",
			cfg:  ServerConfig{Name: "none", Logger: logger},
		},
		{
			name: "HTTPAuthMiddleware configured without AuthScopes",
			cfg: ServerConfig{
				Name:   "only-http-auth",
				Logger: logger,
				HTTPAuthMiddleware: func(next http.Handler) http.Handler {
					return next
				},
			},
		},
		{
			name: "AuthScopes configured without HTTPAuthMiddleware",
			cfg: ServerConfig{
				Name:   "only-scopes",
				Logger: logger,
				AuthScopes: func(context.Context, string, []string) error {
					return nil
				},
			},
		},
		{
			name: "HTTPAuthMiddleware returns nil handler",
			cfg: ServerConfig{
				Name:   "nil-middleware-result",
				Logger: logger,
				AuthScopes: func(context.Context, string, []string) error {
					return nil
				},
				HTTPAuthMiddleware: func(http.Handler) http.Handler {
					return nil
				},
			},
		},
	}

	for _, tc := range cases {
		t.Run("HTTPHandler fail-closed: "+tc.name, func(t *testing.T) {
			srv, err := NewServer(tc.cfg)
			if err != nil {
				t.Fatalf("NewServer: %v", err)
			}
			RegisterProtoTool(
				srv,
				ToolSpec{Name: "ping", Description: "ping tool", ReadOnly: true},
				func() *errdetails.ErrorInfo { return &errdetails.ErrorInfo{} },
				func(_ context.Context, _ *errdetails.ErrorInfo) (*errdetails.ErrorInfo, error) {
					t.Fatal("tool handler must never execute when HTTP handler fails closed")
					return nil, nil
				},
			)

			req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			srv.HTTPHandler().ServeHTTP(rec, req)

			if rec.Code != http.StatusForbidden {
				t.Fatalf("expected HTTP 403 Forbidden, got %d body=%s", rec.Code, rec.Body.String())
			}
			var payload map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
				t.Fatalf("expected JSON error payload, got %q: %v", rec.Body.String(), err)
			}
			if payload["reason"] != ReasonAuthNotConfigured || payload["code"] != "permission_denied" {
				t.Fatalf("unexpected fail-closed JSON payload: %+v", payload)
			}
		})
	}
}

func TestMCPInMemoryWithAuthScopesConfigured(t *testing.T) {
	ctx := context.Background()
	logger := obs.NewLogger("error", "json", io.Discard)

	type scopeKey struct{}
	srv, err := NewServer(ServerConfig{
		Name:   "inmem-auth",
		Logger: logger,
		AuthScopes: func(ctx context.Context, _ string, required []string) error {
			got, _ := ctx.Value(scopeKey{}).(string)
			for _, want := range required {
				if got != want {
					return rpc.NewError(connect.CodePermissionDenied, ErrorDomain, "UNAUTHORIZED_SCOPE", "missing "+want)
				}
			}
			return nil
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	RegisterProtoTool(
		srv,
		ToolSpec{Name: "secret_read", Description: "reads secret", ReadOnly: true, RequiredScopes: []string{"secrets:read"}},
		func() *errdetails.ErrorInfo { return &errdetails.ErrorInfo{} },
		func(_ context.Context, req *errdetails.ErrorInfo) (*errdetails.ErrorInfo, error) {
			return &errdetails.ErrorInfo{Reason: "ok:" + req.GetReason()}, nil
		},
	)

	// Without scope in ctx, in-memory transport denies the call.
	ct, st := sdkmcp.NewInMemoryTransports()
	ss, err := srv.raw.Connect(ctx, st, nil)
	if err != nil {
		t.Fatalf("server Connect: %v", err)
	}
	defer func() { _ = ss.Close() }()

	client := sdkmcp.NewClient(&sdkmcp.Implementation{Name: "inmem", Version: "1.0.0"}, nil)
	cs, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("client Connect: %v", err)
	}
	defer func() { _ = cs.Close() }()

	res, err := cs.CallTool(ctx, &sdkmcp.CallToolParams{Name: "secret_read", Arguments: map[string]any{"reason": "x"}})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if !res.IsError || !strings.Contains(res.Content[0].(*sdkmcp.TextContent).Text, "UNAUTHORIZED_SCOPE") {
		t.Fatalf("expected UNAUTHORIZED_SCOPE, got %+v", res.Content[0].(*sdkmcp.TextContent).Text)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestMCPDedicatedPortComponent(t *testing.T) {
	ctx := context.Background()
	logger := obs.NewLogger("error", "json", io.Discard)

	type ctxKey struct{}
	srv, err := NewServer(ServerConfig{
		Addr:                       "127.0.0.1:0",
		Name:                       "orders-mcp",
		Version:                    "1.0.0",
		Logger:                     logger,
		DisableLocalhostProtection: true,
		HTTPAuthMiddleware: func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				token := r.Header.Get("Authorization")
				if token != "Bearer valid-token" {
					http.Error(w, "unauthorized", http.StatusUnauthorized)
					return
				}
				next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, "orders:ping")))
			})
		},
		AuthScopes: func(ctx context.Context, _ string, required []string) error {
			got, _ := ctx.Value(ctxKey{}).(string)
			for _, req := range required {
				if got != req {
					return rpc.NewError(connect.CodePermissionDenied, ErrorDomain, "MISSING_SCOPE", "missing "+req)
				}
			}
			return nil
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	RegisterProtoTool(
		srv,
		ToolSpec{Name: "ping", Description: "ping tool", ReadOnly: true, RequiredScopes: []string{"orders:ping"}},
		func() *errdetails.ErrorInfo { return &errdetails.ErrorInfo{} },
		func(_ context.Context, req *errdetails.ErrorInfo) (*errdetails.ErrorInfo, error) {
			return &errdetails.ErrorInfo{Reason: "pong:" + req.GetReason()}, nil
		},
	)

	if err := srv.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = srv.Stop(ctx) }()

	// Unauthenticated request to dedicated port is rejected with 401.
	resp, err := http.Post("http://"+srv.Addr()+"/mcp", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatalf("unauth POST: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 Unauthorized, got %d", resp.StatusCode)
	}

	// Authenticated request with valid scope succeeds.
	authClient := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			req2 := req.Clone(req.Context())
			req2.Header.Set("Authorization", "Bearer valid-token")
			return http.DefaultTransport.RoundTrip(req2)
		}),
	}
	client := sdkmcp.NewClient(&sdkmcp.Implementation{Name: "dedicated-client", Version: "1.0.0"}, nil)
	session, err := client.Connect(ctx, &sdkmcp.StreamableClientTransport{
		Endpoint:             "http://" + srv.Addr() + "/mcp",
		HTTPClient:           authClient,
		DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		t.Fatalf("Connect dedicated MCP port: %v", err)
	}
	defer func() { _ = session.Close() }()

	res, err := session.CallTool(ctx, &sdkmcp.CallToolParams{
		Name:      "ping",
		Arguments: map[string]any{"reason": "8083"},
	})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if res.IsError || !strings.Contains(res.Content[0].(*sdkmcp.TextContent).Text, "pong:8083") {
		t.Fatalf("unexpected dedicated MCP result: %+v", res)
	}
}
