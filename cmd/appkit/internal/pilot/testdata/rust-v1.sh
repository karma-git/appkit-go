# AppKit rust-desktop checks v1
set -eu
cargo test --workspace --locked
cargo build --workspace --locked
