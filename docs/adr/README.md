# Architecture decision records

These decisions explain how AppKit separates the application lifecycle from optional dependencies. See [package maturity](../maturity.md) for the checks that exercise each decision.

1. [AppKit-01 — Independent SDK](01-sdk.md)
2. [AppKit-02 — One module and version](02-module.md)
3. [AppKit-03 — Critical by default](03-lifecycle.md)
4. [AppKit-04 — Hybrid OpenTelemetry ownership](04-telemetry.md)
5. [AppKit-05 — Explicit transport exposure](05-routing.md)
6. [AppKit-06 — Native Kafka and narrow publishing](06-messaging.md)
7. [AppKit-07 — Package-level stability](07-maturity.md)
8. [AppKit-08 — Expo starter (issue #4)](https://github.com/karma-git/appkit-go/issues/4)
9. [AppKit-09 — Repository layout and managed upgrades](09-monorepo.md)
