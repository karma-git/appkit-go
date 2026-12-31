# Minimal core and standalone HTTP and Redis consumers

Run `bash hack/check-minimal-consumer.sh` to check the four dependency profiles below and the separate [orders service example](orders.md). The [test hook](../hack/test.sh) runs both under the race detector as part of `task test`. Use Go 1.26 or newer. A cold module cache needs access to the selected adapters and their test dependencies. The default tests need no external database or broker.

A separate `go list -deps -test` check excludes Kafka, franz-go and Watermill from Outbox and its test fakes.

## What the checks exercise

Each [dependency profile](../hack/consumer_test.go) gets a fresh module outside the checkout with `GOWORK=off` and a local `replace github.com/karma-git/appkit-go => <checkout>`. The compiled programs run with an empty environment and a ten-second deadline.

| Consumer | Public calls and expected behavior |
| --- | --- |
| [Minimal core](../hack/testdata/core/main.go) | Load base configuration and register a component with `Ready`. Its `Start` cancels the context. `App.Run` must call `Stop` and return successfully. |
| [Standalone HTTP](../hack/testdata/httpserver/main.go) | Import only `appkit/httpserver` from AppKit, start a loopback listener, request `GET /ping`, check for HTTP 204 and stop the server. |
| [Standalone Redis](../hack/testdata/redis/main.go) | Import only `appkit/redis`. Assert that `redis.NewClient(redis.Config{}).Raw()` is nil before `Start`. No connection is opened. |
| [README Quick Start](../README.md#quick-start-minimal-core) | Extract the Go block directly into `example.com/service`. Build it, run `serve`, wait for the startup log, then send SIGINT and require a clean exit. The example registers no components or migrators. |

The [orders harness](../hack/orders_test.go) builds and tests a separate `example.com/orders` module with loopback listeners and kfake. Its [service wiring](../hack/testdata/orders/orders.go) intentionally combines adapters. Its dependencies do not expand any allowance below. The harness also checks the guide examples against this source and verifies relative Markdown links and headings. The [PostgreSQL upgrade test](orders.md#run-the-example-tests) is opt-in.

## Dependency allowance

[Decision 2](adr/02-module.md) keeps one module and one version. A full module graph can list dependencies of every adapter. The checks measure what each consumer retains after tidy and what it builds.

| Evidence | Core, README and standalone HTTP | Standalone Redis |
| --- | --- | --- |
| `go mod tidy` followed by `go mod edit -json` | AppKit is the only direct requirement. No indirect requirements. | AppKit is the only direct requirement. Exactly [13 indirect module paths](../hack/testdata/redis/modules.txt). |
| `go list -deps` excluding the standard library and the consumer itself | Core and README use only `appkit` and `appkit/config`. HTTP uses only `appkit/httpserver` and `appkit/internal/background`. | Exactly [54 package paths](../hack/testdata/redis/packages.txt). The only AppKit packages are `appkit/redis`, `appkit/config` and `appkit/internal/background`. |
| `go build -trimpath` and `go version -m -json` | The consumer is the main module. Only AppKit appears as a dependency. | The consumer is the main module. Dependencies match AppKit plus the same 13 modules. |
| `go tool nm` | Only standard library and the respective consumer package paths. | Only standard library and Redis consumer package paths. |

Redis brings go-redis, rediscmd, redisotel, OpenTelemetry APIs and auto SDK, logr, stdr, xxhash, atomic and x/sys. The allowance tracks paths. The root [go.mod](../go.mod) selects versions. Review changes to both path lists when upgrading dependencies. The linker can omit unused code, so symbol paths may be a subset of the allowance. Go can also emit standard library symbols such as `runtime/debug.SetTraceback` without a corresponding import.

All profiles reject unrelated AppKit adapters, including Outbox, plus pgx, Goose, franz-go, Watermill, gocql, AWS SDK, MCP, Connect, Vanguard, gRPC, Protobuf, Prometheus and Kubernetes packages under `k8s.io`. Revisit a module split if unrelated dependencies cause actual version conflicts or adapters require independent releases.
