# AppKit-06 — Native Kafka and narrow publishing

**Status** Accepted

## Context

The relay only needs confirmation that a single message reached its destination. Kafka consumers also need explicit partition and offset handling.

## Decision

Use franz-go for Kafka. Let Outbox depend on a minimal `messaging.Publisher` contract that carries cancellation, identity, topic, key, headers, payload and publication outcome.

## Alternatives

Using broker-specific types would tie the relay to one transport. A universal Consumer would obscure partition and acknowledgement semantics.

## Consequences

The Kafka adapter owns retries, dead-letter publication, trace propagation and offset commits. Applications can supply a different publisher to Outbox.

## Verification

Compile the relay with a fake publisher and no Kafka imports in its production code. Verify wire compatibility, replay and partition safety on the native adapter.

## Implementation

See [Kafka delivery and Outbox recovery](../delivery.md).
