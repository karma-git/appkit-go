# Architecture and Package Boundaries

`github.com/karma-git/appkit-go` separates a **stdlib-only application core** from **explicitly registered optional adapters**. Services compose only the adapters they import and register. There is no global init registry and no mandatory Kubernetes, database, broker, or RPC runtime dependency.

## Layer Overview

### 1. Core (Go Standard Library Only)

| Package | Direct Imports | Responsibility |
| --- | --- | --- |
| `appkit` | Standard library only (`context`, `errors`, `fmt`, `io`, `log/slog`, `os`, `os/signal`, `slices`, `sync`, `sync/atomic`, `syscall`, `time`) | `App` lifecycle orchestrator, `Component` (`Start`/`Stop`), optional `ReadinessChecker`, `Migrator`, graceful draining, and `RunCLI` (`serve`, `migrate up`, `migrate status`). |
| `appkit/config` | Standard library only (`fmt`, `os`, `strconv`, `strings`, `time`) | Typed environment loader (`String`, `RequiredString`, `Secret`, `RequiredSecret`, `Int`, `Bool`, `Duration`, `CSV`), `<KEY>_FILE` secret indirection, and `Base` service defaults. |

### 2. Optional Adapters

Each adapter lives in its own Go package and is wired explicitly. Register components and migrators with the app. Call standalone helpers directly.

| Package | AppKit dependencies | External Stack |
| --- | --- | --- |
| `appkit/config/layers` | *(none)* | Standard library only. Resolve explicitly supplied flags, environment, file and defaults. |
| `appkit/config/yaml` | `appkit/config/layers` | Strict YAML reader using `go.yaml.in/yaml/v3`. |
| `appkit/obs` | `appkit`, `appkit/internal/background` | `log/slog`, OpenTelemetry OTLP traces and Prometheus metrics, admin HTTP server (`/healthz`, `/readyz`, `/metrics`, optional `/debug/pprof/`). |
| `appkit/httpserver` | `appkit/internal/background` | Standard library `net/http`. See the [standalone consumer check](minimal-consumer.md). |
| `appkit/rpc` | `appkit/internal/background` | Connect v2, gRPC (`h2c`), gRPC-Web, per-method Vanguard REST and OpenAPI, `protovalidate`, `otelconnect`, AIP-193 `google.rpc.ErrorInfo` helpers. |
| `appkit/postgres` | `appkit/config`, `appkit/internal/background` | `pgx/v5` (`pgxpool`), `otelpgx`, `goose/v3` migrations, password and AWS RDS IAM auth. |
| `appkit/redis` | `appkit/config`, `appkit/internal/background` | `go-redis/v9` and `redisotel/v9`. See the [standalone consumer check](minimal-consumer.md). |
| `appkit/messaging` | *(none)* | Standard library only. Shared message and synchronous publisher contract. |
| `appkit/kafka` | `appkit/config`, `appkit/internal/background`, `appkit/messaging` | Native `twmb/franz-go`, W3C trace propagation, retry + DLQ poison queue, SCRAM/TLS/AWS MSK IAM auth. |
| `appkit/cassandra` **Experimental** | `appkit/config`, `appkit/internal/background` | `apache/cassandra-gocql-driver/v2` and checksum-verified CQL migrator. |
| `appkit/s3` | `appkit/config` | AWS SDK v2 S3 client supporting both AWS S3 (ambient IAM) and path-style S3-compatible object stores. |
| `appkit/outbox` | `appkit/config`, `appkit/messaging` | PostgreSQL transactional outbox writer (`pgx.Tx`), polling and optional `LISTEN`/`NOTIFY` relay, retries, dead-letter parking. |
| `appkit/realtime` **Experimental** | `appkit/config` | Stateless Centrifugo HTTP API publisher and subscribe proxy helper. |
| `appkit/mcp` | `appkit/rpc`, `appkit/internal/background` | Fail-closed, opt-in Streamable HTTP `/mcp` server via `modelcontextprotocol/go-sdk` with `protovalidate` and scope checks. |

