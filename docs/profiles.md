# Profile CLI pilot

See [AppKit-09 — Repository layout and managed upgrades](adr/09-monorepo.md) for the pilot decision.

Build from the checkout with `go build -o /tmp/appkit ./cmd/appkit` and put the
binary on PATH. Use a clean parent directory and a lowercase slug. Each
destination must be new. A failed copy removes its new directory.

```sh
appkit new api --profile go-service
appkit new notes --profile rust-desktop
cd notes
task lint
task test
task build
cargo run --offline
```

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
| expo | unverified | external | none | none | experimental copy fixture only |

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
The copy filter accepts common source, config, image and font formats (see
[publicFile](../cmd/appkit/internal/pilot/create.go)), excludes local env files,
dependencies, VCS state, caches and builds, and rejects links in copied trees.
It cannot detect secrets embedded in public files. Review input before use.

`go test ./cmd/appkit/... -run TestExpoFixture` checks only a synthetic tree.
For independent integration, stage the real starter read-only under a temporary
parent, generate mobile, move it outside the checkout, then run `npm ci`,
`npm run lint`, `npm test` and the starter's documented export and launch
checks. Verify paths resolve without the parent and review npm scripts before
adopting checks. This integration is pending.
