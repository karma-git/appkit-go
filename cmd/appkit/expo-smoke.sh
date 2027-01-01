#!/usr/bin/env bash
# Run from the repository root with the independent starter commit available.
set -euo pipefail
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
go build -o "$tmp/appkit" ./cmd/appkit
git archive acbe6dd183b62a8345c6d2a228f2a689a999cb33 templates/expo | tar -xf - -C "$tmp"
cd "$tmp"
test "$(find templates/expo -type f | wc -l)" -eq 17
for scenario in clean credentials account native shots route combined; do
  mkdir -p "$scenario/templates"
  cp -R templates/expo "$scenario/templates/"
  cp -R templates/expo "$scenario/expected"
  (
    cd "$scenario"
    root=templates/expo
    if [[ $scenario == route || $scenario == combined ]]; then
      for tree in "$root" expected; do
        printf '\nimport "./reset-password";\n' >> "$tree/app/index.tsx"
        echo 'export default function Reset() { return null }' > "$tree/app/reset-password.tsx"
      done
    fi
    if [[ $scenario == credentials || $scenario == combined ]]; then
      mkdir "$root/credentials"
      echo '{}' > "$root/credentials/production.json"
      chmod 0600 "$root/credentials/production.json"
    fi
    if [[ $scenario == account || $scenario == combined ]]; then
      echo '{}' > "$root/service_account.json"
    fi
    if [[ $scenario == native || $scenario == combined ]]; then
      mkdir "$root/native"
      echo '{}' > "$root/native/metadata.json"
    fi
    if [[ $scenario == shots || $scenario == combined ]]; then
      mkdir "$root/shots"
      echo synthetic > "$root/shots/home.png"
    fi
    ../appkit new generated --profile expo
    diff -r expected generated
    echo "$scenario passed"
  )
done
