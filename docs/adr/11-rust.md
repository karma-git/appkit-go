# AppKit-11 — Rust shared checks, conformance tests, and crate extraction criteria

**Status** Accepted for the pilot (2027-01-02)

## Context

Five Rust projects use different architectures and dependency stacks:

- **Lumo** shares one core across local GUI (`iced`), CLI, and stdio MCP without a network server.
- **Stream Desk** runs a local OBS server with a mobile/browser controller, SQLite, and an optional desktop GUI feature.
- **Lalia** combines Python and Rust in one repository and enforces owner-only creation with preserved Unix permission bits on replacement.
- **Lexis** (`greek`) separates its dictionary core and SQLite storage from a GPUI interface.
- **h-cli / Mothership** builds a headless CLI catalog with SQLite, JSON output, and strict exit-code contracts.

All five benefit from one build and quality standard, while each product owns its crate composition, UI, domain dependencies, and packaging.

During independent pull-request reviews, both Lalia (`session.json`) and Stream Desk (`out.svg`) fixed the same edge case when writing files by bare filename without a directory component: `Path::parent()` returns `Some("")` rather than `None`, so falling back to `"."` only on `None` fails when calling `fs::create_dir_all`, `fs::metadata`, or directory `open` on the empty path. Both products need the same regression test before deciding whether a shared runtime crate is warranted.

## Decision

Develop AppKit Rust incrementally inside AppKit. Every Rust repository can adopt the check profile first. For repeated file or runtime operations, introduce shared conformance tests before extracting a runtime library. Extract an independent library crate only when at least two products perform the same operation with identical guarantees and duplicate adapter code on top of `std` or an off-the-shelf crate.

### Boundaries

| Layer | AppKit provides | Application owns |
| --- | --- | --- |
| Check profile (`rust-desktop`) | Rules for `task lint`, `task test`, `task build`, `--locked` builds, and headless `cargo tree -e features` checks | Workspace crates, target platforms, non-Rust tasks (such as Python), packaging |
| New project starter | Minimal headless-first Cargo workspace (`core` + thin `cli`), `Cargo.lock`, `rust-toolchain.toml`, `Taskfile.yml`, `.pre-commit-config.yaml` | Product source code, screens, GUI/MCP/server adapters, entry points after scaffolding |
| Shared conformance tests | Reusable scenario suite added via `[dev-dependencies]` (`appkit-fs-conformance`, `std`-only runtime) | Thin adapter calling the product's write function and product-specific policy assertions |
| Libraries | Small independent crates for operations proven across multiple products | Crate and version choice, access policy, data formats, domain integrations, error handling |

### Dependency direction and placement

- **Dependency direction.** CLI, GUI, MCP, and server adapters depend on the product core. The product core may depend on an independent AppKit crate, never the reverse. Synchronous headless utilities must build and run without Tokio, SQLite, or GUI crates (`iced`, GPUI, `winit`, `wgpu`).
- **Placement.** Keep the CLI and `rust-desktop` profile in `karma-git/appkit-go` during the pilot. Host shared Rust conformance crates in an independent Cargo workspace under `sdk/rust/` so the root Go module (`github.com/karma-git/appkit-go`), Go dependency graph, and module tags remain untouched. Shared reusable CI workflows stay in `karma-git/quiet-llama`. Publishing crates to `crates.io` requires a separate decision.
- **Ownership and upgrades.** Follow [AppKit-09](09-monorepo.md). `appkit doctor` and `appkit upgrade plan` inspect without mutating files or executing project commands. Explicit `appkit adopt checks --profile rust-desktop` manages only `.appkit-check`. Local edits to `.appkit-check` block upgrades and print a conflict error. `Cargo.toml`, `Cargo.lock`, shared `Taskfile.yml`, other-language tasks, and product source code remain owned by the application.

### First pilot — deciding whether `appkit-fs` is needed

1. **Establish baseline behavior.** Plug the file-write functions from Lalia and Stream Desk into `appkit-fs-conformance` in temporary directories, then run the same suite against Lumo without changing expected results. Record results, OS, filesystem, and permission-policy differences for each product.
2. **Compare off-the-shelf crates.** Run the identical suite against `tempfile` (`NamedTempFile::persist`) and `atomic-write-file` (`AtomicWriteFile::open` + `commit`) and record what extra adapter code each product still needs.
3. **Apply the extraction gate.** If an off-the-shelf crate meets requirements directly, keep only the conformance tests. If at least two products duplicate identical path, permission, or error-handling adapter code with matching guarantees, prototype a narrow `appkit-fs` crate in both and validate on a third product only when requirements match. Product-name conditionals inside a shared crate are a trigger to narrow its scope.

| Scenario | Criterion |
| --- | --- |
| `name`, `./name`, `dir/name` | Bare filename and `./name` produce identical content, metadata, and zero leftover temp files (catching `Path::parent() == Some("")`). `dir/name` writes inside the named directory. |
| Write error or abort before replacement | Existing target remains completely readable. Leftover temp files are explicitly accounted for per failure mode (invalid target, mid-write error, abort/unwind). |
| Concurrent writers replacing an existing file | Concurrent readers always observe one complete, valid version with no missing-file window or torn read. Conflict resolution and file locking remain product-owned. |
| Creation and replacement permissions | Verify created file mode and replacement behavior (preserving existing regular Unix permission bits vs restricting to owner-only). Do not impose a shared default when product policies diverge. |

