# Telegram (experimental)

[AppKit-10](adr/10-telegram.md) describes the account boundary. Import
`github.com/karma-git/appkit-go/appkit/telegram` only in products that need it.
Core imports start no Telegram work and need no credentials.

We evaluated [go-telegram/bot](https://github.com/go-telegram/bot), a maintained client with broad method coverage, dispatch and polling. Its built-in dispatch lifecycle adds little for two methods where we need explicit control over acknowledgement after handler success. Use a small standard-library HTTPS client here. We own response limits, error mapping and compatibility tests. Reconsider the library for richer workflows.

## Independent use

Load credentials server-side with `c, err := telegram.Load(config.NewLoader())`.
Check the error before use. Supply TELEGRAM_BOT_TOKEN_FILE or TELEGRAM_BOT_TOKEN through the existing secret loader. Never put either in frontend variables.

- Sender only — after product authorization and a consent check for reminders, call
  `err := c.Sender().Send(ctx, telegram.Message{ChatID: destination, Text: reminder})`.
  Use a trusted HTTPS LessonURL only for private Mini App launch buttons.
- Verifier only — call `id, err := c.Verify(raw)` with the original signed
  [initData](https://core.telegram.org/bots/webapps#validating-data-received-via-the-mini-app).
  Reject errors. The verifier checks the HMAC, positive user ID and server time window (past five minutes, no future dates). Synchronize clocks. Never trust initDataUnsafe.
  Atomically consume id.ReplayKey once through expiry, including for unlinked users. Resolve id.UserID within the product and bot namespace and issue a fresh account-scoped session only for a known binding. The fixture returns 403 for an unknown binding and 401 for a repeated launch. Require shared durable state across restarts and replicas. Verification alone does not consume evidence.
- Receiver only — register `app.Register(c.Poller().Receiver(handle))` for managed shutdown or run `c.Poller().Run(ctx, handle)` directly. The handler takes context.Context and telegram.Update and returns error. Route and authorize in the product. Cancel the context and join Run on shutdown. Handlers must observe cancellation. Constructors start no listeners or goroutines.

Do not log credentials, request URLs (the token is in the path), payloads, updates, identities, sessions or chat text. Disable body and URL capture in instrumentation. Adapter errors discard remote descriptions and transport details. The managed receiver reports a generic failure to App.Run. Use errors.Is and errors.As to inspect the cause without logging it. Direct Poller.Run callers receive the original handler error. Text and JSON slog handlers redact Telegram values passed directly. Extracted fields and raw JSON remain sensitive.

## Delivery

Run one active [getUpdates](https://core.telegram.org/bots/api#getupdates) loop per bot across the deployment. The guard covers one Poller instance only. Requests select messages, wait up to 25 seconds and fetch up to 20 updates. Each call has a 35-second deadline and 2 MiB response cap. Oversized responses stop polling and need operator attention.

Ordered updates run serially. Success advances the in-memory offset past the ID and skips duplicates. Telegram confirms earlier updates when it receives the next higher offset. A handler failure stops polling before the failed update can be confirmed. An empty successful response clears the outgoing offset while local duplicate suppression continues. Both expire 24 hours after the poll that fetched the last newly handled update began, including time spent handling or backing off. This follows the [retention limit](https://core.telegram.org/bots/api#getting-updates) and allows a lower [update ID after a quiet week](https://core.telegram.org/bots/api#update). Duplicate deliveries do not extend the window. Restart begins at offset zero, so unconfirmed work may repeat. Persist processed bot/update IDs atomically with effects and use an outbox for notifications. Never rely on exactly-once delivery.

Polling retries transport failures (including interrupted body reads), timeouts and 5xx up to three times with 1/2/4 second waits. Cancellation, malformed success responses and oversized bodies stop polling. Valid 429 retry_after raises the wait floor. Invalid or excessive delays stop the loop. Sending makes one attempt. On a telegram.RateLimit wait at least RetryAfter before reconsidering consent and retrying. Ambiguous failures may already have delivered a message.

Never alter a live webhook. Future HTTPS webhook mode must exclude polling, verify the Telegram secret-token header before dispatch, bound body size, concurrency and deadlines, and share durable deduplication across receivers.

## Offline contract evidence

Run from the module root.

```sh
go test -race -count=1 -v ./appkit/telegram
bash hack/check-minimal-consumer.sh
task lint
task test
task build
```

[TestGreekDrill](../appkit/telegram/telegram_test.go) uses an in-process fake Bot API and HTTP recorders. Compare its requests and response assertions with the pinned [PR #8 OpenAPI](https://github.com/karma-git/appkit-go/blob/165fe4ebb6959d6b6bb9ab45a85e0b2fbe96d942/examples/greek-drill/openapi.json) and [transport handoff](https://github.com/karma-git/appkit-go/blob/165fe4ebb6959d6b6bb9ab45a85e0b2fbe96d942/docs/frontend.md#fixture-contract-for-other-transports). No checkout or network is needed for the scenario.

Use the same generated client and point its API base at a product backend replacing the Expo fixture. Keep POST /api/session and Bearer-protected GET, POST and DELETE /api/answers. Exchange signed raw Telegram data server-side. Replace browser and mobile shortcuts with real independent authentication. Derive the account solely from the session. Grade steps in order using the shared lesson rules. Retry an identical attempt, step and choice safely. After an uncertain write or 409 reread progress before continuing. Reset only the current account and increment its attempt.

The [Go fixture](../appkit/telegram/pilot_test.go) exists only in tests. Synthetic user 42 shares progress with browser and mobile, 43 is isolated and others are unlinked. It rejects extra write fields and caps JSON bodies at 16,000 bytes. A mutex serializes exchanges and writes. Sessions never expire during the test. Restart loses bindings, history, consent, sessions and replay records. No distributed guarantees, live Telegram, frontend execution or device evidence are implied.
