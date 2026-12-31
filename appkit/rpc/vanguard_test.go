package rpc

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"connectrpc.com/connect/v2"
	"google.golang.org/genproto/googleapis/api/annotations"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/genproto/googleapis/rpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/known/emptypb"
)

// Build real google.api.http bindings without adding a generated test service.
func registerREST(t *testing.T, server *connect.Server, service string, rule *annotations.HttpRule, handler connect.ServerFunc) {
	t.Helper()
	registerService(t, server, service, testMethod{"Call", rule, handler})
}

type testMethod struct {
	name    string
	rule    *annotations.HttpRule
	handler connect.ServerFunc
}

func registerService(t *testing.T, server *connect.Server, service string, methods ...testMethod) {
	t.Helper()
	svc := &descriptorpb.ServiceDescriptorProto{Name: proto.String(service)}
	for _, m := range methods {
		opts := new(descriptorpb.MethodOptions)
		if m.rule != nil {
			proto.SetExtension(opts, annotations.E_Http, m.rule)
		}
		svc.Method = append(svc.Method, &descriptorpb.MethodDescriptorProto{
			Name: proto.String(m.name), Options: opts,
			InputType: proto.String(".google.protobuf.Empty"), OutputType: proto.String(".google.protobuf.Empty"),
		})
	}
	file, err := protodesc.NewFile(&descriptorpb.FileDescriptorProto{
		Syntax: proto.String("proto3"), Name: proto.String(service + ".proto"), Package: proto.String("test"),
		Dependency: []string{"google/protobuf/empty.proto", "google/api/annotations.proto"},
		Service:    []*descriptorpb.ServiceDescriptorProto{svc},
	}, protoregistry.GlobalFiles)
	if err != nil {
		t.Fatal(err)
	}
	for i, m := range methods {
		spec := connect.Spec{Procedure: "/test." + service + "/" + m.name, Schema: file.Services().Get(0).Methods().Get(i)}
		server.Register(connect.Method{Spec: spec, Handler: m.handler})
	}
}

func getRule(path string) *annotations.HttpRule {
	return &annotations.HttpRule{Pattern: &annotations.HttpRule_Get{Get: path}}
}

type restReply struct {
	code                                   int
	body, contentType, order, trace, allow string
}

func requestREST(t *testing.T, addr, method, path string, want int) restReply {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, "http://"+addr+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != want {
		t.Fatalf("%s %s: got %d %s, want %d", method, path, resp.StatusCode, body, want)
	}
	return restReply{resp.StatusCode, string(body), resp.Header.Get("Content-Type"), resp.Header.Get("X-Order"), resp.Header.Get("X-Trace"), resp.Header.Get("Allow")}
}

func TestVanguardDomainNotFound(t *testing.T) {
	control := exerciseVanguard(t, "control")
	for _, mode := range []string{"public", "internal"} {
		t.Run(mode, func(t *testing.T) {
			if got := exerciseVanguard(t, mode); got != control {
				t.Fatalf("got %+v, control %+v", got, control)
			}
		})
	}
}

