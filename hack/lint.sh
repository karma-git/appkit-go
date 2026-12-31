#!/usr/bin/env bash
set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$repo_root"

# 1. Verify formatting on all non-generated Go files.
unformatted="$(find appkit cmd hack -name '*.go' -print0 | xargs -0 gofmt -l)"
if [[ -n "$unformatted" ]]; then
  echo "Unformatted Go files (run gofmt -w):" >&2
  echo "$unformatted" >&2
  exit 1
fi

# 2. Static analysis across all packages.
go vet ./...

# 3. Keep the core, publication contract and standalone HTTP tree stdlib-only.
check_stdlib_tree() {
  local actual expected
  actual="$(go list -f '{{if not .Standard}}{{.ImportPath}}{{end}}' -deps "$@" | sort -u)"
  expected="$(printf '%s\n' "$@" | sed 's|^\.|github.com/karma-git/appkit-go|' | sort -u)"
  if [[ "$actual" != "$expected" ]]; then
    echo "Unexpected dependency for $*" >&2
    echo "$actual" >&2
    exit 1
  fi
}
check_stdlib_tree ./appkit
check_stdlib_tree ./appkit/config
check_stdlib_tree ./appkit/messaging
check_stdlib_tree ./appkit/httpserver ./appkit/internal/background

# 4. Lint Protobuf definitions when buf is installed.
if command -v buf >/dev/null 2>&1; then
  buf lint
fi
