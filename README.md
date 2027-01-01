# appkit-go

AppKit is an [MIT-licensed](LICENSE) Go toolkit for running services. Use `appkit` to coordinate startup, readiness and graceful shutdown, and `appkit/config` to load typed settings and secrets. Both packages use only the standard library.

Import just the [packages](#packages) you need. A [core-only consumer](docs/minimal-consumer.md) has no third-party packages, indirect requirements after `go mod tidy` or adapter symbols in its binary. The full module graph includes optional adapter dependencies.

**Pre-release.** Review [package maturity for v0.1.0](docs/maturity.md) before adoption. Cassandra and Realtime are experimental.

## Quick Start (Minimal Core)

```go
package main

import (
	"context"
	"log/slog"
	"os"

	"github.com/karma-git/appkit-go/appkit"
	"github.com/karma-git/appkit-go/appkit/config"
)

func main() {
	loader := config.NewLoader()
	base := config.LoadBase(loader, "example")
	if err := loader.Err(); err != nil {
		slog.Error("invalid configuration", slog.Any("error", err))
		os.Exit(1)
	}

	app := appkit.New(appkit.Options{
		Name:            base.ServiceName,
		ShutdownTimeout: base.ShutdownTimeout,
		ShutdownDelay:   base.ShutdownDelay,
	})
	// Register only the components your service actually uses.
	if err := app.RunCLI(context.Background(), os.Args[1:]); err != nil {
		slog.Error("application exited", slog.Any("error", err))
		os.Exit(1)
	}
}
```

Use Go 1.26.0 or newer. In an empty directory, save the example as `main.go` and run

```sh
go mod init example.com/service
go get github.com/karma-git/appkit-go/appkit@latest
go mod tidy
go run . serve
```

With the default settings the service logs startup and waits for Ctrl-C without opening sockets. Add components in [dependency order](docs/runtime.md) before `RunCLI`. The [orders example](docs/orders.md) shows how to add HTTP listeners, a Kafka worker and a PostgreSQL outbox.

To use a local checkout, replace the `go get` step with `go mod edit -replace github.com/karma-git/appkit-go="$APPKIT_DIR"`, where `APPKIT_DIR` is the absolute path to the checkout. Remove that replacement before publishing your module.

## Packages

| Layer | Package | Purpose |
| --- | --- | --- |
| Core (stdlib-only) | `appkit` | `App` lifecycle runner, `Component`, `ReadinessChecker`, `Migrator`, graceful shutdown, `RunCLI` (`serve` / `migrate up` / `migrate status`). |
| Core (stdlib-only) | `appkit/config` | Typed environment loader with `<KEY>_FILE` secret indirection and standard 5-port service defaults. |
| Optional configuration | `appkit/config/layers` | Resolve flags, environment variables, a file and defaults using only the standard library. |
| Optional configuration | `appkit/config/yaml` | Strict YAML reader for layered configuration. |
| Optional adapter | `appkit/obs` | Structured `log/slog`, OpenTelemetry OTLP traces and Prometheus metrics, admin server (`/healthz`, `/readyz`, `/metrics`, optional pprof). |
| Optional adapter | `appkit/httpserver` | [Standalone HTTP](docs/architecture.md#standalone-http) with one explicit handler per listener, readiness and graceful draining. No third-party dependencies. |
| Optional adapter | `appkit/rpc` | Connect v2 + gRPC (`h2c`) + Vanguard REST server, interceptors (`protovalidate`, OTel, auth, recovery), AIP-193 error helpers. |
| Optional adapter | `appkit/postgres` | `pgxpool` + `otelpgx` client, readiness probe, AWS RDS IAM or password auth, and `goose/v3` migrator. |
| Optional adapter | `appkit/redis` | `go-redis/v9` + `redisotel` client and readiness probe. |
| Shared contract | `appkit/messaging` | Single-message `Publisher` with context cancellation and synchronous confirmation. |
| Optional adapter | `appkit/kafka` | Native `twmb/franz-go` with W3C trace propagation, retry/DLQ worker, SCRAM/TLS/MSK IAM auth. |
| **Experimental** | `appkit/cassandra` | `apache/cassandra-gocql-driver/v2` client, readiness probe, and checksum-verified CQL migrator. |
| Optional adapter | `appkit/s3` | AWS SDK v2 S3 client supporting both AWS S3 (ambient IAM) and S3-compatible stores (path-style + static credentials). |
| Optional adapter | `appkit/outbox` | Transactional PostgreSQL outbox writer, polling/LISTEN relay to a `messaging.Publisher`, retries, and dead-letter parking. |
| **Experimental** | `appkit/realtime` | Stateless Centrifugo HTTP API publisher and subscribe proxy helper. |
| Optional adapter | `appkit/mcp` | Opt-in, fail-closed Streamable HTTP `/mcp` server backed by `modelcontextprotocol/go-sdk`. |
| Codegen plugin | `cmd/protoc-gen-go-apperrors` | Generates typed AIP-193 `Err<Reason>` constructors and `Is<Reason>` matchers from `.proto` enums. |
| Codegen plugin | `cmd/protoc-gen-go-mcp` | Generates MCP tool registration and JSON Schema for RPCs annotated with `(appkit.mcp.v1.tool).enabled = true`. |

## Documentation

Deploy a service with the [optional Helm app chart](charts/app/README.md). See [SDK compatibility, upgrade and rollback](docs/helm-app.md) before changing an existing pin.

Start with the [documentation index](docs/README.md), [configuration reference](docs/configuration.md) and [listener access rules](docs/architecture.md#exposure-matrix). For event-driven services, review [Kafka delivery and outbox recovery](docs/delivery.md).

## Development

Run these commands from the repository root with Go, Task and pre-commit installed. Install Buf for Protobuf generation and verification. [Taskfile.yml](Taskfile.yml) wraps the [pre-commit hooks](.pre-commit-config.yaml) and the Go build.

```sh
task lint                # Run gofmt, go vet, dependency checks and Buf lint when available
task test                # Run race tests and external consumers, including the orders service
task build               # Build all packages and protoc plugins
task consumers           # Run external examples and documentation checks
task check-generated     # Compare generated bindings with fresh Buf output
task verify              # Run default hooks, generated checks, tests and build
task generate            # Regenerate Protobuf bindings under gen/
task helm-app            # Check the chart, package and both consumer builds (see docs)
```

For the separate [integration suite](docs/maturity.md#disposable-services), run `task integration-docker` with local Docker or `task integration` with explicitly configured disposable services.

## License

AppKit is available under the [MIT License](LICENSE). Copyright (c) 2026 Andrew Horbach.
The [Helm app chart](charts/app/) retains its [Apache 2.0 license](charts/app/LICENSE).
