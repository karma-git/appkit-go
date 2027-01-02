# AppKit-09 — Repository layout and managed upgrades

**Status** Accepted for the pilot

## Context

A new standard can change what a starter generates and what an existing
application must do to catch up. Reviewing the rule, template, migration and
compatibility tests together lets a reviewer compare both paths at one commit.
Existing Go consumers also need reproducible builds from published tags.

## Decision

Pilot one public product in `karma-git/appkit-go`. Keep the repository name,
`github.com/karma-git/appkit-go` import path, module boundaries, consumers
and published tags intact. [AppKit-02](02-module.md) still gives the Go SDK
one root go.mod and one version. Keep root tags such as `v0.1.0` immutable.
The CLI builds from this module. Its pilot baseline, toolchain versions,
template revisions and rule versions describe compatibility independently
of SDK releases. Helm uses its own chart version and release checks.

Applications live in their own repositories. AppKit maintains starter sources.
After copying, the application owns its screens, business logic, hand-edited
components and shared configuration. Extract a shared library only after
multiple applications demonstrate the same need.

- **go-service** starts a loopback health endpoint with standard Go packages.
  Reject reserved Go module names before creating the project.
  Core and config stay standard-library only. Services opt into adapters.
- **rust-desktop** began with a headless screen test. [AppKit-11](11-rust.md)
  introduces a product core and a thin CLI. A GUI is optional.
- **[Expo](https://github.com/karma-git/appkit-go/issues/4)** supplies its own
  standalone npm source tree and lockfile at `templates/expo/`. Copy reviewed
  public sources without demo or workspace dependencies. Limit the pilot to
  reviewed root files, docs/README.md, flat TSX screens and one ordinary
  route directory level with `index.tsx`. Apply the same copy-or-refuse
  rule across the whole tree. Only [reserved root directories](../profiles.md#standalone-expo-handoff)
  are skipped wholesale. Ignore specified local metadata and credential data.
  Inspect private and credential directories for unsupported files. Refuse
  unknown sources with a path and clean up the new destination, including
  hidden modules and unsupported root imports. Node and Rust are
  unnecessary for Go builds.

### Ownership and upgrade

`appkit new` creates a fresh destination. New and existing projects start
in report-only mode. `doctor` and `upgrade plan` inspect without executing
project code. Explicitly adopting `checks` creates only `.appkit-check` at v1.
The profile selects the baseline. A Go plan ignores Expo releases.

For example, a Rust project may have changed Taskfile.yml's `tasks.test.cmds`
from `cargo test` to `cargo test --workspace`. Replacing that field could drop
workspace coverage. The pilot leaves this conflict for human review. It does
not parse or manage shared fields. Preserve that command and unrelated fields
when manually wiring the script into a separate task.

For Go and Expo, an exact v1 script gains lint before tests at v2.
Rust can upgrade exact v1, v2 and v3 rules directly to v4. Plan
prints a digest of the expected and proposed bytes. Apply recomputes it,
rechecks the source and replaces the file by rename in an idle checkout.
Unix rejects hard-linked aliases. Elsewhere verify single ownership manually.
An edited script, unsupported version, symbolic link or stale digest blocks
the write. Run the new script, verify task wiring and explicitly confirm.
An empty patch means no script upgrade remains. Doctor still reports pending
manual work until the user records confirmation.

## Alternatives

- Separate repositories isolate releases and tooling but require coordinated
  updates and cross-repository tests for every affected starter.
- A tooling repository with an independent SDK keeps templates and migrations
  together but requires testing against separately published SDK versions.
- The chosen full AppKit monorepo keeps one review and test boundary at the
  cost of a larger checkout and Go module archive. Product repositories stay
  independent.

Keeping the SDK in place avoids downstream source edits and extra publication.
Moving directly to a nested `sdk/go` module would require new imports, go.mod
updates, downstream rebuilds and tags such as `sdk/go/v0.2.0`. Separate
publication preserving old imports would require maintaining the old module
endpoint, synchronized releases and compatibility tests for type identity
and downstream builds. Neither move is approved.

## Consequences

Within a major version preserve stable public APIs, documented behavior,
configuration, environment variables, CLI flags and exit codes, and Helm
values. Internal implementations may change. Document replacements, stage
deprecations and reserve breaking removals for a new major. Publish supported
upgrade paths and required manual steps. See the [supported checks transitions](../profiles.md#compatibility). Automatic one-step migration from arbitrary historical versions is
never guaranteed, even beyond the pilot. Follow each documented transition
in order and complete its manual steps before advancing.

Revisit layout if measured checkout or release costs, dependency conflicts
in consumer builds or independent release schedules justify separation.
Require downstream build comparisons, a tag plan and a tested rollback before
moving. A future opt-in GitHub Action could use the same local
`upgrade plan --patch` output for review. No hosted job ships here.

## Verification

- Run `task lint`, `task test`, `task build` and `task consumers`. Check isolated
  downstream builds, tidy output, dependency closure and binary symbols.
- Run `bash cmd/appkit/smoke.sh` for the [tested combinations](../profiles.md#compatibility).
  Check fresh Go and Rust builds, preserved source and task bytes, identical
  patch application, empty second patch and reverse application. CLI tests
  cover drift, stale plans, confirmation and the synthetic Expo copy.
  The merged [Expo starter](../../templates/expo/docs/README.md)
  at `2635d7c` copied byte-for-byte (17 files). The optional
  [archive check](../../cmd/appkit/expo-smoke.sh) also verifies used starter
  copies and preservation of imported routes. The separate
  [import check](../../cmd/appkit/expo-import.sh) compares 18 files and
  verifies the imported UI in Chrome after typecheck and web export with
  `--web`. Interactive launch, native devices and Telegram remain unverified.
  The version-like Go slug binary ignore issue remains deferred.
- Before confirmation reverse the saved patch with `git apply -R ../checks.patch`.
  Afterwards revert the dedicated upgrade commit and manual wiring. Pin prior
  SDK and chart versions separately if those components changed.
- Follow [AppKit-07](07-maturity.md) per component. Require documented contracts,
  repeatable consumer checks, applicable integration evidence and demonstrated
  upgrade and rollback before declaring stability. Fixture coverage alone
  cannot establish real client compatibility.

## Implementation

See the [CLI guide](../profiles.md), [entry point](../../cmd/appkit/main.go),
[starter generation](../../cmd/appkit/internal/pilot/create.go),
[profiles and migration](../../cmd/appkit/internal/pilot/pilot.go),
[CLI tests](../../cmd/appkit/internal/pilot/pilot_test.go),
[smoke checks](../../cmd/appkit/smoke.sh) and
[consumer checks](../../hack/check-minimal-consumer.sh).
