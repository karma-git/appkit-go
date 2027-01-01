# AppKit-10 — Telegram clients share the product account and progress

**Status** Accepted on 2027-01-01

## Context

A Greek Drill learner can start in a private chat, answer in a Mini App and resume on a laptop or phone. Storing results by chat or implementing lesson rules per channel splits that history. Other products may need only notifications or an entire workflow in chat.

## Decision

Long-term choice C lets each product use a companion bot, a standalone chat client or both. Sending messages, receiving updates and verifying Mini App sign-in are independent, explicit capabilities. All clients invoke the same product use cases.

Stage A starts with a companion. The bot launches the lesson, answers quick commands, reports progress and sends reminders with consent. The shared web UI runs the lesson. Mini App, browser and mobile submissions use one protected HTTP API. The bot reads the resulting history through the same product logic. See [AppKit-08](https://github.com/karma-git/appkit-go/blob/165fe4ebb6959d6b6bb9ab45a85e0b2fbe96d942/docs/adr/08-frontend.md) for the frontend boundary.

Each client authenticates independently. AppKit verifies Telegram evidence. The product maps verified identities to a product account, stores progress under that account and owns sessions, authorization, links and notification preferences. Chat IDs address messages. Devices never share session tokens.

Linking to an existing account requires an authenticated user, proof of control of the new identity and an explicit choice. Never merge by username, email, display name, chat ID or a supplied account ID. An unknown binding grants no existing progress. Conflicts preserve both accounts. Use explicit synthetic bindings for the pilot. Design production linking, unlinking, recovery and migration separately following [NIST account linking guidance](https://pages.nist.gov/800-63-4/sp800-63c.html#account-linking).

## Alternatives

Companion-only excludes chat workflows. Chat-only ties ordinary clients to Telegram. Using Telegram as the account key simplifies a demo but makes ordinary authentication depend on Telegram.

## Consequences

Independent capabilities require combination tests. Product-owned identity requires explicit mapping and cross-channel isolation tests. Start with one long poller per bot for local simplicity and handle redelivery. Multiple receivers warrant reconsidering HTTPS webhooks and shared replay protection. Revisit conversation state and full chat workflows when needed. Real rollout requires separate approval and real-client evidence.

## Verification

Submit once through a Mini App session. Read the result through fresh browser and mobile sessions and the bot. Exercise duplicate delivery, conflicting links, isolated resets and denied reminders.

## Implementation

See [issue #6](https://github.com/karma-git/appkit-go/issues/6) and [Telegram adapter operations](../telegram.md).
