# AppKit Rust workspace

Independent Cargo workspace for shared Rust conformance tests piloted under [AppKit-11](../../docs/adr/11-rust.md).

## Crates

- `crates/appkit-fs-conformance` — zero-dependency (`std`-only) conformance suite for local atomic file replacement, intended for `[dev-dependencies]` in Rust products. Includes pilot comparison tests against `tempfile` and `atomic-write-file`.

## Verification

Run from `sdk/rust/`:

```sh
cargo fmt --all -- --check
cargo clippy --workspace --all-targets --locked -- -D warnings
cargo test --locked
cargo tree --locked --workspace -e features
```

See [docs/rust.md](../../docs/rust.md) for usage examples and pilot comparison findings.
