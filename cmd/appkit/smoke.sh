#!/usr/bin/env bash
# Run from the repository root with Go, Task, Git and Rust (including Clippy).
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
      git check-ignore -q target/debug/desktop
    else
      git check-ignore -q "$profile"
    fi
    if [[ $profile == rust-desktop ]]; then
      echo '// Local screen' >> screen.rs
      cp screen.rs ../original.rs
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
      cmp screen.rs ../original.rs
    fi
    git apply --reverse ../review.patch
    appkit doctor | grep 'v1 -> v2'
  )
done
for slug in auxiliary console com0 com10 lpt0 lpt10; do
  appkit new "$slug" --profile go-service
  (cd "$slug" && git init -q && go build ./...)
done
