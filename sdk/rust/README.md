# AppKit Rust workspace

This Cargo workspace is independent of the Go module. Both crates are unpublished.

- [appkit-fs-conformance](crates/appkit-fs-conformance/src/lib.rs) supplies std-only Unix tests for a product's `[dev-dependencies]`.
- [appkit-fs](crates/appkit-fs/src/lib.rs) is a prototype for private creation and regular-file access bit preservation. Its only direct runtime dependency is `tempfile`. The starter uses neither crate.

Run from this directory on Linux with the pinned Rust toolchain. The comparison needs the public dependencies in Cargo.lock. The process tests require a local filesystem and Rust's standard test runner. The FIFO regression test uses `mkfifo`.

```sh
umask 022
cargo fmt --all -- --check
cargo clippy --workspace --all-targets --locked -- -D warnings
cargo test --workspace --locked
cargo build --workspace --locked
cargo tree --workspace --locked -e features
cargo tree --workspace --locked -d
cargo tree --locked -p appkit-fs-conformance -e normal,features
cargo tree --locked -p appkit-fs -e normal,features
```

Expect seven comparison and negative tests plus three prototype tests. The prototype replaces a symlink entry without following it and refuses observed directories and special files. Use a trusted directory where the destination type cannot change during replacement. A non-Unix build skips those tests and supplies no pilot evidence. See [the guide](../../docs/rust.md) and [AppKit-11](../../docs/adr/11-rust.md).
