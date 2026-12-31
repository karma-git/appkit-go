# AppKit-04 — Hybrid OpenTelemetry ownership

**Status** Accepted

## Context

Libraries may run inside an already instrumented process or without telemetry.

## Decision

Prefer explicit dependency injection, otherwise use globals. An explicitly supplied no-op overrides globals. Own SDK telemetry as an Optional component that starts first and stops last. Keep OTel out of core.

## Alternatives

Globals alone hinder isolation. Mandatory injection burdens small programs.

## Consequences

Adapters must support provider selection. Preserve caller ownership of injected providers. Allocate a separate bounded final flush window.

## Verification

Test explicit, global and disabled paths, cancellation, exporter failure and final spans emitted by stopping components. Verify core imports.

## Implementation

See [telemetry ownership](../runtime.md#telemetry-ownership) and [provider selection](../runtime.md#provider-selection).
