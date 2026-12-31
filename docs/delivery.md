# Delivery and recovery

## Publishing and subscribing

The [publisher contract](../appkit/messaging/publisher.go) is `Publish(context.Context, messaging.Message) error`. Each call sends one event. Pass the original context and keep `MessageID` stable across attempts. A nil error confirms publication. Return an error for any failed or uncertain write. A timeout after sending can still produce a duplicate. The caller owns the publisher and closes it after all workers and relays stop.

| Operation | API |
| --- | --- |
| Publish an event | Call `pub.Publish(ctx, msg)` with `Topic`, `MessageID`, `PartitionKey`, `Headers` and `Payload` on `messaging.Message`. |
| Register a worker | Check the error from `worker.AddConsumerHandler(name, topic, sub, handler)` before registering the worker. Use a unique handler name. The worker closes its subscribers on exit. |
| Handle a message | Use `func(context.Context, messaging.Message) error`. Return nil for success. The worker owns Ack and Nack. `kafka.ProtoHandler` adapts typed callbacks. |
| Subscribe directly | Call `deliveries, err := sub.Subscribe(ctx, topic)`. Check the error before reading `*kafka.Delivery` values from the channel. Use `d.Context()` and `d.Message`. Call `d.Ack()` or `d.Nack()` once. The first decision wins. |
| Publish from Outbox or a worker | Supply a `messaging.Publisher` such as `*kafka.FranzPublisher`. `outbox.Message` aliases `messaging.Message`. |

**Wire format.** `PartitionKey` becomes the record key. Leave it empty for an unkeyed record. The adapter reserves `kafka_partition_key` and writes the message ID to `watermill_uuid` for compatibility with Watermill records. Protobuf helpers preserve `proto_type`. Trace propagation uses the configured tracer provider and propagator, falling back to OpenTelemetry globals. Use the same propagator on both ends. An explicit no-op overrides the global setting.

