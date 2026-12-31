# AppKit-03 — Critical by default

**Status** Accepted

## Context

A running process may lose a listener while probes continue to succeed.

## Decision

Treat components as Critical unless explicitly Optional. A fatal Critical failure removes readiness immediately, starts controlled reverse shutdown and returns the cause. Optional startup or runtime failure degrades that component alone, including its readiness contribution.

## Alternatives

Failing everything on metrics loss reduces availability. Logging every exit hides outages. Automatic restart obscures ownership.

## Consequences

Expose degradation separately. Leave restart policy to supervisors. Keep essential probes available independently of optional exporters.

## Verification

Inject startup and post-start failures under each policy. Assert readiness, stop order, cause preservation and zero restart attempts.

## Implementation

See [failure policies](../runtime.md#failure-policies).
