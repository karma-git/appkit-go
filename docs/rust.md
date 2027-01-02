# AppKit Rust pilot

[AppKit-11](adr/11-rust.md) records the decision and measured modes. The
[profile guide](profiles.md) covers ownership, review and rollback. Root
Go checks and the [Rust workspace checks](../sdk/rust/README.md) run
separately. Neither suite needs access to a consumer repository.

## Start a headless CLI

Install Task, Git, Python 3, pre-commit 4 or later and Rust 1.97.0 with
Clippy and rustfmt before going offline. Build the AppKit CLI as in the
profile guide. Run the following in a fresh directory outside any existing
repository.

```sh
export CARGO_NET_OFFLINE=true
appkit new notes --profile rust-desktop
cd notes
git init
task lint
task test
task build
cargo tree --locked --no-default-features -e features
cargo tree --locked --no-default-features -d
CARGO_TARGET_DIR="$(mktemp -d)" cargo run --locked --offline --no-default-features
```

The last command prints `notes-cli: ready`. Only the CLI and its std-only
product core appear in the tree. There is no GUI, server, credential,
Tokio or SQLite requirement. The application owns the generated files.
Local pre-commit hooks run `hack/check-rust.sh`. Before Git initialization
Task runs that same script directly.

Use Cargo `default-members` to separate headless packages from GUI members,
or gate GUI dependencies and binaries behind optional features. For one
package use `APPKIT_HEADLESS_PACKAGE=notes-cli task build` or set the same
variable for `sh .appkit-check`. The tree, Clippy, tests and build select
the same packages with `--locked --no-default-features`. Formatting covers
the workspace. Build and inspect GUI features separately to avoid feature
unification. The [guard](../cmd/appkit/internal/pilot/rust.sh) checks known
GUI package families at any depth before compilation. It checks Cargo
package names even when a dependency is renamed. Only the matching
`<name>-core` and `<name>-cli` pair in their starter paths is exempt,
so a project called `wayland` can still build. The guard cannot identify
every native library or detect a display requirement in application code.

The script uses Python 3's standard library to read Cargo metadata and
compiler messages. There is no Python dependency in the application.
Lint and test run `cargo check` first. Build and the full managed check
use `cargo build`. Each selected package must emit a normal binary or
library artifact with its own package ID. Cached artifacts reported by
Cargo count. Tests, build scripts and old files on disk do not. A binary
gated by a disabled feature alone triggers `no enabled headless target`.

Run `bash cmd/appkit/smoke.sh` from AppKit for a clean build, execution with
an empty environment, a separate GUI member, a deliberately introduced
transitive GUI dependency and stale or empty dependency reports. The
[offline fixtures](../cmd/appkit/rust-smoke.sh) also exercise an aliased
`gpui-pre`, other GUI names, disabled targets and failed Cargo commands.

We also reproduced the published dependency case in a disposable starter.
Add `gpui = { package = "gpui-pre", version = "=0.3.16", default-features = false }`
to the CLI dependencies, call `gpui::px(10.0)` in `main` and regenerate
the lockfile with the required crates cached. Rust 1.100.0 built and ran
the CLI under v3. With v4, all three tasks and `sh .appkit-check` rejected
`gpui-pre` before compilation on Rust 1.97.0 and 1.100.0.

## Adopt checks only

