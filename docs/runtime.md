# Running a service

## Current API

Build the app as in the [quick start](../README.md). Finish registration before running it.

1. Register dependencies before their users with `App.Register`. For example, register the Postgres client before a deferred relay. Ensure the publisher remains open through relay shutdown.
2. Components implement `Name`, `Start` and `Stop`. Registration picks up `ReadinessChecker` automatically. Use `RegisterReadiness` for other dependencies. Pass `app.CheckReadiness` to `obs.AdminConfig.Readiness`. Without it, `/readyz` defaults to success. A failed critical check gives HTTP 503. `/healthz` only indicates that the handler responds.
3. `RunCLI` with no arguments or `serve` calls `Run`. The separate `migrate up` and `migrate status` paths use `RegisterMigrator` registrations without starting service components.
4. Cancellation or a configured signal marks the app unready, starts the grace clock and cancels the run context. After the drain delay, the app stops successfully started components in reverse order and finalizes telemetry.

## Failure policies

`Register` and `RegisterReadiness` default to `appkit.Critical`. A critical startup failure or unexpected background exit immediately removes readiness and cancels the shared context, including any Start in progress. Run skips the delay, stops started components once and returns the cause joined with cleanup errors. Start must respect cancellation and unwind partial allocations on error.

Use `app.RegisterWithPolicy(appkit.Optional, component)` for a component the service can operate without. Use `app.RegisterReadinessWithPolicy(appkit.Optional, name, check)` for an independent optional check. Optional failures appear in `CheckReadiness` and the admin response with `optional: true`, `ok: false` and an error. They leave business readiness and other components running. Keep essential probes independent of optional infrastructure.

Background components can implement `appkit.TerminalResult`. Publish the error before closing a stable `Done()` channel and expose it via `Err()`. An unexpected nil result becomes `appkit.ErrUnexpectedExit`. Standalone HTTP, RPC, admin, MCP and Kafka workers implement this contract. Create fresh instances for each run. AppKit never restarts them automatically. See [Decision 3](adr/03-lifecycle.md).

## Readiness budgets

`Ready` returns `appkit.ErrStarting` until startup completes and `appkit.ErrShuttingDown` throughout drain. A failed check alone never triggers shutdown. `CheckReadiness` returns a separate result slice for each caller in registration order. Check callbacks must support concurrent execution and respect context cancellation.

| `appkit.Options` field | Default | Effect |
| --- | --- | --- |
| `ReadinessConcurrency` | 4 | Maximum active callbacks across the app. A timed-out callback holds its slot until it returns. |
| `ReadinessTimeout` | 1s | Per-check limit, including any wait for a slot held by a previous check. The request deadline always wins if earlier. |
| `ReadinessCacheTTL` | 0 | Caching is off. Try `100 * time.Millisecond` to reuse completed results, including failures, across short bursts. |

Concurrent requests share one probe with the first request's context. Each waiter can leave on its own deadline. A canceled request cannot populate the cache. Terminal exits override cached results. Drain cancels the active probe and discards the cache, so a late success cannot restore readiness.

## Shutdown budgets

`ShutdownTimeout` covers the entire drain. The default is 15s in `appkit.New` and 25s in [config.LoadBase](configuration.md). A second signal skips the rest of `ShutdownDelay` and starts cleanup immediately. The defaults are SIGINT and SIGTERM. Set `Signals` to an empty slice to rely on context cancellation alone.

For a 5s delay, 25s of cleanup and a 2s final flush, set the total to 32s and leave additional deployment headroom. If the deployment grace period is fixed, reduce the allocations to fit it. Run rejects a delay and reserve that leave no cleanup time.

Each Stop receives a fresh deadline equal to its share of the remaining cleanup time. With two components and 25s available, the first gets 12.5s. If it returns in 1s, the second gets the remaining 24s. A timeout is reported with the component name and `context.DeadlineExceeded`. Cleanup continues and Run joins errors with any fatal cause.

Honor cancellation in Start and Stop. Go cannot forcibly terminate a blocked callback. An overrun may overlap later teardown. HTTP servers force-close remaining connections on expiry. Kafka workers follow startup cancellation until subscribed, then stay live through the delay until their reverse-order Stop. A later Worker.Stop can join outstanding handlers and subscriber cleanup. Storage drivers may finish closing after their deadlines.

## Telemetry ownership

For a standalone service, give the SDK to `appkit.Options.Telemetry`. The app starts it first as an Optional component. A startup error appears in readiness diagnostics while business components continue. The app stops telemetry once, after all other components, including during startup rollback. Remove any separate registration or deferred shutdown for the same SDK.

```go
tel := obs.NewTelemetry(obs.TelemetryConfig{
    ServiceName:  "orders",
    OTLPEndpoint: "collector:4317",
})
app := appkit.New(appkit.Options{
    ShutdownTimeout:  32 * time.Second,
    ShutdownDelay:    5 * time.Second,
    TelemetryTimeout: 2 * time.Second,
    Telemetry:        tel,
})
app.Register(obs.NewAdminServer(obs.AdminConfig{
    Gatherer:  tel.Registry,
    Readiness: app.CheckReadiness,
}))
```

`TelemetryTimeout` defaults to the smaller of 2s and one fifth of the total. The final window has a fresh deadline capped by the overall grace period. Half is available for a trace force-flush so a stalled export leaves time for processor shutdown. The meter provider closes independently. Finalization errors are included in the error returned by `Run`. With no telemetry configured the entire post-delay budget goes to components.

Prometheus pulls metrics from the private admin endpoint while it is serving. Register admin before business components to keep scrapes available during their cleanup. Closing the reader cannot trigger a final scrape. Use `obs.NewLogger` with context-aware logging for trace correlation.

### Provider selection

Adapters borrow each non-nil `TracerProvider`, `MeterProvider` or `Propagator` from their configuration and otherwise use the OTel global for that signal. A provider from `go.opentelemetry.io/otel/trace/noop` or `go.opentelemetry.io/otel/metric/noop` explicitly disables the signal even when a host SDK is active. The caller retains responsibility for flushing and shutting down injected providers.

By default the SDK installs both providers and W3C trace context and baggage propagation at Start. In OTel Go v1.48.0, instruments created through the initial global proxies begin recording at the first installation. Earlier events are lost. Replacing globals affects new lookups. Existing instruments can stay bound to the first SDK.

In an instrumented host, omit SDK setup to reuse host globals. To run an isolated SDK, set `SkipGlobals: true` and pass its providers explicitly. The registry exists at construction, while the providers become available after Start. If clients need them before `Run`, use `obs.InitTelemetry` for eager initialization and set `FinalizeTelemetry: tel.Shutdown` in place of `Telemetry`. The two options are mutually exclusive. Migration commands bypass Run, so arrange separate cleanup for any SDK initialized there. Standalone `Shutdown` preserves a live deadline and uses a fresh 2s budget for canceled, expired or unbounded contexts. See [Decision 4](adr/04-telemetry.md).
