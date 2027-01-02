# AppKit documentation

[Expo starter and Greek Drill pilot](frontend.md)

Start with the [runnable core example](../README.md#quick-start-minimal-core) and [package overview](../README.md#packages).

## Using the SDK

- [Configuration, optional YAML and backend profiles](configuration.md)
- [Startup, readiness, shutdown and observability](runtime.md)
- [Standalone HTTP listeners and graceful draining](architecture.md#standalone-http)
- [Package boundaries, code generation and route exposure](architecture.md)
- [Kafka acknowledgements and Outbox recovery](delivery.md)
- [Telegram capabilities and Greek Drill pilot](telegram.md)
- [Orders service example and PostgreSQL schema upgrade](orders.md)

## Deploying with Helm

- [App chart values, listeners and migration hooks](../charts/app/README.md)
- [Version compatibility, migration, rollback and OCI release gates](helm-app.md)
- [Chart tests and disposable cluster fixture](developers/helm-app.md)

## Maintaining the SDK

- [Architecture decisions](adr/README.md)
- [Package maturity and release checks](maturity.md)
- [Core, HTTP and Redis consumer checks](minimal-consumer.md)
- [Profile CLI and rollback](profiles.md)
- [Rust profile, conformance suite and pilot comparison](rust.md)
