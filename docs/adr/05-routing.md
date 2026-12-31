# AppKit-05 — Explicit transport exposure

**Status** Accepted

## Context

A root ingress matches arbitrary paths. Public REST access must not expose direct RPC or administrative handlers.

## Decision

Support standalone HTTP without Protobuf. Use Protobuf contracts and Vanguard for REST transcoding. Classify REST per method as public or internal. Separate public, internal and admin ports, routers and access policies. Route public ingress only to explicitly public REST and HTTP handlers. All direct RPC stays internal even for public REST methods.

## Alternatives

One shared router with path filtering risks accidental exposure. Service-wide visibility cannot represent mixed methods.

## Consequences

Keep probes, metrics, OpenAPI, Swagger and diagnostics on admin. Never fall through to another router. Validate route classifications before opening sockets.

## Verification

Exercise every allow and deny cell of the [matrix](../architecture.md) including Connect, gRPC and gRPC-Web. Assert denied calls never invoke a handler.

## Implementation

See [listener setup](../architecture.md#rpc-listeners), the [exposure matrix](../architecture.md#exposure-matrix) and the [listener checklist](../architecture.md#listener-checklist).
