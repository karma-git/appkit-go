# AppKit-08 — Pilot profiles alongside the Go SDK

Accepted for the pilot. Keep the Go SDK in this repository at the root of
`github.com/karma-git/appkit-go`. Keep applications in their own repositories.
The [CLI](../profiles.md) compiles with Go alone. Its internal templates are
strings or external input, so consumers never compile another toolchain.
The cost is a shared checkout and larger module archive. Check the existing
external consumers and dependency boundary on each change.

Moving directly to `sdk/go` would isolate releases but change the import path,
require consumer source and go.mod edits and use nested module tags such as
`sdk/go/v0.2.0`. Publishing a separate compatibility module at the old path
could preserve consumer builds but would require synchronized releases,
type identity checks and a maintained forwarding or mirror policy. Neither
migration is approved. A future transition needs a tested overlap period,
documented deprecations, consumer builds against both versions and a separate
decision before removal in a new major.

Keep root v tags including v0.1.0 immutable. Preserve stable APIs, configuration,
environment variables, flags, exit codes and Helm values within a major.
Charts use their own chart versions, templates and rules advance separately.
A profile upgrade never selects a new SDK or chart. Roll back by pinning the
previous module and chart independently and reverting reviewed rule changes.
No publication or workflow changes are part of this decision.
