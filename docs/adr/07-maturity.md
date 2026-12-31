# AppKit-07 — Package-level stability

**Status** Accepted

## Context

A common version does not imply uniform operational evidence.

## Decision

Target Stable for core, config, obs, httpserver, rpc, postgres, messaging, kafka, outbox, s3, mcp and Redis in v0.1.0 after applicable fixes and checks. Keep Cassandra and Realtime Experimental.

## Alternatives

Blanket stability hides gaps. A single experimental dependency should not prevent consumers from evaluating the other packages.

## Consequences

Track evidence per package. A missing target blocks the planned scope until resolved or explicitly reconsidered.

## Verification

Review every row of the [maturity checklist](../maturity.md) against release evidence. Label experimental packages clearly.

## Implementation

See [release checks](../maturity.md#release-checks).
