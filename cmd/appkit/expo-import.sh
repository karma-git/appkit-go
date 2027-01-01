#!/usr/bin/env bash
# Optional web checks execute only this pinned, disposable starter fixture.
set -euo pipefail
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
go build -o "$tmp/appkit" ./cmd/appkit
git archive 2635d7c99b72d20101323f8d6ec54f49d6f2eb07 templates/expo | tar -xf - -C "$tmp"
cd "$tmp"
root=templates/expo
mkdir "$root/app/cache-settings"
cat > "$root/app/cache-settings/index.tsx" <<'TSX'
import { Feedback } from "../../ui";
export default function CacheSettings() {
  return <Feedback message="Cache settings ready" />;
}
TSX
sed -i '1i import CacheSettings from "./cache-settings/index";
s|<Feedback message="Choose a workspace layout" />|<CacheSettings />|' "$root/app/index.tsx"
sed -i '/await page.goto/a\  await page.getByText("Cache settings ready", { exact: true }).waitFor();' "$root/browser.test.mjs"
./appkit new mobile --profile expo
echo "Copied $(find mobile -type f | wc -l) of 18 files"
if [[ ${1:-} == --web ]]; then
  cp -R "$root" control
  cp -R mobile generated
  for project in control generated; do
    (
      cd "$project"
      npm ci --no-audit --no-fund
      npm run typecheck || { npm run web; exit 1; }
      npm run web
      npm test
    )
  done
fi
diff -r "$root" mobile
test "$(find mobile -type f | wc -l)" -eq 18
