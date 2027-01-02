#!/usr/bin/env bash
# Offline Cargo fixtures. Run from the repository root or via smoke.sh.
set -euo pipefail
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE APPKIT_HEADLESS_PACKAGE CARGO_TARGET_DIR
if [[ $# == 0 ]]; then
  go build -o "$tmp/appkit" ./cmd/appkit
else
  cp "$1" "$tmp/appkit"
fi
export PATH="$tmp:$PATH" CARGO_NET_OFFLINE=true

project() {
  cd "$tmp"
  appkit new "$1" --profile rust-desktop
  cd "$1"
  appkit adopt checks --profile rust-desktop
  appkit upgrade apply "$(appkit upgrade plan | awk '/appkit upgrade apply/ {print $NF}')"
}

reject() {
  local reason=$1
  shift
  if "$@" > "$tmp/output" 2>&1 || ! grep -Fq -- "$reason" "$tmp/output"; then
    echo "$* should have rejected $reason" >&2
    cat "$tmp/output" >&2
    exit 1
  fi
}

reject_all() {
  for action in lint test build; do reject "$1" task "$action"; done
  reject "$1" sh .appkit-check
}

# A separate optional GUI member builds. Neither a rename nor an
# intermediate package may hide its dependencies in a headless build.
project sample
sed -i '/^members =/i default-members = ["crates/sample-cli", "crates/sample-core"]' Cargo.toml
sed -i '/^members =/a\  "crates/gui", "crates/widget",' Cargo.toml
mkdir -p crates/{gui,widget}/src
for lib in crates/{gui,widget}/src/lib.rs; do echo 'pub fn render() {}' > "$lib"; done
printf '[package]\nname = "gui"\nversion = "0.1.0"\nedition = "2024"\n' > crates/gui/Cargo.toml
printf '\n[dependencies]\n' >> crates/gui/Cargo.toml
for package in gpui-pre gpui_platform gpui-component iced_widget wayland-client; do
  printf '[package]\nname = "%s"\nversion = "0.3.16"\nedition = "2024"\n' "$package" > crates/widget/Cargo.toml
  sed -i '/^alias =/d' crates/sample-cli/Cargo.toml
  sed -i '/^widget =/d' crates/gui/Cargo.toml
  printf 'widget = { path = "../widget", package = "%s" }\n' "$package" >> crates/gui/Cargo.toml
  cargo generate-lockfile --offline
  cargo build --locked -p gui
  task build
  sh .appkit-check
  if [[ $package == gpui-pre ]]; then
    printf 'gpui = { path = "../widget", package = "gpui-pre", default-features = false }\n' >> crates/sample-cli/Cargo.toml
    cargo generate-lockfile --offline
    CARGO_TARGET_DIR="$tmp/direct" reject_all 'unexpected GUI dependency in headless build: gpui-pre'
    test ! -d "$tmp/direct/debug"
    sed -i '/^gpui =/d' crates/sample-cli/Cargo.toml
  fi
  printf 'alias = { path = "../gui", package = "gui" }\n' >> crates/sample-cli/Cargo.toml
  reject --locked task build
  cargo generate-lockfile --offline
  export CARGO_TARGET_DIR="$tmp/rejected-$package"
  reject_all "unexpected GUI dependency in headless build: $package"
  test ! -d "$CARGO_TARGET_DIR/debug"
  unset CARGO_TARGET_DIR
  APPKIT_HEADLESS_PACKAGE=sample-core task build
done

# Matching a desktop family by prefix must not ban the product itself.
project wayland
git init -q
for pkg in wayland-cli wayland-core; do
  export APPKIT_HEADLESS_PACKAGE=$pkg
  for action in lint test build; do
    export CARGO_TARGET_DIR="$tmp/$pkg-$action"
    task "$action"
    task "$action"
  done
  export CARGO_TARGET_DIR="$tmp/$pkg-all"
  sh .appkit-check
  sh .appkit-check
done
"$tmp/wayland-cli-build/debug/wayland-cli"
unset APPKIT_HEADLESS_PACKAGE CARGO_TARGET_DIR

project empty
printf '\n[features]\ngui = []\n[[bin]]\nname="empty-cli"\npath="src/main.rs"\nrequired-features=["gui"]\n' >> crates/empty-cli/Cargo.toml
export APPKIT_HEADLESS_PACKAGE=empty-cli
reject_all 'no enabled headless target for empty-cli'
# A previous GUI build, build script, integration test and working
# default-member library must not count as this package's headless target.
sed -i '/^\[features\]/a default = ["gui"]' crates/empty-cli/Cargo.toml
mkdir -p crates/empty-cli/tests
echo 'fn main() {}' > crates/empty-cli/build.rs
printf '#[test]\nfn works() {}\n' > crates/empty-cli/tests/works.rs
cargo build --locked -p empty-cli --features gui
test -x target/debug/empty-cli
cargo test --locked --no-default-features -p empty-cli
reject_all 'no enabled headless target for empty-cli'
unset APPKIT_HEADLESS_PACKAGE
cargo build --locked --no-default-features --message-format=json > "$tmp/mixed"
grep -q '"reason":"compiler-artifact".*"name":"empty_core"' "$tmp/mixed"
reject_all 'no enabled headless target for empty-cli'

# A tree command that exits successfully without packages is also a failure.
export REAL_CARGO="$(command -v cargo)"
printf '#!/bin/sh\nexit 0\n' > "$tmp/cargo"
chmod +x "$tmp/cargo"
reject 'empty or unrecognized Cargo dependency tree' sh hack/check-rust.sh build

# A valid-looking tree or a cached artifact cannot hide a failed Cargo command.
cd "$tmp/wayland"
printf '%s\n' '#!/bin/sh' 'if [ "$1" = "$FAIL" ]; then exit 42; fi' 'exec "$REAL_CARGO" "$@"' > "$tmp/cargo"
for action in tree metadata build check fmt clippy test; do
  export FAIL=$action
  args=()
  if [[ $action == check ]]; then args=(lint); fi
  for script in hack/check-rust.sh .appkit-check; do
    status=0
    sh "$script" "${args[@]}" > "$tmp/output" 2>&1 || status=$?
    if [[ $status != 42 ]]; then
      echo "$script swallowed cargo $action status (got $status)" >&2
      exit 1
    fi
  done
done