The pilot covers creating and replacing regular files within one local filesystem. Power-loss durability (`fsync` on file and parent directory), Lumo's no-overwrite import check, and Lalia's model-download locks remain in product code.

### Initial off-the-shelf pilot results

Executed on Linux `x86_64` (`ext4`, `rustc 1.97.0`) in `sdk/rust/crates/appkit-fs-conformance/tests/pilot_comparison.rs` (see [Rust pilot guide](../rust.md) for the full table):

- **`tempfile` `3.27.0` (`NamedTempFile::persist`):** Cleans up temporary files on drop and on failed `persist()` (0 leftovers), creates `0o600` owner-only files, and passes concurrent replacement with a small dependency tree. Requires thin adapter code to normalize empty `Path::parent()` before directory operations (`create_dir_all`/`metadata`) and to copy existing regular Unix permission bits (`mode & 0o777`) when a product wants `PreserveExisting` on replacement. Does not `fsync` file or parent directory.
- **`atomic-write-file` `0.3.1` (`AtomicWriteFile::open` + `commit`):** Handles bare filenames natively, cleans up on drop before `commit()`, creates files using process `umask` (for example `0o644` under `0o022`), and preserves existing permissions on replacement. **Finding:** when `commit()` fails on rename onto an existing directory (`EISDIR`), `atomic-write-file` `0.3.1` leaves a hidden sibling temp file (`.occupied-dir.<rand>`) behind, and enforcing owner-only new files (`0o600`) still requires custom adapter code.
- **Pilot status:** Keep `appkit-fs-conformance` as the shared `dev-dependencies` harness and `tempfile` as the preferred default base crate; defer extracting a runtime `appkit-fs` crate until real product runs across Lalia, Stream Desk, and Lumo confirm duplicated adapter logic with identical guarantees.

## Alternatives

| Option | Benefit | Cost |
| --- | --- | --- |
| Starter template only | Minimal maintenance | Existing applications fix the same bugs (such as empty `Path::parent()`) independently |
| Single monolithic Rust SDK with mandatory runtime lifecycle | Uniform startup | Synchronous CLIs and desktop apps inherit shared lifecycle and release coupling |
| Separate `appkit-rust` repository from day one | Independent release cadence | Profile rules, starter template, CLI, and conformance tests split across repositories before real consumers exist |
| **Chosen:** check profile, shared conformance tests, and selective crates | Incremental adoption verified on real products | Requires thin product test adapters and explicit version compatibility checks |

Design precedents: Parity Common ([PR #301](https://github.com/paritytech/parity-common/pull/301)) for shared conformance suites across implementations, Meta Rust Shed for independent opt-in crates, COSMIC (`libcosmic` / `cosmic-app-template`) for separating templates from UI toolkits, Abscissa for testing generated CLIs, Cloudflare Foundations for incremental observability/config extraction, and Zed GPUI for extracting a dedicated repository only after multiple independent consumers emerge.

## Consequences

- Profile rules and Rust conformance crates version independently from Go SDK releases and Helm charts.
- Future library candidates follow the same two-consumer rule: SQLite version verification (`rusqlite 0.39+` / bundled SQLite `3.51.3+` across Stream Desk, Lexis, and Mothership), logging setup preserving clean `stdout` JSON/NDJSON streams, and layered configuration loading.
- Desktop UI remains product-owned until at least two products share a component with matching behavior and accessibility requirements.
- Extracting a separate `appkit-rust` repository should be revisited only when Rust library consumers need an independent release cadence that conflicts with CLI co-location.

## Verification

- **New project:** Scaffold with `appkit new <name> --profile rust-desktop`, run `task lint`, `task test`, and `task build` with `--locked`, verify `cargo tree --locked --no-default-features -e features` contains no GUI crates (`iced`, `gpui`, `winit`, `wgpu`), and run the CLI offline without a server or credentials.
- **Existing project (including mixed Python + Rust):** Run `appkit doctor` (report-only), `appkit adopt checks --profile rust-desktop`, inspect `appkit upgrade plan --patch` (confirming only `.appkit-check` changes), apply, run `sh .appkit-check`, confirm via `appkit confirm checks`, verify repeat `upgrade plan --patch` is empty, verify local edits to `.appkit-check` are refused, and confirm `Cargo.toml`, `Cargo.lock`, `Taskfile.yml`, and Python tasks stay byte-for-byte unchanged.
- **Shared workspace (`sdk/rust/`):** Run `cargo fmt --all -- --check`, `cargo clippy --workspace --all-targets --locked -- -D warnings`, `cargo test --locked`, and `cargo tree --locked --workspace -e features` alongside root Go `task lint`, `task test`, and `task build`.
- **Rollback:** Keep check-profile updates and library adoption in separate commits. Revert the specific commit, restore `Cargo.lock` if dependencies changed, and re-run product tests. Pilot 1 performs no user data migration.

## Implementation

- [Rust pilot guide and crate comparison](../rust.md)
- [Profile CLI guide](../profiles.md)
- [CLI starter generation](../../cmd/appkit/internal/pilot/create.go), [profile rules](../../cmd/appkit/internal/pilot/pilot.go), [CLI tests](../../cmd/appkit/internal/pilot/pilot_test.go), and [smoke script](../../cmd/appkit/smoke.sh)
- [Rust workspace](../../sdk/rust/README.md), [conformance harness](../../sdk/rust/crates/appkit-fs-conformance/src/lib.rs), and [pilot comparison tests](../../sdk/rust/crates/appkit-fs-conformance/tests/pilot_comparison.rs)
