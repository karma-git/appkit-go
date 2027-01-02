# AppKit Rust pilot guide

See [AppKit-11 — Rust shared checks, conformance tests, and crate extraction criteria](adr/11-rust.md) for the architecture decision and [Profile CLI pilot](profiles.md) for general CLI workflows.

## Headless-first workspace starter

`appkit new <name> --profile rust-desktop` scaffolds a minimal, offline-capable Cargo workspace aligned with the Rust Engineering Standard:

```text
<name>/
  .gitignore
  .pre-commit-config.yaml
  Cargo.lock
  Cargo.toml
  Taskfile.yml
  rust-toolchain.toml
  crates/
    <name>-core/
      Cargo.toml
      src/lib.rs
    <name>-cli/
      Cargo.toml
      src/main.rs
```

- `crates/<name>-core` holds pure domain logic (`std`-only by default).
- `crates/<name>-cli` is a thin adapter calling `<name>-core` with zero GUI (`iced`, GPUI, `winit`, `wgpu`), async (`tokio`), or SQLite dependencies forced into the starter.
- `.pre-commit-config.yaml` defines `repo: local` hooks with stable `lint` and `test` IDs; `Taskfile.yml` wraps `pre-commit` for `task lint` and `task test`, and runs `cargo build --workspace --locked` for `task build`.
- New projects start unmanaged (no `.appkit-check`). Opt into managed checks explicitly with `appkit adopt checks --profile rust-desktop`.

```sh
appkit new notes --profile rust-desktop
cd notes
git init
task lint
task test
task build
cargo run --locked --offline
```

## Managed `.appkit-check` rules

Adopting checks for `rust-desktop` manages only `.appkit-check` and never edits `Cargo.toml`, `Cargo.lock`, `Taskfile.yml`, `.pre-commit-config.yaml`, or tasks belonging to other languages (such as Python in mixed repositories).

- **v1 (adopted):** runs `cargo test --workspace --locked` and `cargo build --workspace --locked`.
- **v2 (upgraded):** adds `cargo fmt --all -- --check`, `cargo clippy --workspace --all-targets --locked -- -D warnings`, and headless dependency verification via `cargo tree --locked --no-default-features -e features` (failing if `iced`, `iced_core`, `iced_winit`, `gpui`, `winit`, or `wgpu` appear in the headless dependency tree) before running locked tests and builds.

Workspaces that add an optional GUI crate alongside headless crates should set `default-members` in the workspace `Cargo.toml` to the headless crates (or gate the GUI dependency behind an optional feature) so `cargo tree --locked --no-default-features -e features` checks the headless build cleanly.

## Shared conformance tests (`sdk/rust/`)

`sdk/rust/` is an independent Cargo workspace inside this repository so the root Go module (`github.com/karma-git/appkit-go`) remains undisturbed.

`appkit-fs-conformance` has **zero non-`std` runtime dependencies** (`cargo tree --locked --workspace -e normal,features` prints only `appkit-fs-conformance`). Products add it under `[dev-dependencies]` and plug their file-write function into the four ADR scenarios:

```rust
use std::io;
use std::path::Path;

use appkit_fs_conformance::{FnWriter, SuiteConfig, assert_conformance};

#[test]
fn atomic_write_conformance() {
    let writer = FnWriter::new(|path: &Path, bytes: &[u8]| -> io::Result<()> {
        my_product::write_file_atomically(path, bytes)
    });
    assert_conformance(&writer, &SuiteConfig::owner_only_preserving());
}
```

For streaming or staged writers, implement `AtomicFileWriter::write_stream` so the suite also exercises mid-write I/O errors and panic unwinds before replacement.

Run the workspace checks from `sdk/rust/`:

```sh
cd sdk/rust
cargo fmt --all -- --check
cargo clippy --workspace --all-targets --locked -- -D warnings
cargo test --locked
cargo tree --locked --workspace -e features
```

## Pilot comparison: `tempfile` vs `atomic-write-file`

Measured on **Linux 7.2.15 `x86_64`**, **`ext4`**, **`rustc 1.97.0`** (`sdk/rust/crates/appkit-fs-conformance/tests/pilot_comparison.rs`):

| Criterion | `tempfile` `3.27.0` (raw) | `tempfile` `3.27.0` (adapted) | `atomic-write-file` `0.3.1` (raw) | `atomic-write-file` `0.3.1` (adapted) |
| --- | --- | --- | --- | --- |
| Bare `name` vs `./name` vs `dir/name` | `NamedTempFile::new_in` works, but `create_dir_all` / `metadata` on `Path::parent() == Some("")` fails with `ENOENT` unless normalized | Pass (`parent` normalized `"" -> "."`) | Pass natively | Pass natively |
| Mid-write I/O error before replacement | Existing file intact; 0 leftovers | Existing file intact; 0 leftovers | Existing file intact; 0 leftovers | Existing file intact; 0 leftovers |
| Panic / unwind abort before replacement | Existing file intact; 0 leftovers | Existing file intact; 0 leftovers | Existing file intact; 0 leftovers | Existing file intact; 0 leftovers |
| Failed commit onto existing directory (`EISDIR`) | Existing files intact; 0 leftovers (`PersistError` drops temp file) | Existing files intact; 0 leftovers | Existing files intact; **leaks hidden sibling temp file** (`.occupied-dir.<rand>`) | Existing files intact; 0 leftovers (pre-check rejects directory target) |
| Concurrent writers + concurrent readers | Pass (120+ writes, 0 torn reads, 0 leftovers) | Pass (120+ writes, 0 torn reads, 0 leftovers) | Pass (120+ writes, 0 torn reads, 0 leftovers) | Pass (120+ writes, 0 torn reads, 0 leftovers) |
| New file Unix permissions | `0o600` (owner-only) | `0o600` (owner-only) | Process umask default (`0o644` under `0o022`) | `0o600` (owner-only via adapter `set_permissions`) |
| Replacing existing `0o640` file | Tightens to `0o600` (fails `PreserveExisting`) | Preserves `0o640` (copies `mode & 0o777` before `persist`) | Preserves `0o640` natively | Preserves `0o640` natively |
| Power-loss durability (`fsync` file + dir) | Not performed by `persist()` | Product responsibility | Not guaranteed across all platforms/dirs | Product responsibility |
| Extra adapter code needed for owner-only creation + preserve existing | Parent normalization (~4 lines) + copy existing mode (~8 lines) | Included (~12 lines total) | Directory pre-check (~6 lines) + restrict new files to `0o600` (~6 lines) | Included (~12 lines total) |
| Transitive dependency weight | Lightweight (`fastrand`, `getrandom`, `once_cell`, `rustix`) | Same | Heavier (`nix`, `rand`, `chacha20`, `libc`) | Same |

### Findings and recommendation

1. **`tempfile` is the stronger default base crate.** It has a lighter dependency footprint, creates `0o600` files by default, and cleans up temporary files on drop *and* on failed `persist()` without leaving orphaned `.occupied-dir.*` files behind.
2. **Neither crate eliminates product adapter code on its own** when a product requires both owner-only creation (`0o600`) and preserving existing Unix permission bits on replacement (Lalia's policy), or parent directory creation on bare filenames.
3. **Do not extract a runtime `appkit-fs` crate yet.** Keep `appkit-fs-conformance` as the shared `dev-dependencies` harness first and run it against Lalia, Stream Desk, and Lumo to verify whether at least two products genuinely duplicate identical adapter guarantees before introducing a shared runtime dependency.
