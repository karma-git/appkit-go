# Orders service example

The [orders package](../hack/testdata/orders/orders.go) shows how to combine AppKit components in a consumer module. The [test harness](../hack/orders_test.go) builds it as `example.com/orders` outside the SDK and checks the Go excerpts below against its source.

## Configure the app

Load [base and adapter settings](configuration.md) with one loader. Check `loader.Err()` before constructing components. Pass `obs.NewTelemetry(obs.TelemetryConfig{ServiceName: base.ServiceName})` to let the app manage an optional telemetry SDK, or pass nil to omit it.

```go
func newApp(base config.Base, telemetry appkit.Component, stdout io.Writer) *appkit.App {
	return appkit.New(appkit.Options{
		Name:                 base.ServiceName,
		ShutdownTimeout:      base.ShutdownTimeout,
		ShutdownDelay:        base.ShutdownDelay,
		Telemetry:            telemetry,
		TelemetryTimeout:     2 * time.Second,
		ReadinessConcurrency: 2,
		ReadinessTimeout:     time.Second,
		Stdout:               stdout,
	})
}
```

The app checks up to two dependencies at once and reserves two seconds of the [shutdown budget](runtime.md#shutdown-budgets) for telemetry. Register dependencies before the components that use them. A failed critical component stops the service. An optional failure appears in readiness diagnostics while the service continues.

## Separate public and internal requests

The example's `registerHTTP` function registers the admin server, store, internal listener and public listener in that order. On shutdown, both application listeners drain before the store closes. The admin server can keep reporting HTTP 503 on `/readyz` while requests finish.

| Listener | Handler |
| --- | --- |
| Public | `GET /orders` |
| Internal | `POST /callback` |
| Admin | `GET /healthz` and `GET /readyz` |

Give each listener a distinct address and handler. Apply the appropriate authentication middleware before registering handlers and restrict access to internal and admin ports. See [standalone HTTP](architecture.md#standalone-http) for listener setup.

## Process Kafka events

Provision `orders` and `orders.dlq` before starting the worker. Use `kafka.NewSubscriber` with a consumer group and supply a synchronous publisher for the dead-letter queue. Register the worker after the dependencies used by its handler.

```go
func registerWorker(app *appkit.App, sub kafka.Subscriber, pub messaging.Publisher, apply kafka.Handler) error {
	worker, err := kafka.NewWorker(kafka.WorkerConfig{
		PoisonQueueTopic: "orders.dlq", PoisonQueuePublisher: pub,
	})
	if err != nil {
		return err
	}
	if err := worker.AddConsumerHandler("apply", "orders", sub, apply); err != nil {
		return err
	}
	app.Register(worker)
	return nil
}
```

Return nil from `apply` only after committing the effect. Deduplicate by message ID in the same transaction. The worker closes the subscriber. Keep the publisher open until all workers and relays stop. See [Kafka delivery](delivery.md#kafka-delivery) for retries and acknowledgement rules.

## Publish from the PostgreSQL Outbox

Use `outbox.Insert` or `outbox.InsertProto` inside the transaction that changes the order. The deferred relay obtains the pool at startup. The following helper registers the database itself. If the HTTP store uses the same client, register that client only once before its dependents.

```go
func registerRelay(app *appkit.App, db *postgres.Client, pub messaging.Publisher, cfg outbox.RelayConfig) error {
	relay, err := outbox.NewDeferredRelay(db.Pool, pub, cfg)
	if err != nil {
		return err
	}
	app.Register(db, relay)
	return nil
}
```

Create the [base table and optional trigger](../appkit/outbox/testdata/legacy.sql) and apply [the lease migration](../appkit/outbox/migrations/001_lease_claims.sql) before starting a relay. For an existing table, follow the [rollout and rollback procedure](delivery.md#outbox-rollout-and-rollback). Never run a relay that ignores claims alongside a lease-aware one.

The migration script includes its own transaction. To use Goose, give the migration an unused version, add `-- +goose Up` and put only the statements inside the transaction wrapper in the file. Goose manages the transaction. Register the migrator with `app.RegisterMigrator`. The `migrate status` and `migrate up` commands run without starting service components.

## Run the example tests

From the repository root, run `task consumers` or focus on this example with

```sh
go test -race -count=1 -v ./hack -run '^TestOrders(Service|Examples)$'
```

The [service tests](../hack/testdata/orders/service_test.go) exercise startup, route isolation, drain and migration commands. The [Kafka test](../hack/testdata/orders/events_test.go) uses an in-process broker to check that a failed dead-letter write causes redelivery and a duplicate event produces only one effect.

To include [TestOutboxUpgrade](../hack/testdata/orders/postgres_test.go), set `APPKIT_STORAGE_INTEGRATION=1` and supply `APPKIT_TEST_DSN` for a disposable PostgreSQL database with permission to create schemas. The test creates and drops its own schema. It checks transactional rollback, repeated upgrades, replay of a parked event and lease finalization before shutdown. The [Docker suite](maturity.md#disposable-services) also runs this test.
