# AGENTS.md — appkit-go

## Repository Contract

- **Language:** English only across documentation, code comments, identifiers, commit messages, and pull requests.
- **Module path:** `github.com/karma-git/appkit-go` with idiomatic Go package layout (`appkit/`, `cmd/`, `proto/`, `gen/`, `docs/`, `hack/`). Do not introduce `src/` or empty placeholder directories.
- **Documentation:** Keep Markdown guides under `docs/` with [`docs/README.md`](docs/README.md) as the table of contents using relative links.
- **Single source of truth for quality checks:** [`.pre-commit-config.yaml`](.pre-commit-config.yaml) defines pinned hook revisions and stable `lint` and `test` hook IDs. Hooks call native tools or `hack/` scripts directly; [`Taskfile.yml`](Taskfile.yml) wraps `pre-commit`; CI wraps `task`. Never create circular `Taskfile` <-> `pre-commit` invocations.

## Architecture Invariants

1. **Stdlib-only core:** `appkit` and `appkit/config` must import only Go standard library packages. Never add third-party, Kubernetes, database, broker, or RPC dependencies to core packages.
2. **Explicit optional adapters:** Infrastructure integrations (`obs`, `httpserver`, `rpc`, `postgres`, `redis`, `kafka`, `cassandra`, `s3`, `outbox`, `realtime`, `mcp`) live in separate sub-packages and are wired explicitly. Register lifecycle components and migrators via `app.Register(...)` or `app.RegisterMigrator(...)`.
3. **Minimal consumer guarantee:** A consumer importing only `appkit` and `appkit/config` must pull zero third-party packages in `go list -deps`, zero indirect requirements after `go mod tidy`, and zero adapter symbols in the compiled binary. This is enforced by `hack/check-minimal-consumer.sh`.
4. **Generated code:** Never hand-edit files under `gen/`. Update `.proto` contracts under `proto/` and run `task generate`.
5. **Secrets and security:** Configuration loaders support `<KEY>_FILE` indirection. Do not commit secrets or require live cloud/production services for unit tests.

## Verification

Before concluding any change, run:

```sh
task lint
task test
task build
```

When modifying `.proto` files, also run `task generate` and verify `git diff --exit-code gen/` after regeneration.
