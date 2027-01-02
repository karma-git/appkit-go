#!/usr/bin/env bash
# Run from the repository root with Go, Task, pre-commit, Git and Rust (including Clippy and rustfmt).
set -euo pipefail
tmp=$(mktemp -d)
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE
trap 'rm -rf "$tmp"' EXIT
go build -o "$tmp/appkit" ./cmd/appkit
cd "$tmp"
export PATH="$tmp:$PATH" GOWORK=off GOPROXY=off CARGO_NET_OFFLINE=true
for profile in go-service rust-desktop; do
  appkit new "$profile" --profile "$profile"
  (
    cd "$profile"
    latest=v2
    if [[ $profile == rust-desktop ]]; then
      latest=v3
      task lint
      task test
      task build
      export CARGO_TARGET_DIR="$tmp/clean"
    fi
    git init -q
    task lint
    task test
    task build
    if [[ $profile == rust-desktop ]]; then
      git check-ignore -q "target/debug/${profile}-cli"
      cargo tree --locked --offline --no-default-features -e features --prefix none > ../tree
      grep -F "${profile}-core v" ../tree
      if grep -E '(tokio|sqlite|iced|gpui|wgpu|winit)' ../tree; then exit 1; fi
      test "$(env -i "$CARGO_TARGET_DIR/debug/${profile}-cli")" = "${profile}-cli: ready"
      cargo run --locked --offline --no-default-features | grep -F "${profile}-cli: ready"
      echo '// Local core note' >> "crates/${profile}-core/src/lib.rs"
      cp "crates/${profile}-core/src/lib.rs" ../original.rs
      cp Cargo.toml ../original-cargo.toml
      cp Cargo.lock ../original-cargo.lock
      cp .pre-commit-config.yaml ../original-pre-commit.yaml
    else
      git check-ignore -q "$profile"
    fi
    printf '\n  custom:\n    cmds: ["echo local"]\n' >> Taskfile.yml
    cp Taskfile.yml ../original.yml
    appkit adopt checks --profile "$profile"
    appkit upgrade plan --patch > ../review.patch
    git apply --check ../review.patch
    token=$(appkit upgrade plan | awk '/appkit upgrade apply/ {print $NF}')
    appkit upgrade apply "$token"
    git apply --reverse --check ../review.patch
    sh .appkit-check
    appkit upgrade plan --patch > ../repeat.patch
    test ! -s ../repeat.patch
    cmp Taskfile.yml ../original.yml
    if [[ $profile == rust-desktop ]]; then
      cmp "crates/${profile}-core/src/lib.rs" ../original.rs
      cmp Cargo.toml ../original-cargo.toml
      cmp Cargo.lock ../original-cargo.lock
      cmp .pre-commit-config.yaml ../original-pre-commit.yaml
    fi
    git apply --reverse ../review.patch
    appkit doctor | grep -F "v1 -> $latest"
    appkit upgrade apply "$token"
    sh .appkit-check
    confirm=$(appkit doctor | awk '/appkit confirm checks/ {print $NF}')
    appkit confirm checks "$confirm"
    appkit doctor | grep -Fq 'Current, verification recorded'
    appkit upgrade plan --patch > ../repeat.patch
    test ! -s ../repeat.patch
    echo '# local edit' >> .appkit-check
    if appkit upgrade plan > ../conflict 2>&1; then
      echo "expected local edit refusal" >&2
      exit 1
    fi
    grep -F 'doctor --diff' ../conflict
    if grep -Fq 'local edit' ../conflict; then exit 1; fi
    if appkit doctor --diff > ../local.diff 2>/dev/null; then exit 1; fi
    grep -F '+# local edit' ../local.diff
  )
done
for slug in auxiliary console com0 com10 lpt0 lpt10; do
  appkit new "$slug" --profile go-service
  (cd "$slug" && git init -q && go build ./...)
done

# A separate GUI member can build. Linking its transitive dependency into
# the selected CLI must fail even though all sources are valid Rust.
appkit new sample --profile rust-desktop
cd sample
sed -i '/^members =/i default-members = ["crates/sample-cli", "crates/sample-core"]' Cargo.toml
sed -i '/^members =/a\  "crates/gui", "crates/widget",' Cargo.toml
for crate in gui widget; do
  mkdir -p "crates/$crate/src"
  touch "crates/$crate/src/lib.rs"
  printf '[package]\nname = "%s"\nversion = "0.1.0"\nedition = "2024"\n' "$crate" > "crates/$crate/Cargo.toml"
done
sed -i 's/"widget"/"iced_widget"/' crates/widget/Cargo.toml
printf '\n[dependencies]\niced_widget = { path = "../widget" }\n' >> crates/gui/Cargo.toml
cargo generate-lockfile --offline
cargo build --locked -p gui
task build
printf 'gui = { path = "../gui" }\n' >> crates/sample-cli/Cargo.toml
if task build > ../stale 2>&1; then exit 1; fi
grep -F -- '--locked' ../stale
cargo generate-lockfile --offline
if task build > ../leak 2>&1; then exit 1; fi
grep -F 'unexpected GUI dependency in headless build: iced_widget' ../leak
APPKIT_HEADLESS_PACKAGE=sample-core task build

# A tree command that exits successfully without packages is also a failure.
printf '#!/bin/sh\nexit 0\n' > "$tmp/cargo"
chmod +x "$tmp/cargo"
if sh hack/check-rust.sh build > ../empty 2>&1; then exit 1; fi
grep -F 'empty or unrecognized Cargo dependency tree' ../empty
