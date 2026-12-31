# AppKit-01 — Independent SDK

**Status** Accepted

## Context

Some services need a lifecycle runner. Others already have one and need only a database client, listener or message publisher.

## Decision

Expose constructors for standalone use. Let applications opt into the AppKit runner and register only the components they need.

## Alternatives

Creating adapters automatically at startup would require every application to accept the same dependencies and initialization order.

## Consequences

The application owns the lifetime of standalone adapters. For registered components the runner handles startup, readiness and reverse-order shutdown.

## Verification

Build a consumer outside the module and exercise a listener without the runner.

## Implementation

See the [standalone HTTP example](../../hack/testdata/httpserver/main.go) and [orders service](../orders.md).
