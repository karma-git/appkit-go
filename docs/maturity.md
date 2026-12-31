# Package maturity

Stable is a [target for v0.1.0](adr/07-maturity.md). Each package still needs review and passing checks on the candidate commit. The shared messaging contract is included with its Kafka and Outbox implementations. Cassandra and Realtime remain **Experimental**.

## Release checks

Run from the repository root with Go 1.26, Task and pre-commit. Record the full commit SHA, tool versions, results and any approved exceptions for each release candidate.

| Command | Required evidence |
| --- | --- |
| `task lint` | Formatting, vet and standard-library dependency checks for core, config, messaging and the standalone HTTP tree. Also runs Buf lint when installed. |
| `task test` | Uncached race tests, including the consumer checks. With no integration variables, uses loopback listeners, miniredis, kfake and injected providers. After dependencies are cached, `GOPROXY=off task test` checks offline operation. |
| `task consumers` | Focused rerun of [external builds and executable README](../hack/consumer_test.go), Outbox import restrictions, [orders service, guide snippets and local Markdown links](../hack/orders_test.go). See the [dependency allowances](minimal-consumer.md). |
| `task build` | Compile all packages and both protoc plugins. |
| `task check-generated` | Require Buf (tested with 1.57.0). Lint and generate into a fresh tree with the module's protoc-gen-go. Compare all of `gen/`, including extra or missing files. Run `task generate` to update bindings after contract changes. |
| `task integration-docker` or `task integration` | Run the full race suite with all [disposable services](#disposable-services). Every selected integration test must report PASS. Any skip fails, including in the orders module. |

`task verify` runs the default hooks, generated drift check, test and build. The service gate runs separately. Direct `go test -race ./...` may report expected skips for unconfigured services. The [Task test runner](../hack/test.sh) excludes only those service cases up front, checks for unexpected skips and enforces a five-minute timeout per package.

## Evidence by package

Unless marked **live**, tests below run in `task test`. For a focused rerun use `go test -race -count=1 -v ./appkit/<package> -run '^TestName$'`, or `./appkit` for core. Review the [configuration reference](configuration.md), [consumer dependency checks](minimal-consumer.md), [runtime and telemetry policies](runtime.md) and [orders example](orders.md) alongside each row.

| Package | Target | Reproducible evidence and limits |
| --- | --- | --- |
| appkit | Stable | [TestAppLifecycleOrderAndRollback](../appkit/app_test.go), [TestFatalExitDuringStart and TestOptionalFailures](../appkit/background_test.go), [TestReadinessRequestDeadlineAndStuckChecks](../appkit/readiness_test.go) and [TestShutdownEnvelope](../appkit/shutdown_test.go) cover policies, cancellation and one total budget. Core owns no telemetry SDK. |
| config | Stable | [TestLoaderSecretFilePrecedence and TestSafeValidation](../appkit/config/config_test.go) cover file errors, typed fallback, port precedence and redaction. [TestAdapterSecrets](../hack/testdata/orders/adapters_test.go) checks the same loader across four adapters. Lifecycle, telemetry and network checks are N/A for a synchronous loader. |
| config/layers and config/yaml | Unclassified | [TestExplicitFlags, TestAliases and TestSensitiveDiagnostics](../appkit/config/layers/layers_test.go) verify precedence and redaction. [TestStrictDocument and TestYAMLSize](../appkit/config/yaml/yaml_test.go) check the optional reader. |
| obs | Stable | [TestGlobalProviders, TestFinalExport and TestBothProviderErrors](../appkit/obs/telemetry_test.go) exercise host isolation, late spans, bounded export and failure reporting. [TestOptionalAdminLoss](../appkit/obs/lifecycle_test.go) and [TestOptionalTelemetryStartFailure](../appkit/shutdown_test.go) verify business availability. |
| httpserver | Stable | [TestConcurrentLifecycle and TestListenerIsolation](../appkit/httpserver/server_test.go), [TestBindFailure and TestDrain](../appkit/httpserver/lifecycle_test.go) and the [standalone program](../hack/testdata/httpserver/main.go) cover independent routers, deadlines and forced close. Authentication and instrumentation belong to handlers. |
| rpc | Stable | [TestExposureMatrix](../appkit/rpc/matrix_test.go), [TestVanguardDomainNotFound](../appkit/rpc/vanguard_test.go), [TestRecoveryAndAuthInterceptors](../appkit/rpc/rpc_test.go) and [TestGRPCDrainDeadline](../appkit/rpc/lifecycle_test.go) cover protocol denials, admin isolation, AIP-193 fidelity and drain. Recheck the [route matrix](architecture.md#exposure-matrix) before ingress changes. |
| messaging | Stable | [ExamplePublisher](../appkit/messaging/example_test.go) shows cancellation and stable identity. [TestPublisherRequiresConfirmation and TestLegacyWire](../appkit/kafka/wire_test.go) and [TestReplayAfterDLQFailure](../hack/testdata/orders/events_test.go) exercise real implementations. Client lifecycle, credentials and telemetry are N/A for the interface itself. |
| postgres | Stable | [TestRDSIAMAuthBeforeConnectRefresh and TestInvalidDSNDoesNotExposeCredentials](../appkit/postgres/postgres_test.go) use injected credentials. **Live** [TestPasswordRotation](../appkit/postgres/integration_test.go) rejects stale credentials after a pool reset and reconnects with a new client. [TestOutboxUpgrade](../hack/testdata/orders/postgres_test.go) checks failed DDL rollback, pending/applied status and idempotent up. |
| kafka | Stable | [TestNackRestart, TestCommitFailureRestart, TestWorkerDelivery and TestReassignmentDuringRetry](../appkit/kafka/delivery_test.go) verify offsets, DLQ and rebalances. [TestPublisherSubscriberParityOverTLSAndSASL](../appkit/kafka/kafka_test.go) and [TestKafkaProviderSelection](../appkit/kafka/wire_test.go) cover transport and tracing. **Live** [TestOutboxReplayToKafka](../appkit/kafka/outbox_test.go) verifies payload, identity, trace and finalization. See [delivery and recovery](delivery.md). |
| outbox | Stable | [TestRelayListen](../appkit/outbox/listen_test.go) checks IAM refresh, fallback polling and reconnect. [TestRelayConcurrentLifecycle and TestRelayDrain](../appkit/outbox/lifecycle_test.go) exercise shutdown. **Live** [TestPostgres](../appkit/outbox/relay_test.go) checks rollback, notifications, retries, replay and pruning. [TestClaimContention, TestCrashRecovery, TestRetryOrderingAndReplay and TestWriterSequence](../appkit/outbox/claim_test.go) verify leases and ordering. Follow [reconciliation and rollback](delivery.md#outbox-rollout-and-rollback). |
| s3 | Stable | [TestEndpoints, TestDualBackendAWSS3Profile and TestCanceledGet](../appkit/s3/client_test.go) check separate origins, SigV4 and cancellation. [TestGetBoundedUntrustedLength and TestRedirectRefused](../appkit/s3/bounded_test.go) check read limits and redirects. [TestBorrowedProviders](../appkit/s3/telemetry_test.go) checks provider ownership. **Live** TestSeaweedFS verifies signed PUT, rejection of changed MIME type and length, HEAD, signed GET and DELETE. No live cloud account is used. |
| mcp | Stable | [TestMCPOptIn](../hack/testdata/orders/adapters_test.go) verifies disabled registration and optional listener shutdown while RPC stays up. [TestMCPDedicatedPortComponent, TestMCPFailClosedWhenUnconfigured and TestMCPInMemoryWithAuthScopesConfigured](../appkit/mcp/mcp_test.go) cover missing credentials and scopes. [TestGenerateFileStrictOptIn](../cmd/protoc-gen-go-mcp/main_test.go) inspects opt-in registrations and scopes. [TestHTTPStopDeadline](../appkit/internal/background/shutdown_test.go) forces cancellation. |
| redis | Stable | [TestRedisLifecycle, TestRedisLimits, TestPingRecovery and TestRedisProviders](../appkit/redis/lifecycle_test.go) cover authentication, DB selection, pool and socket deadlines, recovery, concurrent probes and stop, cleared Raw, trace privacy and callback cleanup. **Live** TestRedisIntegration repeats the authenticated lifecycle. TLS negotiation is N/A because [Config exposes plaintext only](configuration.md#adapter-environment-variables). |
| cassandra | **Experimental** | [TestCQLMigrationHelpers](../appkit/cassandra/cassandra_test.go) covers helper behavior. Live consistency and migration guarantees are outside this release gate. |
| realtime | **Experimental** | [TestPublisherPublishBroadcastAndReady and TestSubscribeProxyHandler](../appkit/realtime/realtime_test.go) cover HTTP helpers. Delivery and proxy authorization remain under evaluation. |

## MCP scope

[`appkit/mcp`](../appkit/mcp/mcp.go) is a Protobuf/Connect MCP adapter that depends on Protobuf and `protovalidate`. Register tools through `RegisterProtoTool` or the generated registration functions that call it. Every tool call requires approval from `AuthScopes` before the handler runs. The adapter keeps the underlying SDK server unexported to enforce this check.

For REST/JSON services without Protobuf, use `github.com/modelcontextprotocol/go-sdk` directly. Mount its `StreamableHTTPHandler` on a dedicated [`appkit/httpserver`](../appkit/httpserver/server.go) listener and supply your own HTTP authentication and per-tool authorization.

## Disposable services

On Linux with Docker, Bash, OpenSSL, curl and GNU timeout, run `task integration-docker`. The [runner](../hack/integration-docker.sh) pins four image digests, generates temporary credentials, publishes only loopback ports and removes its containers and anonymous volumes on exit. Set `APPKIT_KAFKA_PORT` if 19092 is busy. Each readiness loop has a 90-second budget. Use fresh services for every run.

For pre-provisioned disposable services use `task integration` with all of the following. Never point these tests at shared data.

- Set `APPKIT_STORAGE_INTEGRATION=1` and `APPKIT_TEST_DSN` for password-authenticated PostgreSQL 17 with CREATE SCHEMA and CREATEROLE privileges. The test creates, rotates and drops a random login. The [test fixture](../appkit/internal/testpostgres/fixture.go) applies [the legacy table and AFTER INSERT trigger](../appkit/outbox/testdata/legacy.sql) and [the lease upgrade](../appkit/outbox/migrations/001_lease_claims.sql) in each test schema. TestPostgres matches the notification channel and writer PID. No pre-existing table is needed.
- Supply `APPKIT_TEST_REDIS_ADDR` and `APPKIT_TEST_REDIS_PASSWORD` for Redis 7 with password authentication and databases 0 and 2.
- Set `APPKIT_TEST_KAFKA_ADDR` to one plaintext Kafka bootstrap address with an empty, one-partition `events` topic. The Docker gate provisions this topic with auto-creation off. A PostgreSQL-only `task test` uses kfake for replay.
- Set `APPKIT_S3_INTEGRATION=1`, `S3_ENDPOINT`, `S3_BUCKET`, `S3_USE_PATH_STYLE=true`, `S3_REGION=us-east-1` and an explicit `S3_ACCESS_KEY_ID` and `S3_SECRET_ACCESS_KEY` pair (or their file equivalents) for SeaweedFS 4.12. Use the same public origin. Allow the fixture to create the bucket. The separate S3 opt-in keeps PostgreSQL-only runs independent of object storage.