### 3. Protobuf Contracts and Codegen Plugins

- `proto/appkit/errors/v1/errors.proto` -> `gen/appkit/errors/v1` and `cmd/protoc-gen-go-apperrors`: generates typed AIP-193 `Err<Reason>` constructors and `Is<Reason>` matchers.
- `proto/appkit/mcp/v1/mcp.proto` -> `gen/appkit/mcp/v1` and `cmd/protoc-gen-go-mcp`: generates MCP tool registration and JSON Schema exclusively for RPC methods annotated with `(appkit.mcp.v1.tool).enabled = true`.

## Current HTTP wiring

### Standalone HTTP

Use [httpserver](../appkit/httpserver/server.go) for plain HTTP. Give each listener its own address, router and access policy. For example, add this to a service with an `app` and [base configuration](configuration.md) before `Run`.

```go
public := http.NewServeMux()
public.HandleFunc("GET /products", listProducts)
internal := http.NewServeMux()
internal.HandleFunc("POST /callback", handleCallback)

for _, cfg := range []httpserver.ServerConfig{
    {Name: "public", Addr: base.HTTPAddr, Handler: public},
    {Name: "internal", Addr: base.HTTPInternalAddr, Handler: internal},
} {
    srv, err := httpserver.NewServer(cfg)
    if err != nil {
        return err
    }
    app.Register(srv)
}
```

`NewServer` requires an address and handler. It never implicitly uses `http.DefaultServeMux`, installs routes or retries a miss on another listener. Keep diagnostics on a separate admin listener. Wrap each handler with its own authentication or OpenTelemetry middleware before construction. The package installs no providers and imports no SDK. Terminate TLS at a trusted proxy and restrict direct access to the listeners.

The component name defaults to `http`. Zero timeouts select 5s for `ReadHeaderTimeout`, 30s each for `ReadTimeout` and `WriteTimeout`, and 1m for `IdleTimeout`. Negative values are invalid. Adjust read and write limits for uploads and long responses.

