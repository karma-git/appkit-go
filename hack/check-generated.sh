#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/.."
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

# Regenerate in an empty tree so missing, extra and changed files all fail.
buf lint
buf generate --output "$tmp"
diff -ru gen "$tmp/gen"