func exerciseVanguard(t *testing.T, mode string) restReply {
	t.Helper()
	const addr = "127.0.0.1:0"
	visibility := Public
	if mode == "internal" {
		visibility = Internal
	}
	cfg := ServerConfig{HTTPAddr: addr, HTTPInternalAddr: addr, GRPCAddr: addr, REST: []RESTMethod{
		{"/test.Orders/Call", visibility},
	}}
	if mode != "control" {
		cfg.REST = append(cfg.REST, RESTMethod{"/test.Admin/Call", visibility})
	}
	srv, err := NewServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var primary, secondary atomic.Int32
	registerREST(t, srv.ConnectServer(), "Orders", getRule("/orders"), func(ctx context.Context, _ connect.Spec, _ connect.ServerStream) error {
		primary.Add(1)
		info, _ := connect.CallInfoForServerContext(ctx)
		info.ResponseHeader().Set("X-Order", "42")
		info.ResponseHeader().Set("X-Trace", "abc")
		return NewError(connect.CodeNotFound, "orders.v1", "ORDER_MISSING", "missing order", Meta("id", "42"))
	})
	if mode != "control" {
		rule := getRule("/private")
		rule.AdditionalBindings = []*annotations.HttpRule{{Pattern: &annotations.HttpRule_Post{Post: "/orders"}}}
		owner := srv.ConnectServer()
		if mode == "internal" {
			owner = srv.InternalConnectServer()
		}
		registerREST(t, owner, "Admin", rule, func(_ context.Context, _ connect.Spec, stream connect.ServerStream) error {
			secondary.Add(1)
			return stream.Send(&emptypb.Empty{})
		})
	}
	if err := srv.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = srv.Stop(context.Background()) }()
	target, other := srv.HTTPAddr(), srv.HTTPInternalAddr()
	if mode == "internal" {
		target, other = other, target
	}
	got := requestREST(t, target, "GET", "/orders", 404)
	if got.contentType != "application/json" || got.order != "42" || got.trace != "abc" {
		t.Fatalf("unexpected response: %+v", got)
	}
	var st status.Status
	if err := protojson.Unmarshal([]byte(got.body), &st); err != nil {
		t.Fatal(err)
	}
	if len(st.Details) != 1 {
		t.Fatalf("status: %v", &st)
	}
	var info errdetails.ErrorInfo
	if err := st.Details[0].UnmarshalTo(&info); err != nil {
		t.Fatal(err)
	}
	if !proto.Equal(&info, &errdetails.ErrorInfo{Domain: "orders.v1", Reason: "ORDER_MISSING", Metadata: map[string]string{"id": "42"}}) {
		t.Fatalf("detail: %v", &info)
	}
	checkCalls := func(want int32) {
		t.Helper()
		if primary.Load() != 1 || secondary.Load() != want {
			t.Fatalf("calls = (%d, %d), want (1, %d)", primary.Load(), secondary.Load(), want)
		}
	}
	checkCalls(0)
	if mode == "control" {
		return got
	}
	requestREST(t, target, "GET", "/missing", 404)
	if r := requestREST(t, target, "DELETE", "/orders", 405); r.allow != "GET, POST" {
		t.Fatalf("Allow = %q", r.allow)
	}
	requestREST(t, target, "POST", "/private", 405)
	requestREST(t, other, "GET", "/private", 404)
	requestREST(t, other, "POST", "/orders", 404)
	requestREST(t, other, "GET", "/orders", 404)
	requestREST(t, srv.GRPCAddr(), "GET", "/orders", 404)
	checkCalls(0)
	requestREST(t, target, "GET", "/private", 200)
	checkCalls(1)
	requestREST(t, target, "POST", "/orders", 200)
	checkCalls(2)
	return got
}

func TestVanguardRejectsAmbiguousRoutes(t *testing.T) {
	for _, service := range []string{"Orders", "Admin"} {
		t.Run(service, func(t *testing.T) {
			cfg := ServerConfig{HTTPInternalAddr: "127.0.0.1:0", REST: []RESTMethod{{"/test.Orders/Call", Internal}}}
			if service != "Orders" {
				cfg.REST = append(cfg.REST, RESTMethod{"/test.Admin/Call", Internal})
			}
			srv, err := NewServer(cfg)
			if err != nil {
				t.Fatal(err)
			}
			handler := func(context.Context, connect.Spec, connect.ServerStream) error { return nil }
			registerREST(t, srv.ConnectServer(), "Orders", getRule("/orders"), handler)
			registerREST(t, srv.InternalConnectServer(), service, getRule("/orders"), handler)
			for range 2 {
				if _, err := srv.Handler(); err == nil || !strings.Contains(strings.ToLower(err.Error()), "orders") {
					t.Fatalf("expected registration conflict, got %v", err)
				}
			}
		})
	}
}