**Rollout.** Retain a tested previous binary. Drain and stop the old consumers, record the group offsets and start the native worker with the same group and topics. Verify progress per partition and check DLQ writes and duplicate handling. To roll back, drain the native workers before restarting the previous binary at the committed offsets. The lease-based relay requires a separate [database migration](#outbox-rollout-and-rollback).

## Kafka delivery

**Provision topics before publishing.** By default, `kafka.NewPublisher` leaves automatic topic creation disabled. Inventory the topics used by publishers, Outbox rows and subscribers, including each dead-letter queue (DLQ) named by `PoisonQueueTopic`. Create them with the intended partition count, replication and retention settings, then verify read and write permissions. Publisher readiness checks broker connectivity only.

To opt in, set `kafka.Config.AllowAutoTopicCreation` to `true` or set `KAFKA_ALLOW_AUTO_TOPIC_CREATION=true` when using `kafka.LoadConfig`. Both default to `false`. This setting applies to publishers, including the DLQ publisher. The broker must also allow creation. If Kafka reports an unknown topic, `Publish` returns an error naming the topic and suggesting how to provision it or enable creation. A missing DLQ leaves the source delivery unresolved until parking or processing succeeds.

The publisher rejects `kgo.NoAck()` because it cannot confirm writes. `NewSubscriber` uses group consumption with manual commits.

Set both `PoisonQueueTopic` and `PoisonQueuePublisher` to enable the DLQ. A positive `MaxRetries` retries handler errors after the initial attempt. Delays start at `InitialRetryInterval` (default 200 ms), double and cap at 30 seconds. Cancellation interrupts backoff. Panics cause a Nack. Exhausted attempts can park the original event with `reason_poisoned`, `topic_poisoned`, `handler_poisoned` and `subscriber_poisoned` headers.

**Offset safety.** The subscriber delivers one record at a time per partition. A Nack retries the same record after 200 ms. Other partitions can continue. Worker retries apply to each delivery. Without a confirmed poison queue publish, an exhausted delivery remains unresolved. Use a synchronous publisher that returns an error for failed or uncertain writes. Monitor stalled partitions and commit errors. The subscriber retries failed commits before delivering the next record.

Revocation, ownership loss and cancellation abandon unfinished deliveries. Handlers should observe context cancellation and deduplicate side effects, including DLQ writes. Redelivery preserves the UUID header or uses a topic, partition and offset identity for headerless records. Scope that fallback to a single cluster and topic lifetime. The subscriber reserves franz-go's revocation and loss callbacks for assignment safety.

If a group skipped records, investigate its committed offsets before resuming consumption. Replaying a range can repeat successful side effects.

## PostgreSQL Outbox

Use [Insert](../appkit/outbox/message.go) inside the same transaction as the domain mutation. Roll back both on error. Supply a stable `MessageID` or let Insert generate a UUID. Keep reserved Kafka key and UUID headers under adapter control.

`NewRelay` takes a pool and a `messaging.Publisher`. `NewDeferredRelay` resolves the pool on Start. Polling remains active with LISTEN. Budget one extra database session per listening relay outside the pool limit. Each connection attempt uses the pool’s BeforeConnect hook to refresh IAM credentials. Disconnecting or stopping closes the session and removes its subscription.

### Claims and ordering

- A batch processes up to `OUTBOX_BATCH_SIZE` events, reserving one at a time. Each reservation increments `attempts`, sets a fresh UUID token and a 15-second lease using the PostgreSQL clock, then commits. No row lock, advisory lock or pooled connection is held across the broker call.
- `leader` serializes reservations with a transaction advisory lock and allows one active claim per table. `skip_locked` lets other relays process independent keys. Use the same mode for all relays on a table.
- Within one table the ordering key is `partition_key` across topics. Empty and legacy null keys form one group. Insert takes a transaction advisory lock per key before allocating the sequence so a concurrent writer cannot expose a higher ID first. Keep write transactions short and acquire multiple keys in a consistent order. Custom writers must serialize same-key inserts equivalently.
- Claims follow increasing persisted `id` per key. A locked, leased or delayed predecessor blocks later rows for that key. Parking sets `dead_at`, creating an observable gap and allowing successors through. After fixing the cause, `Replay` requeues one parked message by ID with attempts reset and its identity intact. A replay waits for any current owner of that key and cannot undo later deliveries. There is no global ordering guarantee.
- `OUTBOX_PUBLISH_TIMEOUT` bounds each send (default 5 seconds). Long sends renew conditionally at five-second intervals while needed. A failed renewal cancels the send. Publishers must honor context cancellation. Stop closes admission and lets the active publication and its final update drain until the shutdown deadline.
- A separate short transaction accepts success, retry or parking only for the current token and an unexpired lease. A failed send schedules exponential backoff with jitter or parks at `OUTBOX_MAX_ATTEMPTS`. A crash consumes a reservation, even before sending. Expired claims are reclaimable on polling regardless of attempt count. Only a confirmed failure or uncertain publish outcome recorded by the current owner can park an event.

**Delivery is at least once.** A crash after broker acknowledgement, an uncertain write or a delayed sender can duplicate or reorder deliveries. Fencing protects database state and cannot retract a send. Deduplicate durably by `MessageID`, for example by inserting a receipt with a unique key and applying the effect only on a new receipt in the same consumer transaction. Include a domain sequence in the event and validate it at the consumer when strict ordering matters. See the [publisher contract decision](adr/06-messaging.md).

### Outbox rollout and rollback

1. Retain the previous binary. Verify a monotonic `id` sequence (cache 1), unique `message_id`, and the existing columns shown in the [example schema](../appkit/outbox/testdata/legacy.sql). For a new installation create that table and optional notification trigger first. Match `OUTBOX_TABLE` and `WithTable` on all paths.
2. Disable legacy relay restarts, stop admission and drain every legacy relay. Confirm no publications or relay transactions remain. Legacy readers ignore claims, so never overlap relay generations.
3. Apply [001_lease_claims.sql](../appkit/outbox/migrations/001_lease_claims.sql) once per table, adapting table, constraint and index names for custom tables. Schedule a maintenance window for the table lock and index builds. The migration adds nullable columns and indexes and preserves existing events, retry state and parking. Deploy the updated writers and let old writer transactions finish before resuming relay traffic.
4. Start one new relay. Check publication progress, pending age, retries, expired leases and parked rows before scaling out. Monitor `appkit_outbox_pending_messages`, `appkit_outbox_oldest_pending_age_seconds`, `appkit_outbox_publish_errors` and `appkit_outbox_dead_messages`. Investigate gaps before replaying.

To roll back, disable new relay restarts, drain and stop every new worker and verify all senders have exited. Inspect outstanding reservations and reconcile uncertain deliveries against broker or consumer receipts by message ID. Wait for leases to expire on the database clock. Preserve attempts and allow unconfirmed events to be retried with their original identity.

```sql
SELECT message_id, attempts, lease_until FROM appkit_outbox WHERE claim_token IS NOT NULL;

UPDATE appkit_outbox SET claim_token = NULL, lease_until = NULL
WHERE lease_until <= clock_timestamp();

SELECT count(*) FROM appkit_outbox WHERE claim_token IS NOT NULL;
```

Only resume legacy readers when the count is zero. Leave the additive schema in place. The previous binary resumes its original lock and ordering behavior.
