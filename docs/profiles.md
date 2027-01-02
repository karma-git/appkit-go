# Profile CLI pilot

See [AppKit-09 — Repository layout and managed upgrades](adr/09-monorepo.md) for the pilot decision.

Build from the checkout with `go build -o /tmp/appkit ./cmd/appkit` and put the
binary on PATH. Use a clean parent directory and a lowercase slug. Each
destination must be new. Go services reject reserved module elements
`aux`, `con`, `prn`, `nul`, `com1` through `com9` and `lpt1` through `lpt9`
before creating a directory. Rust projects reject the same reserved names,
trailing dashes and repeated dashes. A failed copy removes its new directory.

```sh
appkit new api --profile go-service
appkit new notes --profile rust-desktop
cd notes
git init
task lint
task test
task build
cargo run --locked --offline
```

Generated ignore rules cover the project-named Go binary and Rust target directory.
Go serves GET /health on loopback port 8080 with `go run .`. Rust scaffolds a
minimal headless Cargo workspace (`<name>-core` + `<name>-cli`) with `Cargo.lock`,
`rust-toolchain.toml`, `.pre-commit-config.yaml` and `Taskfile.yml` without
forcing `iced`, GPUI, Tokio or SQLite. Add a GUI separately. Neither starter
requires a service, SDK, chart or Node. Task is optional, see Taskfile.yml and
`.pre-commit-config.yaml` for direct commands. Run `bash cmd/appkit/smoke.sh`
from the checkout to exercise both offline in temporary repositories with Git,
Task, pre-commit, Python 3, Clippy and rustfmt. See [AppKit Rust pilot guide](rust.md)
for the shared `sdk/rust/` conformance workspace and crate comparison.

## Compatibility

CLI pilot 1 upgrades Go and Expo checks from v1 to v2. Rust checks upgrade
from v1 and both pending and confirmed v2 and v3 scripts to v4. Each
upgrade requires fresh confirmation. These versions describe the tested
baseline. The CLI does not inspect installed tools or upgrade templates
in existing applications.

| Profile | Tooling (Task 3.54.0) | Template | SDK | Chart | Evidence |
| --- | --- | --- | --- | --- | --- |
| go-service | Go 1.26.0 | 1 | none | none | Linux amd64 |
| rust-desktop | Rust and Cargo 1.97.0, Python 3 | 2 | none | none | Linux amd64 headless |
| expo | unverified | external | none | none | experimental copy only |

Other combinations are unverified. No cross-profile tracking or historical
migration chain. A new Expo source tree has no effect on a Go plan.

## Review and rollback

New and existing projects start unmanaged. Run from the application root
or, for a nested Rust workspace, the directory containing its Cargo.lock.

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
The plan adds lint before tests. Rust v4 checks the selected headless dependency
tree and requires a locked build with a binary or library per selected
package. See the [Rust guide](rust.md) for package selection and offline
prerequisites. Apply validates a digest of both script versions and checks
the source again before atomic replacement. Use a trusted,
quiescent local checkout with regular files, hard-link and rename support.
Keep the managed script and template files free of hard-linked aliases.
Unix builds reject multiple links. Other platforms require manual verification
because replacement would leave aliases pointing to stale content.
Do not run concurrent writers. A conflict or unsupported version exits 1.
Routine errors omit local script contents. For a recognized header, run
`appkit doctor --diff` privately to print the local changes to stdout.
It still exits 1 on conflict. Keep this output out of shared logs and
move custom checks elsewhere before retrying.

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
The [copy filter](../cmd/appkit/internal/pilot/create.go) copies these paths
verbatim and rejects unsupported paths with cleanup.

- Root files are `.gitignore`, `.nvmrc`, `NOTICE`, `app.json`, `browser.test.mjs`,
  `eslint.config.js`, `global.css`, `metro.config.js`, `package.json`,
  `package-lock.json`, `progress.mjs`, `tsconfig.json`, `ui.tsx` and
  `uniwind-types.d.ts`. Only `docs/README.md` is supported under docs.
- Routes are `app/name.tsx` or `app/name/index.tsx`. Names use ASCII letters,
  digits, underscores, plus signs and hyphens. Credential and service account
  prefixes are reserved. Route directories also exclude private and the
  reserved root names below, ignoring case. `app/cache-settings/index.tsx`
  is supported. A root `cache-panel/index.tsx` or `credential-help.tsx` fails.

Only these exact root directories are skipped wholesale. Keep imported
sources outside them, including when a build happens to contain JavaScript.

- `.git`, `.expo`, `.cache`, `cache`, `node_modules`, `dist`, `target`, `build`,
  `coverage`, `demo`, `examples`, `android`, `ios`, `web-build`, `out`, `vendor`,
  `__pycache__`, `native` and `shots`.

Ignored root files are `.git`, `.npmrc`, `.private.json`, `.env`, `.env.local`,
`.env.development`, `.env.production` and `.env.test`. PEM files are excluded.
At the root or directly under app, JSON credential files and JSON inside
private or credential directories are excluded. Credential names begin with
credential, credentials, serviceaccount, service-account or service_account,
case-insensitively, followed by a dot, underscore, hyphen or the end of the
name. The CLI inspects these directories and rejects unexpected code there.
Other hidden names, unsupported layouts and links in traversed paths fail.
The CLI neither resolves imports nor detects secrets embedded in public files.
Only use a reviewed, self-contained tree.

`go test ./cmd/appkit/... -run TestExpo` uses synthetic inputs. With the
merged [starter](../templates/expo/docs/README.md) commit
`2635d7c99b72d20101323f8d6ec54f49d6f2eb07` available locally, run
`bash cmd/appkit/expo-smoke.sh`. This optional check uses a temporary Git
archive. All 17 files, including progress.mjs, copied byte-for-byte. The
script also compares used trees with synthetic credentials, native output,
screenshots and an imported reset-password route separately and together.

Run `bash cmd/appkit/expo-import.sh` to compare an 18-file fixture whose
entry imports a route that imports the shared UI. Add `--web` to install
locked dependencies, typecheck, export and run Chrome against both the
control and generated copies. The browser waits for “Cache settings ready”.
This optional test runs only the pinned fixture outside the checkout.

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
`npm test` and stop on export failure. The imported feature passed
the separate web check. Interactive launch, native devices and Telegram
remain outside that evidence.


## Deferred Go build advisory

For version-like slugs such as `v2` and `v12`, Go can emit `example.com`
instead of the slug. The generated ignore rules do not cover that executable.
A deterministic build destination is deferred.
