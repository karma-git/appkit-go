package rpc

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"github.com/karma-git/appkit-go/appkit"
	"github.com/karma-git/appkit-go/appkit/obs"
	"github.com/prometheus/client_golang/prometheus"
	"google.golang.org/genproto/googleapis/api/annotations"
	"google.golang.org/protobuf/types/known/emptypb"
)

const loopback = "127.0.0.1:0"

func TestExposureMatrix(t *testing.T) {
	const (
		list     = "/test.Orders/List"
		create   = "/test.Orders/Create"
		unbound  = "/test.Orders/Watch"
		callback = "/test.Hooks/Call"
	)
	var calls, auth atomic.Int32
	var last atomic.Value
	record := func(name string) {
		last.Store(name)
		calls.Add(1)
	}
	server, err := NewServer(ServerConfig{
		HTTPAddr: loopback, HTTPInternalAddr: loopback, GRPCAddr: loopback,
		REST: []RESTMethod{{list, Public}, {create, Internal}, {callback, Internal}},
		AuthFunc: func(ctx context.Context, _ connect.Spec) (context.Context, error) {
			auth.Add(1)
			return ctx, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	rpc := func(ctx context.Context, spec connect.Spec, stream connect.ServerStream) error {
		info, _ := connect.CallInfoForServerContext(ctx)
		record(info.Protocol + " " + spec.Procedure)
		if err := stream.Receive(&emptypb.Empty{}); err != nil {
			return err
		}
		return stream.Send(&emptypb.Empty{})
	}
	public := getRule("/orders")
	public.AdditionalBindings = []*annotations.HttpRule{getRule("/store/orders"), getRule("/store/orders/*:preview")}
	internal := &annotations.HttpRule{Pattern: &annotations.HttpRule_Post{Post: "/orders"}, AdditionalBindings: []*annotations.HttpRule{getRule("/drafts")}}
	registerService(t, server.ConnectServer(), "Orders",
		testMethod{"List", public, rpc}, testMethod{"Create", internal, rpc}, testMethod{"Watch", nil, rpc})
	registerREST(t, server.InternalConnectServer(), "Hooks", getRule("/hooks"), rpc)
	raw := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		record(r.URL.Path)
		w.WriteHeader(200)
	})
	server.MountPublicHTTP("GET /store", raw)
	server.MountInternalHTTP("POST /callback", raw)
	docs, err := server.OpenAPI()
	if err != nil {
		t.Fatal(err)
	}
	registry := prometheus.NewRegistry()
	registry.MustRegister(prometheus.NewGaugeFunc(prometheus.GaugeOpts{Name: "test_value", Help: "test"}, func() float64 {
		record("/metrics")
		return 1
	}))
	admin := obs.NewAdminServer(obs.AdminConfig{
		Addr: loopback, EnablePprof: true, Gatherer: registry, Swagger: raw,
		Readiness: func(context.Context) (bool, []appkit.ReadinessResult) {
			record("/readyz")
			return true, nil
		},
		OpenAPI: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			record(r.URL.Path)
			docs.ServeHTTP(w, r)
		}),
	})
	for _, component := range []appkit.Component{server, admin} {
		if err := component.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := component.Stop(ctx); err != nil {
				t.Error(err)
			}
		})
	}

	check := func(t *testing.T, want string, rpc bool) {
		t.Helper()
		var wantCalls, wantAuth int32
		if want != "" {
			wantCalls = 1
			if rpc {
				wantAuth = 1
			}
		}
		if n, a := calls.Swap(0), auth.Swap(0); n != wantCalls || a != wantAuth || (n > 0 && last.Load() != want) {
			t.Fatalf("calls=%d auth=%d last=%v, want calls=%d auth=%d handler=%q", n, a, last.Load(), wantCalls, wantAuth, want)
		}
	}
	protocols := new(http.Protocols)
	protocols.SetUnencryptedHTTP2(true)
	h2 := &http.Client{Transport: &http.Transport{Protocols: protocols}, Timeout: 3 * time.Second}
	defer h2.CloseIdleConnections()
	for _, listener := range []struct{ name, addr string }{
		{"public", server.HTTPAddr()}, {"internal", server.HTTPInternalAddr()},
		{"rpc", server.GRPCAddr()}, {"admin", admin.Addr()},
	} {
		t.Run(listener.name, func(t *testing.T) {
			for _, route := range []struct{ owner, method, path, procedure string }{
				{"public", "GET", "/orders", list},
				{"public", "GET", "/store/orders", list},
				{"public", "GET", "/store/orders/42:preview", list},
				{"public", "GET", "/store", ""},
				{"internal", "POST", "/orders", create},
				{"internal", "GET", "/drafts", create},
				{"internal", "GET", "/hooks", callback},
				{"internal", "POST", "/callback", ""},
				{"admin", "GET", "/healthz", ""},
				{"admin", "GET", "/readyz", ""},
				{"admin", "GET", "/metrics", ""},
				{"admin", "GET", "/debug/pprof/", ""},
				{"admin", "GET", "/openapi/public.json", ""},
				{"admin", "GET", "/openapi/internal.json", ""},
				{"admin", "GET", "/swagger/", ""},
				{"", "GET", "/unknown", ""},
			} {
				t.Run(route.method+route.path, func(t *testing.T) {
					status, want := 404, ""
					if listener.name == route.owner {
						status, want = 200, route.path
						if route.procedure != "" {
							want = "rest " + route.procedure
						}
						// No application callback for these built-in handlers.
						if route.path == "/healthz" || route.path == "/debug/pprof/" {
							want = ""
						}
					} else if route.path == "/orders" && (listener.name == "public" || listener.name == "internal") {
						status = 405
					}
					reply := requestREST(t, listener.addr, route.method, route.path, status)
					check(t, want, route.procedure != "")
					if status == 405 && reply.allow != map[string]string{"public": "GET", "internal": "POST"}[listener.name] {
						t.Errorf("unexpected Allow %q", reply.allow)
					}
					switch want {
					case "/openapi/public.json":
						checkPaths(t, reply, map[string]string{
							"get /orders": list, "get /store/orders": list, "get /store/orders/{param1}:preview": list,
						})
					case "/openapi/internal.json":
						checkPaths(t, reply, map[string]string{"post /orders": create, "get /drafts": create, "get /hooks": callback})
					}
				})
			}
			for _, protocol := range []struct {
				name   string
				client *http.Client
				opts   []connecthttp.Option
			}{
				{connect.ProtocolNameConnect, http.DefaultClient, nil},
				{connect.ProtocolNameGRPC, h2, []connecthttp.Option{connecthttp.WithGRPC()}},
				{connect.ProtocolNameGRPCWeb, http.DefaultClient, []connecthttp.Option{connecthttp.WithGRPCWeb()}},
			} {
				client := connect.NewClient(connecthttp.NewTransport(protocol.client, "http://"+listener.addr, protocol.opts...))
				for _, procedure := range []string{list, create, unbound, callback} {
					t.Run(protocol.name+procedure, func(t *testing.T) {
						ctx, _ := connect.NewClientContext(t.Context())
						err := client.CallUnary(ctx, connect.Spec{Procedure: procedure}, &emptypb.Empty{}, &emptypb.Empty{})
						info, _ := connecthttp.ClientInfoForContext(ctx)
						if listener.name == "rpc" {
							check(t, protocol.name+" "+procedure, true)
							if err != nil || info.ResponseStatus() != 200 || (protocol.client == h2 && info.ResponseProto() != "HTTP/2.0") {
								t.Fatalf("direct RPC: %v, %s %d", err, info.ResponseProto(), info.ResponseStatus())
							}
							return
						}
						check(t, "", false)
						// The admin listener refuses h2c at the transport layer.
						want := 404
						if listener.name == "admin" && protocol.client == h2 {
							want = 0
						}
						if err == nil || info.ResponseStatus() != want {
							t.Fatalf("denied RPC: %v, got HTTP %d, want %d", err, info.ResponseStatus(), want)
						}
					})
				}
			}
		})
	}
}

func checkPaths(t *testing.T, reply restReply, want map[string]string) {
	t.Helper()
	var doc struct {
		OpenAPI string
		Paths   map[string]map[string]struct {
			Procedure string `json:"x-rpc-procedure"`
		}
	}
	if err := json.Unmarshal([]byte(reply.body), &doc); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for path, methods := range doc.Paths {
		for method, op := range methods {
			got[method+" "+path] = op.Procedure
		}
	}
	if reply.contentType != "application/json" || doc.OpenAPI != "3.1.0" || !maps.Equal(got, want) {
		t.Errorf("OpenAPI: %s %s, expected %v", reply.contentType, reply.body, want)
	}
}
