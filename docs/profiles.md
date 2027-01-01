# Profile CLI pilot

See [AppKit-09 — Repository layout and managed upgrades](adr/09-monorepo.md) for the pilot decision.

Build from the checkout with `go build -o /tmp/appkit ./cmd/appkit` and put the
binary on PATH. Use a clean parent directory and a lowercase slug. Each
destination must be new. Go services reject reserved module elements
`aux`, `con`, `prn`, `nul`, `com1` through `com9` and `lpt1` through `lpt9`
before creating a directory. A failed copy removes its new directory.

```sh
appkit new api --profile go-service
appkit new notes --profile rust-desktop
cd notes
task lint
task test
task build
cargo run --offline
```

Generated ignore rules cover the project-named Go binary and Rust target directory.
Go serves GET /health on loopback port 8080 with `go run .`. Rust renders
a screen title in a headless shell. Add a GUI separately. Neither starter
requires a service, SDK, chart or Node. Task is optional, see Taskfile.yml
for direct commands. Run `bash cmd/appkit/smoke.sh` from the checkout to
exercise both offline in temporary repositories with Git, Task and Clippy.

## Compatibility

CLI pilot 1 supports only the following checks v1 to v2 transitions. The
baseline remains fixed on both sides. These versions describe test coverage,
not discovery of installed tools or dependencies in existing applications.

| Profile | Tooling (Task 3.54.0) | Template | SDK | Chart | Evidence |
| --- | --- | --- | --- | --- | --- |
| go-service | Go 1.26.0 | 1 | none | none | Linux amd64 |
| rust-desktop | Rust and Cargo 1.97.0 | 1 | none | none | Linux amd64 headless |
| expo | unverified | external | none | none | experimental copy only |

Other combinations are unverified. No cross-profile tracking or historical
migration chain. A new Expo source tree has no effect on a Go plan.

## Review and rollback

From the application root, new and existing projects start unmanaged.

```sh
appkit doctor
appkit adopt checks --profile rust-desktop
git add .appkit-check
git commit -m 'chore: adopt AppKit checks v1'
appkit upgrade plan
appkit upgrade plan --patch > ../checks.patch
git apply --check ../checks.patch
# Run the exact appkit upgrade apply TOKEN printed by plan.
appkit doctor
sh .appkit-check
```

Only adopt the standalone checks rule if the commands suit the project.
Its entire .appkit-check script is reserved. The CLI never edits Taskfile.yml,
screens, package manifests or other fields. Adoption creates v1 (tests).
The plan adds lint before tests. Apply validates a digest of both script
versions and checks the source again before atomic replacement. Use a trusted,
quiescent local checkout with regular files, hard-link and rename support.
Keep the managed script and template files free of hard-linked aliases.
Unix builds reject multiple links. Other platforms require manual verification
because replacement would leave aliases pointing to stale content.
Do not run concurrent writers. A conflict or unsupported version exits 1.
Review local edits manually and move custom checks elsewhere before retrying.

After passing checks, wire the script into your shared tasks manually and
run the exact `appkit confirm checks TOKEN` from doctor to record verification.
This is a user attestation. Until then doctor reports pending even when the
patch is empty. Inspection runs no project commands. A future PR job can
capture the same stdout with `upgrade plan --patch` and check exit status.
Before confirmation, reverse with `git apply -R ../checks.patch`. After
confirmation revert the dedicated upgrade commit and any task wiring in Git.
Save unrelated edits first.

## Standalone Expo handoff

Run `appkit new mobile --profile expo` in a directory containing
`templates/expo/`. Supply a reviewed, self-contained npm project including
package.json, package-lock.json and public app sources and assets. No parent
workspace references, demo, private assets, credentials, links or substitutions.
The [copy filter](../cmd/appkit/internal/pilot/create.go) permits reviewed root
files, docs/README.md and flat app/*.tsx screens with simple names such as
`reset-password.tsx`. Ambiguous TSX names such as `service_account.tsx`,
`credential-help.tsx` and `service-account-settings.tsx` fail with the path
and leave no new destination. Rename the screen and update its imports first. Public root metadata includes NOTICE, .gitignore and
.nvmrc. Hidden local state, credentials, service accounts, dependencies, caches,
demo, private directories, native exports and shots are excluded. Symlinks in
traversed paths and unknown non-excluded paths fail creation. Review new
layouts before extending the list. The CLI neither resolves imports nor detects
secrets embedded in public files. Only use a reviewed, self-contained tree.

`go test ./cmd/appkit/... -run TestExpo` uses synthetic inputs. With the
merged [starter](../templates/expo/docs/README.md) commit
`2635d7c99b72d20101323f8d6ec54f49d6f2eb07` available locally, run
`bash cmd/appkit/expo-smoke.sh`. This optional check uses a temporary Git
archive. All 17 files, including progress.mjs, copied byte-for-byte. The
script also compares used trees with synthetic credentials, native output,
screenshots and an imported reset-password route separately and together.

For launch checks, generate mobile from a clean archive and move it outside
the checkout before running any npm commands.
Review scripts before adoption. For separate runtime verification use Node
24.18.0, npm 11.16.0 and local Chrome in the generated project.

```sh
npm ci
npm run typecheck
npm run lint
npm run web
npm test
npm start
```

Browser tests read `dist`. Both Expo checks versions run `npm run web` before
`npm test` and stop on export failure. Copy verification does not establish
installation, browser, launch, native device or Telegram coverage.
