#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/.." && pwd)
export GOWORK=off
sdk=github.com/karma-git/appkit-go
version=v0.1.0

# A caller can retain both binaries in a new directory for the cluster smoke test.
if [[ $# == 1 ]]; then
  output=$1
  mkdir "$output"
else
  output=$(mktemp -d)
  trap 'rm -rf -- "$output"' EXIT
fi

for profile in checkout released; do
  mkdir "$output/$profile"
  cp "$root/tests/charts/testdata/appkit/main.go" "$output/$profile/"
  (
    cd "$output/$profile"
    go mod init example.org/smoke
    go mod edit -require="$sdk@$version"
    if [[ $profile == checkout ]]; then
      go mod edit -replace="$sdk=$root"
    fi
    go mod tidy
    go list -m "$sdk"
    if [[ $profile == released ]]; then
      test "$(go list -m "$sdk")" = "$sdk $version"
    fi
    CGO_ENABLED=0 go build -buildvcs=false -trimpath -o smoke .
  )
done