Run [the review sequence](profiles.md#review-and-rollback) in the Cargo
workspace. Adoption creates the original v1 offline test rule. Exact v1,
v2 and v3 scripts upgrade directly to v4, including pending and confirmed
states for v2 and v3. Review the selected packages before confirming.
The product supplies its own lockfile and controls network access. Set
`CARGO_NET_OFFLINE=true` with a warm cache.

In a disposable mixed-language copy we ran doctor first, adopted checks,
inspected the patch and checked it with `git apply --check`. It touched only
`.appkit-check`. An external temporary Taskfile called `sh .appkit-check`
without editing project tasks. All 117 Rust tests passed. After confirmation,
the repeat patch was empty. An appended line blocked planning without appearing
in the error. Only `appkit doctor --diff` printed the private diff.
Restoring v1 and removing the adopted file returned the whole tree to its
original bytes, including both Cargo files, Python code,
task definitions and sources. A starter created by the CLI at `7a5ff58`
also upgraded from v2 with local screen edits intact and reversed cleanly.

## Run the file replacement suite

Use a disposable source copy and a temporary home. Add the absolute local
path to `sdk/rust/crates/appkit-fs-conformance` under the target package's
`[dev-dependencies]`. The suite itself has no normal dependencies. Use
one synchronous Rust test per writer and run it with Cargo's test runner.

For [Lumo at the tested revision](https://github.com/karma-git/lumo/tree/750e88e55bfb29af43b798c673b008f38690745f),
append this test in `crates/lumo-core/src/atomic.rs` in the copy.

```rust
#[test]
fn appkit_pilot() {
    use appkit_fs_conformance::{Policy, check, staged};
    use std::io::Write;

    let report = check(
        |path, data| replace_file(path, |out| {
            out.write_all(data)?;
            staged()
        }),
        Policy::Preserve,
    );
    assert_eq!((report.exit_leftovers, report.directory_leftovers), (1, 0));
}
```

```sh
export KIROCREW_SCRATCH="$(mktemp -d)"
cargo tree -p lumo-core -e normal
# Inspect Cargo.lock for only the new local dependency and its edge.
cargo test --locked -p lumo-core --lib appkit_pilot -- --nocapture
```

Require one passing test. A writer accepting only complete strings needs
a test-only `staged()?` immediately after its real staging write. Keep
the original error available to the test. The hook injects a returned
`WriteZero` after partial content or exits the process with code 71 before
publication, bypassing destructors. This simulates a failed write without
requiring an actual full disk.

Each child uses a separate working directory except the two writers racing
on the same file. Each passes the literal path to the product. The race
starts with a known file. Both writers stage a distinct 64 KiB version
each round and wait for the reader. The first round requires seeing both
publications in sequence. The next 31 release both writers together.
Reads must equal the previous version or one of the current pair. The
parent enforces a 20-second deadline and checks both child exit codes.
Negative controls cover an empty-parent lookup, in-place corruption,
lost access bits and an unknown concurrent version.

## Results and rollback

On Linux 7.2.15 x86_64, local ext4, umask `022`, consumer builds used Rust
1.100.0 and the standalone suite used 1.97.0. In order, A, B and Lumo passed
the same path, interruption and concurrency checks. One repeat observed
4,743, 3,675 and 5,142 reads respectively. Counts vary with scheduling.
All three left one staging file on process exit and none on a returned
error. See [the comparison table](adr/11-rust.md#file-replacement-pilot).

- Raw `tempfile` accepts the empty parent on this host. A metadata lookup
  on that same empty path fails. B needs private replacements. A and Lumo
  also need to preserve ordinary access bits on existing regular files.
- Raw `atomic-write-file` leaves a sibling on a failed directory commit.
  The [comparison adapter](../sdk/rust/crates/appkit-fs-conformance/tests/pilot_comparison.rs)
  rejects directories before opening, sets creation mode and clears special
  bits. That pre-check cannot prevent a concurrent directory substitution.
- The [prototype](../sdk/rust/crates/appkit-fs/src/lib.rs) instead adds
  empty-parent handling, a `.tmp` suffix, regular-file-only access copying,
  file sync and error conversion to `tempfile`. It replaces a symlink entry
  without touching the referent and rejects observed directories and
  special files, including FIFOs. Use a trusted directory and prevent
  changes of destination type during replacement. File sync alone cannot
  establish power-loss durability.

In fresh copies of A and Lumo we added the local `appkit-fs` dependency and
replaced just the callback writer body with `appkit_fs::replace(path, write)`.
Both passed the same suite. With the new test included, A passed 117 workspace
tests and Lumo passed 84 core and CLI tests, including MCP. After restoring
source, manifests and lockfiles, byte comparisons passed and the original
116 and 83 tests passed. To reproduce Lumo's wider checks, provide its
native ONNX dependency and run `cargo test --locked -p lumo-core -p lumo`
with the scratch directory set. These checks cover existing product fixtures,
JSON output and exit behavior. No live user data was used.

Keep checks and any library adoption in separate commits. Revert the relevant
commit, restore the matching lockfile and repeat product tests. Recheck file
formats, prior data, JSON and NDJSON output and exit codes in each product
before a release. No migration or publication is part of this pilot.
