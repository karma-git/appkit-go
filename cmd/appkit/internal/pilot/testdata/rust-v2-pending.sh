# AppKit rust-desktop checks v2
set -eu
# Manual verification pending
cargo clippy --offline --all-targets -- -D warnings
cargo test --offline
