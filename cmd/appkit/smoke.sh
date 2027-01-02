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
    git init -q
    task lint
    task test
    task build
    if [[ $profile == rust-desktop ]]; then
      git check-ignore -q "target/debug/${profile}-cli"
      cargo run --locked --offline | grep -Fq "${profile}-cli: ready"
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
    test -z "$(appkit upgrade plan --patch)"
    cmp Taskfile.yml ../original.yml
    if [[ $profile == rust-desktop ]]; then
      cmp "crates/${profile}-core/src/lib.rs" ../original.rs
      cmp Cargo.toml ../original-cargo.toml
      cmp Cargo.lock ../original-cargo.lock
      cmp .pre-commit-config.yaml ../original-pre-commit.yaml
    fi
    git apply --reverse ../review.patch
    appkit doctor | grep -Fq 'v1 -> v2'
    appkit upgrade apply "$token"
    confirm=$(appkit doctor | awk '/appkit confirm checks/ {print $NF}')
    appkit confirm checks "$confirm"
    appkit doctor | grep -Fq 'Current, verification recorded'
    echo '# local edit' >> .appkit-check
    if appkit upgrade plan >/dev/null 2>&1; then
      echo "expected local edit refusal" >&2
      exit 1
    fi
  )
done
for slug in auxiliary console com0 com10 lpt0 lpt10; do
  appkit new "$slug" --profile go-service
  (cd "$slug" && git init -q && go build ./...)
done
