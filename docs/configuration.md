# Configuration Reference

`appkit/config` loads typed configuration from environment variables with `<KEY>_FILE` secret indirection. For keys read with `Secret` or `RequiredSecret`, `FOO_FILE` takes precedence over `FOO` when set and trims trailing `\r\n` bytes.

Load base and selected adapter settings with the same `config.NewLoader()`, then check `loader.Err()` before constructing clients. An unreadable selected file records an error. TLS file variables are paths consumed directly by adapters. Base values alone start no services. Configure readiness concurrency, per-check deadlines, cache TTL and the telemetry reserve in [appkit.Options](orders.md#configure-the-app).

## Layered configuration

Use the standard-library-only `appkit/config/layers` package for a service-defined schema. Each field takes the first present value in **CLI > environment > file > default** order. The existing `Loader` and `LoadBase` APIs keep their own defaults and empty-string behavior.

The following example opts into `appkit/config/yaml`. Omit the YAML import, `ReadFile`, `ConfigFlag` and `ConfigEnv` for a flags-and-environment-only service.

```go
import (
    "github.com/karma-git/appkit-go/appkit/config/layers"
    "github.com/karma-git/appkit-go/appkit/config/yaml"
)

func load(args []string) (map[string]layers.Value, error) {
    r := layers.Resolver{
        ConfigFlag: "config",
        ConfigEnv:  "SERVICE_CONFIG",
        ReadFile:   yaml.Reader{}.Read,
        Fields: []layers.Field{
            {
                Key: "enabled", Flag: "enable", Env: "ENABLED", FileKey: "enabled",
                Kind: layers.Bool, Default: new("true"),
                Aliases: []layers.Alias{{Env: "LEGACY_ENABLED"}},
            },
            {Key: "limit", Flag: "limit", Env: "LIMIT", FileKey: "limit", Kind: layers.Int},
            {Key: "token", Env: "TOKEN", Sensitive: true, EnvFile: true},
        },
    }
    return r.Resolve(args)
}
```

Pass `os.Args[1:]` to `load` and check its error before using the result. With `ENABLED=true`, passing `--enable=false --limit=0` yields `values["enabled"].Decoded == false` and `values["limit"].Decoded == 0`. Both values have `Present == true` and `Source == layers.CLI`. With no limit supplied, `Present` is false. A non-nil `Default` counts as present, even `new("")`. The winning spelling is in `Name`, with a one-based key `Line` for YAML.

- **Flags.** Each `Resolve` parses only the supplied arguments in a fresh `flag.FlagSet`. A bare bool sets true. Repeating a spelling takes its last value. Explicit empty strings (`--label=`) and set-but-empty environment variables override lower layers. To share application flags, call `resolve, err := r.Bind(fs)` on a fresh set, check the error, parse with `fs.Parse(args)`, then call `resolve()` on success. The caller controls parser output in this mode.
- **Names.** An empty source name disables that binding. Keys and names within each source must be unique, including aliases, config path bindings and generated `_FILE` names. Supplying two different spellings for one field in the same layer fails even if the values match or that layer is overridden. An alias in a higher layer always beats a canonical name in a lower one.
- **Environment.** `LookupEnv` defaults to `os.LookupEnv`. Supply a lookup function for isolated tests. No process variables are written. `EnvFile` opts into `TOKEN_FILE` before `TOKEN` within the environment layer, also for aliases. Blank paths are ignored. Only a winning path is read. An unreadable secret fails resolution, and trailing CR/LF bytes are stripped from file contents.
- **Diagnostics.** `Sensitive` marks the result for consumers. `EnvFile` also sets this marker. Formatting a `Value` prints only its origin. JSON omits `Raw` and `Decoded`. Keep both payloads out of logs, including in custom decoders. Decoder errors are replaced with a location and a generic message. Custom file readers must return sanitized errors.

### Optional YAML reader

`--config=path` selects one file ahead of `SERVICE_CONFIG`. An explicit blank path fails. Without a selected path the resolver skips file loading and searches no directories. `yaml.Reader{MaxBytes: 65536}.Read` sets a custom byte limit. The default is 1 MiB.

Supply one UTF-8 mapping. The reader rejects unknown field names, extra documents, non-string keys, duplicates, explicit tags, anchors, aliases and merge keys. Structural checks include nested collections. Use lowercase unquoted `true` or `false` for `layers.Bool` and unquoted decimal integers for `layers.Int`. Quote strings that look like other scalar types. `layers.String` is the default kind.

`layers.List` and `layers.Object` replace the entire collection, including `[]` and `{}`. Use JSON arrays and objects in flags, environment variables and defaults. YAML sequences and mappings become JSON in `Raw`. The corresponding `Decoded` types are `[]any` and `map[string]any`, with `json.Number` for nested numbers. Structured members belong to the consumer's schema. For example, to restrict an object to known members, set its `Decode` callback as follows using `encoding/json` and `strings`.

```go
func decodePolicy(v layers.Value) (any, error) {
    var policy struct {
        Enabled bool `json:"enabled"`
    }
    dec := json.NewDecoder(strings.NewReader(v.Raw))
    dec.DisallowUnknownFields()
    err := dec.Decode(&policy)
    return policy, err
}
```

The reader checks the full document against field kinds even for overridden fields. After those checks and built-in conversion, `Field.Decode` runs in declaration order on present winners and replaces `Decoded`. Run application-specific validation after resolution succeeds.

## Core Base Variables (`config.LoadBase`)

| Variable | Default | Description |
| --- | --- | --- |
| `SERVICE_NAME` | caller default | Logical service name for logs and telemetry. |
| `SERVICE_VERSION` | `dev` | Semantic version or commit SHA. |
| `HTTP_PORT` | `8080` | Public HTTP/REST port (`APP_PORT` accepted as deprecated fallback). |
| `GRPC_PORT` | `8081` | Internal Connect, gRPC (`h2c`) and gRPC-Web port. |
| `HTTP_INTERNAL_PORT` | `8082` | Internal HTTP/REST and webhook port. |
| `MCP_PORT` | `8083` | Opt-in Streamable HTTP `/mcp` port. |
| `MCP_ENABLED` | `false` | Consumer opt-in flag. Register the MCP server only when enabled. |
| `ADMIN_PORT` | `9090` | Admin probes, metrics, optional pprof and [API documentation](architecture.md#admin-descriptions). |
| `SHUTDOWN_TIMEOUT` | `25s` | Total [shutdown budget](runtime.md#shutdown-budgets) including delay, reverse cleanup and any final telemetry reserve. |
| `SHUTDOWN_DELAY` | `0s` | Drain delay inside the total budget. A second signal skips the remainder. |
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn`, or `error`. |
| `LOG_FORMAT` | `json` | `json` or `text`. |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | *(empty = disabled)* | OTLP gRPC collector endpoint. |
| `PPROF_ENABLED` | `false` | Mounts `net/http/pprof` on the admin server when `true`. |

## Adapter Environment Variables

### PostgreSQL (`appkit/postgres`)

| Variable | Default | Description |
| --- | --- | --- |
| `POSTGRES_DSN` / `POSTGRES_DSN_FILE` | — | Full connection URL (alternative to discrete `POSTGRES_HOST` fields). |
| `POSTGRES_HOST` / `POSTGRES_PORT` | — / `5432` | Discrete PostgreSQL host and port. |
| `POSTGRES_DB` / `POSTGRES_USER` | — | Database name and role (required when `POSTGRES_HOST` is set). |
| `POSTGRES_PASSWORD` / `POSTGRES_PASSWORD_FILE` | — | Password for `POSTGRES_AUTH_MODE=password`. |
| `POSTGRES_AUTH_MODE` | `password` | `password` or `iam` (AWS RDS IAM tokens via `BeforeConnect`). |
| `POSTGRES_AWS_REGION` | `AWS_REGION` | AWS region for RDS IAM token signing. |
| `POSTGRES_SSLMODE` | `prefer` (`require` for `iam`, `verify-full` with CA) | libpq SSL mode (`disable`, `allow`, `prefer`, `require`, `verify-ca`, `verify-full`). |
| `POSTGRES_SSLROOTCERT` | — | Path to PEM CA bundle. |
| `POSTGRES_MAX_CONNS` | `20` | `pgxpool` maximum connections. |

### Kafka (`appkit/kafka`)

| Variable | Default | Description |
| --- | --- | --- |
| `KAFKA_BROKERS` | — | Comma-separated bootstrap servers. |
| `KAFKA_CONSUMER_GROUP` | caller default | Consumer group ID. |
| `KAFKA_ALLOW_AUTO_TOPIC_CREATION` | `false` | Sets `kafka.Config.AllowAutoTopicCreation`. Publishers can request missing topics if the broker permits it. [Provision normal and DLQ topics](delivery.md#kafka-delivery) before starting the worker. |
| `KAFKA_AUTH_MODE` | `none` | `none`, `scram-sha-256`, `scram-sha-512`, `aws-msk-iam`, or `tls`. |
| `KAFKA_TLS_ENABLED` | `false` (`true` for `aws-msk-iam`, `tls`, or any `KAFKA_TLS_*_FILE`) | Enables TLS 1.2+ transport. |
| `KAFKA_TLS_CA_FILE` | — | Optional PEM CA bundle path. |
| `KAFKA_TLS_CERT_FILE` / `KAFKA_TLS_KEY_FILE` | — | Client certificate and key paths for mTLS (must be paired). |
| `KAFKA_SASL_USERNAME` | — | SASL username for SCRAM modes. |
| `KAFKA_SASL_PASSWORD` / `KAFKA_SASL_PASSWORD_FILE` | — | SASL password for SCRAM modes. |
| `KAFKA_AWS_REGION` | `AWS_REGION` | Optional AWS region for `aws-msk-iam`. |

### Object Storage (`appkit/s3`)

| Variable | Default | Description |
| --- | --- | --- |
| `S3_BUCKET` | — | Target bucket name. |
| `S3_REGION` | `AWS_REGION` or `us-east-1` | Bucket region. |
| `S3_ENDPOINT` / `S3_PUBLIC_ENDPOINT` | — | Custom internal/public endpoints (omit for AWS S3). |
| `S3_USE_PATH_STYLE` | `false` | `true` for path-style stores (e.g. SeaweedFS/Garage); `false` for AWS S3. |
| `S3_ACCESS_KEY_ID` / `S3_SECRET_ACCESS_KEY` (or `*_FILE`) | — | Optional static credentials; omit for ambient AWS IAM. |
| `S3_AUTO_CREATE_BUCKET` | `false` | Enable `HeadBucket` and creation of a missing bucket during `Start`. |
| `S3_READY_CHECK_INTERVAL` | `30s` | Cache the readiness probe result for this duration. Set `0s` to skip `HeadBucket` in `Ready`. |

Use `data, info, err := client.GetBounded(ctx, key, 8<<20)` to read objects up to 8 MiB. The helper closes the body and returns no partial data. It rejects missing or negative lengths with `s3.ErrUnknownSize` and oversized objects with `s3.ErrObjectTooLarge` before reading the body. A short stream returns `io.ErrUnexpectedEOF`. A limit of zero accepts only a declared empty object.

For streaming, call `Get` and close the returned body. Check `info.SizeKnown` before relying on `info.Size` from `Get` or `Head`. A chunked response can report zero with `SizeKnown == false`.

For a strict S3-compatible endpoint such as Cloudflare R2, set `S3_ENDPOINT` to the store's S3 API origin and configure the client before calling `s3.NewClient`. This example uses `aws` from `github.com/aws/aws-sdk-go-v2/aws` and refuses redirects.

```go
cfg := s3.LoadConfig(loader)
cfg.HTTPClient = &http.Client{
    Timeout: 15 * time.Second,
    CheckRedirect: func(*http.Request, []*http.Request) error {
        return http.ErrUseLastResponse
    },
}
cfg.ResponseChecksumValidation = aws.ResponseChecksumValidationWhenRequired
```

The HTTP timeout covers one attempt including the body read. Set a context deadline to cover SDK retries too. `WhenRequired` omits the optional `X-Amz-Checksum-Mode: ENABLED` header on `GetObject`. Request checksum calculation remains `WhenRequired`. Leaving both fields unset preserves the SDK's HTTP client and response checksum policy.

### Outbox (`outbox.LoadConfig`)

Polling defaults to `OUTBOX_POLL_INTERVAL=250ms` and `OUTBOX_LISTEN=false`. Match `OUTBOX_TABLE=appkit_outbox` to the writer and schema. `OUTBOX_CONCURRENCY_MODE` accepts `leader` (default) or `skip_locked`. A batch of up to `OUTBOX_BATCH_SIZE=100` reserves one event at a time. `OUTBOX_PUBLISH_TIMEOUT=5s` sets `RelayConfig.PublishTimeout` **per send**. Claims use a separate renewable 15s database lease. A recorded failure at `OUTBOX_MAX_ATTEMPTS=10` parks the event. `OUTBOX_RETENTION=72h` controls published-row pruning (zero disables it). Drain old relays and [apply the lease migration](delivery.md#outbox-rollout-and-rollback) before starting the new relay.

### Redis (`appkit/redis`), Cassandra (`appkit/cassandra`), Realtime (`appkit/realtime`)

- **Redis:** `REDIS_ADDR`, `REDIS_PASSWORD` / `REDIS_PASSWORD_FILE`, `REDIS_DB` (0), `REDIS_POOL_SIZE` (20). The address is required. The loader rejects negative DB numbers and nonpositive pool sizes. A zero value in a direct Go `Config` selects the driver pool default. Pool size sets base capacity. It does not impose a total socket cap across ordinary and pipeline connections.
- **Redis transport** uses plaintext and password authentication for the default user. `Config` has no TLS, ACL username, certificate, hard connection cap or socket timeout fields. Use a protected local connection or a separately configured client for TLS. Go-redis defaults govern dial, socket and pool timeouts. Supply deadlines for startup and probes. A failed startup leaves `Raw()` nil. After a transient outage, `Ready` pings again. For credential rotation, stop the old client and create a fresh one. Tracing omits command arguments and shutdown releases pool metric callbacks without closing shared providers.
- **Cassandra (Experimental)** `CASSANDRA_HOSTS`, `CASSANDRA_KEYSPACE`, `CASSANDRA_USERNAME`, `CASSANDRA_PASSWORD` / `CASSANDRA_PASSWORD_FILE`.
- **Realtime (Centrifugo, Experimental)** `CENTRIFUGO_API_URL`, `CENTRIFUGO_API_KEY` / `CENTRIFUGO_API_KEY_FILE`.

## Dual-Backend Matrix (AWS Managed vs In-Cluster)

Example profiles assume the respective loaders, compatible endpoints and working credentials. Budget an extra session for [Outbox LISTEN](delivery.md#postgresql-outbox). Reconnects use the pool authentication hook.

| Adapter | AWS Managed Profile | In-Cluster / Self-Hosted Profile |
| --- | --- | --- |
| **PostgreSQL** | `POSTGRES_HOST`, `POSTGRES_AUTH_MODE=iam` (or `POSTGRES_PASSWORD_FILE`), `POSTGRES_AWS_REGION`, `POSTGRES_SSLMODE=verify-full`, `POSTGRES_SSLROOTCERT` | `POSTGRES_HOST` or `POSTGRES_DSN_FILE`, `POSTGRES_PASSWORD_FILE`, `POSTGRES_SSLMODE=verify-full`, `POSTGRES_SSLROOTCERT` |
| **Object Storage** | `S3_BUCKET`, `S3_REGION`, `S3_USE_PATH_STYLE=false`, ambient IAM (no static keys or custom endpoint) | `S3_BUCKET`, `S3_ENDPOINT`, `S3_PUBLIC_ENDPOINT`, `S3_USE_PATH_STYLE=true`, `S3_ACCESS_KEY_ID_FILE`, `S3_SECRET_ACCESS_KEY_FILE` |
| **Kafka** | `KAFKA_BROKERS`, `KAFKA_AUTH_MODE=aws-msk-iam`, `KAFKA_AWS_REGION` (TLS enabled automatically) | `KAFKA_BROKERS`, `KAFKA_TLS_ENABLED=true`, `KAFKA_TLS_CA_FILE`, `KAFKA_AUTH_MODE=scram-sha-512` or `tls` |

## Related Documents

- [Orders service example](orders.md)
- [Documentation Index](README.md)
- [Architecture and Package Boundaries](architecture.md)
- [Minimal Consumer Verification](minimal-consumer.md)
