# AppKit-11 — Rust shared checks, conformance tests, and crate extraction criteria

**Status** Proposed, pilot completed on 2027-01-02

## Context

Rust applications range from a synchronous command-line tool to a mixed-language
workspace or a desktop editor. A build profile can serve all three. Runtime
dependencies and file access policies vary.

Two applications independently fixed a bug involving a literal bare filename.
Its parent is `Some("")`, so a fallback for `None` alone still passes an empty
path to directory operations such as `metadata`. Test the actual writer with
these inputs before deciding what code to share.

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
- **Placement.** Keep the CLI and `rust-desktop` profile in `karma-git/appkit-go` during the pilot. Host shared Rust conformance crates in an independent Cargo workspace under `sdk/rust/` so the root Go module (`github.com/karma-git/appkit-go`), Go dependency graph, and module tags remain untouched. Shared reusable CI stays in its existing infrastructure. Publishing crates to `crates.io` requires a separate decision.
- **Ownership and upgrades.** Follow [AppKit-09](09-monorepo.md). `appkit doctor` and `appkit upgrade plan` inspect without mutating files or executing project commands. Explicit `appkit adopt checks --profile rust-desktop` manages only `.appkit-check`. Local edits to `.appkit-check` block upgrades. Only `appkit doctor --diff` prints the local changes for private inspection. `Cargo.toml`, `Cargo.lock`, shared `Taskfile.yml`, other-language tasks, and product source code remain owned by the application.

Rust checks v4 and the starter reject known GUI package families in the
selected feature tree before compilation, including renamed and transitive
dependencies. Each selected package must emit a binary or library artifact
even when Cargo reports success. The check uses the Python 3 standard
library to read Cargo JSON. The generated product still needs only Rust.

### File replacement pilot

We ran one Unix suite in disposable copies of two applications, A and B,
then [Lumo](https://github.com/karma-git/lumo/tree/750e88e55bfb29af43b798c673b008f38690745f),
then against two off-the-shelf crates. We tested the prototype only after
comparing the original functions. Results below are for local ext4 on
Linux 7.2.15 x86_64 with umask `022`.

| Writer | New / replace 0640 / replace 01740 | Leftovers after write error / process exit / directory rejection |
| --- | --- | --- |
| A | 0600 / 0640 / 0740 | 0 / 1 / 0 |
| B | 0600 / 0600 / 0600 | 0 / 1 / 0 |
| Lumo | 0600 / 0640 / 0740 | 0 / 1 / 0 |
| Raw `tempfile` 3.27.0 | 0600 / 0600 / 0600 | 0 / 1 / 0 |
| Raw `atomic-write-file` 0.3.1 | 0644 / 0640 / 01740 | 0 / 1 / 1 |
| Adapted `atomic-write-file` | 0600 / 0640 / 0740 | 0 / 1 / 0 |
| `appkit-fs` over `tempfile`, standalone and inside A and Lumo | 0600 / 0640 / 0740 | 0 / 1 / 0 |

All writers accepted `name`, `./name` and `dir/name`. The original remained
intact on both injected write failure and pre-replacement process exit.
During 64 synchronized publications per run the reader observed only whole
known versions. These are visibility observations on one filesystem.
Power-loss durability, Windows and macOS remain unverified.

**Extraction decision.** A and Lumo duplicate same-directory staging,
empty-parent handling, ordinary permission copying for regular files,
file sync and error propagation. Raw `tempfile` discards existing access
bits. Raw `atomic-write-file` preserves special bits and its default new
mode depends on umask. It also left a sibling on a failed directory commit.
Keep a narrow, unpublished [prototype](../../sdk/rust/crates/appkit-fs/src/lib.rs)
for the matching pair. B requires private replacements and can use
`tempfile` directly with its own sync and error handling. It did not receive
the prototype. No consumer has been migrated.

The prototype targets ordinary files in trusted directories. It replaces
a symlink entry without following the link. It rejects observed directories
and special files such as FIFOs before rename. Callers must rule out a
concurrent change of file type between inspection and publication.

Keep import without overwrite, data formats, access policy selection,
locks, conflict resolution and UI in applications. Recheck each consumer
before a release, including legacy data, stdout JSON or NDJSON and exit
codes. See the [pilot procedure](../rust.md) for reproduction and rollback.

## Alternatives

| Option | Benefit | Cost |
| --- | --- | --- |
| Starter template only | Minimal maintenance | Existing applications fix the same bugs (such as empty `Path::parent()`) independently |
| Single monolithic Rust SDK with mandatory runtime lifecycle | Uniform startup | Synchronous CLIs and desktop apps inherit shared lifecycle and release coupling |
| Separate `appkit-rust` repository from day one | Independent release cadence | Profile rules, starter template, CLI, and conformance tests split across repositories before real consumers exist |
| **Chosen** check profile, shared conformance tests, and selective crates | Incremental adoption verified on real products | Requires thin product test adapters and explicit version compatibility checks |

Design precedents include Parity Common ([PR #301](https://github.com/paritytech/parity-common/pull/301)) for shared conformance suites across implementations, Meta Rust Shed for independent opt-in crates, COSMIC (`libcosmic` / `cosmic-app-template`) for separating templates from UI toolkits, Abscissa for testing generated CLIs, Cloudflare Foundations for incremental observability/config extraction, and Zed GPUI for extracting a dedicated repository only after multiple independent consumers emerge.

## Consequences

- Profile rules and Rust conformance crates version independently from Go SDK releases and Helm charts.
- Future library candidates include SQLite version checks, logging with clean JSON/NDJSON stdout and layered configuration. Each needs two matching consumers.
- Desktop UI remains product-owned until at least two products share a component with matching behavior and accessibility requirements.
- Extracting a separate `appkit-rust` repository should be revisited only when Rust library consumers need an independent release cadence that conflicts with CLI co-location.

## Verification

- [The CLI smoke test](../../cmd/appkit/smoke.sh) exercises both new starters,
  checks-only upgrades and rollback. Its [offline Rust fixtures](../../cmd/appkit/rust-smoke.sh)
  cover renamed GUI dependencies, disabled targets and cold and cached builds.
- A mixed Python and Rust copy passed checks-only adoption, confirmation,
  repeat planning, edit refusal and byte comparison after rollback.
- [Workspace checks](../../sdk/rust/README.md) run independently of the
  root Go gates and require no private sources. Product experiments used
  separate disposable trees and restored the original source and lockfiles.

## Implementation

- [Rust pilot guide and crate comparison](../rust.md)
- [Profile CLI guide](../profiles.md)
- [CLI starter generation](../../cmd/appkit/internal/pilot/create.go), [profile rules](../../cmd/appkit/internal/pilot/pilot.go), [CLI tests](../../cmd/appkit/internal/pilot/pilot_test.go), and [smoke script](../../cmd/appkit/smoke.sh)
- [Rust workspace](../../sdk/rust/README.md), [conformance harness](../../sdk/rust/crates/appkit-fs-conformance/src/lib.rs), and [pilot comparison tests](../../sdk/rust/crates/appkit-fs-conformance/tests/pilot_comparison.rs)
