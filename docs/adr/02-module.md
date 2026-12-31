# AppKit-02 — One module and version

**Status** Accepted

## Context

Adapters need large SDKs while simple services only need lifecycle and configuration.

## Decision

Keep one go.mod and one version. Both appkit and appkit/config import only the standard library. Evaluate what a consumer builds and retains after tidy.

## Alternatives

Per-adapter modules isolate version selection but multiply release work. Requiring a pristine full module graph would force an unnecessary split.

## Consequences

Versions are coordinated and unrelated modules can appear in graph listings. Review actual conflicts when they arise.

## Verification

For isolated core and single-adapter modules inspect tidy output, package closure and binaries. Core permits no indirect requirements or adapter symbols. Allow the chosen adapter’s documented transitive dependencies only.

## Implementation

See [consumer dependency checks](../minimal-consumer.md).
