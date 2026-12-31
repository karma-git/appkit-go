package rpc

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"google.golang.org/genproto/googleapis/api/annotations"
	"google.golang.org/protobuf/types/known/emptypb"
)

func TestRESTVisibilityValidation(t *testing.T) {
	const proc = "/test.Orders/Call"
	public := RESTMethod{proc, Public}
	internal := RESTMethod{proc, Internal}
	for _, tc := range []struct {
		name         string
		methods      []RESTMethod
		rule         *annotations.HttpRule
		internalOnly bool
		want         string
	}{
		{"missing", nil, getRule("/orders"), false, "missing"},
		{"empty", []RESTMethod{{proc, ""}}, getRule("/orders"), false, "invalid"},
		{"invalid", []RESTMethod{{proc, "admin"}}, getRule("/orders"), false, "invalid"},
		{"duplicate", []RESTMethod{public, public}, getRule("/orders"), false, "duplicate"},
		{"contradictory", []RESTMethod{internal, public}, getRule("/orders"), false, "duplicate"},
		{"unknown", []RESTMethod{public, {"/test.Other/Call", Internal}}, getRule("/orders"), false, "test.Other"},
		{"no binding", []RESTMethod{public}, nil, false, "google.api.http"},
		{"internal owner", []RESTMethod{public}, getRule("/orders"), true, "internal-only"},
		{"invalid binding", []RESTMethod{internal}, getRule("invalid"), false, "Vanguard"},
		{"direct procedure", []RESTMethod{public}, getRule(proc), false, "reserved"},
		{"admin route", []RESTMethod{internal}, getRule("/%6Detrics"), false, "reserved"},
		{"wildcard", []RESTMethod{public}, getRule("/**"), false, "reserved"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := NewServer(ServerConfig{HTTPAddr: loopback, HTTPInternalAddr: loopback, GRPCAddr: loopback, REST: tc.methods})
			if err != nil {
				t.Fatal(err)
			}
			owner := s.ConnectServer()
			if tc.internalOnly {
				owner = s.InternalConnectServer()
			}
			registerREST(t, owner, "Orders", tc.rule, func(context.Context, connect.Spec, connect.ServerStream) error {
				t.Error("unexpected dispatch")
				return nil
			})
			if h, err := s.OpenAPI(); h != nil || err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("OpenAPI: got %v, want %q", err, tc.want)
			}
			if err := s.Start(t.Context()); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Start: got %v, want %q", err, tc.want)
			}
			if s.HTTPAddr() != loopback || s.HTTPInternalAddr() != loopback || s.GRPCAddr() != loopback || s.Ready(t.Context()) == nil {
				t.Fatal("invalid configuration reached a listener")
			}
		})
	}
}

func TestRouteOwnership(t *testing.T) {
	for _, tc := range []struct{ name, public, internal, raw string }{
		{"same binding", "/orders", "/orders", ""},
		{"overlapping binding", "/orders/*", "/orders/drafts", ""},
		{"additional binding", "/hooks", "/orders", ""},
		{"escaped binding", "/%6Frders", "/orders", ""},
		{"public shadow", "/orders", "/drafts", "GET /orders"},
		{"internal shadow", "/orders", "/drafts", "GET /drafts"},
		{"raw redirect", "/orders", "/drafts", "/drafts/"},
		{"raw subtree", "/orders", "/internal/hooks", "/internal/"},
		{"reserved docs", "/orders", "/drafts", "GET /openapi/{file}"},
		{"reserved debug", "/orders", "/drafts", "/debug/pprof/"},
		{"reserved rpc", "/orders", "/drafts", "POST /test.Orders/{method}"},
		{"catch-all", "/orders", "/drafts", "/"},
		{"bad pattern", "/orders", "/drafts", "invalid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := NewServer(ServerConfig{HTTPAddr: loopback, HTTPInternalAddr: loopback, REST: []RESTMethod{
				{"/test.Orders/List", Public}, {"/test.Orders/Create", Internal},
			}})
			if err != nil {
				t.Fatal(err)
			}
			internal := getRule(tc.internal)
			internal.AdditionalBindings = []*annotations.HttpRule{getRule("/hooks")}
			handler := func(context.Context, connect.Spec, connect.ServerStream) error { return nil }
			registerService(t, s.ConnectServer(), "Orders", testMethod{"List", getRule(tc.public), handler}, testMethod{"Create", internal, handler})
			if tc.raw != "" {
				s.MountPublicHTTP(tc.raw, http.NotFoundHandler())
			}
			for range 2 {
				if h, err := s.Handler(); err == nil || h != nil {
					t.Fatalf("accepted conflicting routes: %+v", tc)
				}
			}
		})
	}
}

func TestNoImplicitListener(t *testing.T) {
	for _, cfg := range []ServerConfig{{}, {Addr: loopback}, {Addr: loopback, HTTPAddr: loopback}} {
		if _, err := NewServer(cfg); err == nil {
			t.Errorf("accepted unified configuration: %+v", cfg)
		}
	}
	for _, cfg := range []ServerConfig{{GRPCAddr: loopback}, {HTTPInternalAddr: loopback}} {
		s, err := NewServer(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if h, err := s.Handler(); err == nil || h != nil || s.Addr() != "" {
			t.Fatal("public handler fell back to an internal listener")
		}
	}
}

func TestDisableREST(t *testing.T) {
	s, err := NewServer(ServerConfig{HTTPAddr: loopback, HTTPInternalAddr: loopback, GRPCAddr: loopback, DisableREST: true})
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	registerREST(t, s.ConnectServer(), "Orders", getRule("/orders"), func(_ context.Context, _ connect.Spec, stream connect.ServerStream) error {
		calls.Add(1)
		return stream.Send(&emptypb.Empty{})
	})
	if err := s.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Stop(context.Background()) }()
	for _, addr := range []string{s.HTTPAddr(), s.HTTPInternalAddr(), s.GRPCAddr()} {
		requestREST(t, addr, "GET", "/orders", 404)
	}
	if calls.Load() != 0 {
		t.Fatal("REST still dispatched")
	}
	client := connect.NewClient(connecthttp.NewTransport(http.DefaultClient, "http://"+s.GRPCAddr()))
	if err := client.CallUnary(t.Context(), connect.Spec{Procedure: "/test.Orders/Call"}, &emptypb.Empty{}, &emptypb.Empty{}); err != nil || calls.Load() != 1 {
		t.Fatalf("direct RPC: %v, calls=%d", err, calls.Load())
	}
}