`Start` binds synchronously. `Addr()` reports the bound address, including an assigned port for `127.0.0.1:0`. A bind error or unexpected serve exit is Critical by default. Use `app.RegisterWithPolicy(appkit.Optional, srv)` only if the service can operate without that listener. See [failure policies and shutdown budgets](runtime.md#failure-policies).

App readiness drops on cancellation. Listeners keep serving through the drain delay. Each `Stop` clears listener readiness, closes admission and waits for active requests within the supplied deadline. Expiry forces connections closed and reports the context error. Handlers own hijacked connections. `Done` signals the end of the serve loop, so wait for `Stop` to finish draining. When [running standalone](../hack/testdata/httpserver/main.go), call `Stop` with a fresh budget after a successful `Start`. Create a new server for each run.

### RPC listeners

Set the dedicated addresses in [rpc.ServerConfig](../appkit/rpc/server.go). Empty addresses disable individual listeners. At least one is required. The [base configuration](configuration.md) supplies the defaults in the matrix. Register the [admin server](../appkit/obs/obs.go) separately.

For example, given an app, its base configuration and a generated service registration function, expose two REST methods from the same Connect service on different ports.

```go
srv, err := rpc.NewServer(rpc.ServerConfig{
    HTTPAddr:         base.HTTPAddr,
    HTTPInternalAddr: base.HTTPInternalAddr,
    GRPCAddr:         base.GRPCAddr,
    REST: []rpc.RESTMethod{
        {Procedure: "/orders.v1.Orders/List", Visibility: rpc.Public},
        {Procedure: "/orders.v1.Orders/Create", Visibility: rpc.Internal},
    },
})
if err != nil {
    return err
}
registerOrders(srv.ConnectServer())
srv.MountPublicHTTP("GET /catalog", catalog)
srv.MountInternalHTTP("POST /callback", callback)
descriptions, err := srv.OpenAPI()
if err != nil {
    return err
}
app.Register(obs.NewAdminServer(obs.AdminConfig{
    Addr: base.AdminAddr, Readiness: app.CheckReadiness, OpenAPI: descriptions,
}))
app.Register(srv)
```

With REST enabled, list every registered procedure carrying a `google.api.http` annotation exactly once, including methods assigned to a disabled listener. All additional bindings inherit the method's visibility. A method without a binding is RPC-only. Use `ConnectServer()` for mixed services. The optional `InternalConnectServer()` registry requires internal visibility for every REST method. Use `DisableREST` or configure only `GRPCAddr` to skip transcoding and omit the classifications. Raw handlers remain independent of transcoding.

Complete registration before calling `OpenAPI()`, `Handler()` or `Start()`. Each validates the [route inventory](../appkit/rpc/routes.go) before any socket opens. Missing, invalid, duplicate, unknown and conflicting classifications return errors. Keep each service on one Connect registry. Use distinct method and path combinations across listeners and between raw and REST handlers. Avoid overlapping wildcards and catch-all handlers. Registered procedure paths and the admin namespaces are reserved. Each HTTP listener has its own Vanguard table. A wrong verb only reports locally allowed verbs. A domain 404 keeps the original response headers, body and AIP-193 details.

## Exposure matrix

[Decision 5](adr/05-routing.md) defines the policy. The [listener tests](../appkit/rpc/matrix_test.go) exercise every cell and check handler invocation counts.

| Request | Public 8080 | Internal HTTP 8082 | Internal RPC 8081 | Admin 9090 |
| --- | --- | --- | --- | --- |
| Explicit public REST binding or public raw handler | Allow | Deny | Deny | Deny |
| Internal REST binding or internal callback | Deny | Allow | Deny | Deny |
| Connect, gRPC or gRPC-Web for either visibility | Deny | Deny | Allow | Deny |
| Probes, metrics, enabled pprof, OpenAPI or Swagger | Deny | Deny | Deny | Allow by policy |

Route all public traffic for `api.example.com` to the public HTTP listener only. Apply separate authentication and authorization on public and service networks, restrict admin ingress to operators and probe clients, and keep opt-in MCP on its own protected listener (default 8083). An allowed cell still requires authorization. No path miss or handler response can grant access to another router.

### Admin descriptions

`srv.OpenAPI()` generates OpenAPI 3.1 route descriptions from the validated bindings at setup. Supply the returned handler to `obs.AdminConfig.OpenAPI` to serve `/openapi/public.json` and `/openapi/internal.json` on admin. A listener without active REST bindings has no document. The descriptions include additional bindings, positional path parameters, the original `x-google-http-template` and `x-rpc-procedure`. Custom HTTP methods outside OpenAPI use `x-http-method-<method>`. Consult the Protobuf contracts for message schemas. Raw handlers and direct procedures have no REST entries.

Supply your own Swagger UI handler and local assets under `/swagger/` using `obs.AdminConfig.Swagger`. Both documentation handlers are optional and receive the full request path. Restrict access to each with middleware as needed. Metrics require a gatherer and pprof requires `EnablePprof`.

### Listener checklist

1. Declare all REST bindings. Use generated procedure constants where available. `MountHTTP` is an alias for `MountInternalHTTP`.
2. Leave the deprecated `ServerConfig.Addr` empty. A nonempty value fails construction. Use the dedicated addresses. `Addr()` reports only public HTTP and `Handler()` returns an error when that listener is disabled.
3. Direct all Connect, gRPC and gRPC-Web clients to `GRPCAddr`. For cleartext gRPC, use HTTP/2 prior knowledge. All three RPC component listeners share one [failure policy and shutdown budget](runtime.md#failure-policies).
4. Compare both admin descriptions with the deployed bindings and test denials on each port before routing traffic.
