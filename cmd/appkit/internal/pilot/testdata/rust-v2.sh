# AppKit rust-desktop checks v2
set -eu
cargo clippy --offline --all-targets -- -D warnings
cargo test --offline
