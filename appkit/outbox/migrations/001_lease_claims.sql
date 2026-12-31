-- Apply once to each existing Outbox table. Adjust table and index names
-- together for custom tables. Legacy writers can omit both new columns.
BEGIN;

ALTER TABLE appkit_outbox
    ADD COLUMN claim_token uuid,
    ADD COLUMN lease_until timestamptz,
    ADD CONSTRAINT appkit_outbox_lease_pair CHECK (
        (claim_token IS NULL) = (lease_until IS NULL)
    );

-- Replay can make an older row eligible while a newer one is in flight.
CREATE UNIQUE INDEX appkit_outbox_claimed_key
    ON appkit_outbox (coalesce(partition_key, '')) WHERE claim_token IS NOT NULL;
CREATE INDEX appkit_outbox_expiry
    ON appkit_outbox (lease_until) WHERE lease_until IS NOT NULL;
CREATE INDEX appkit_outbox_pending_key
    ON appkit_outbox (coalesce(partition_key, ''), id)
    WHERE published_at IS NULL AND dead_at IS NULL;
CREATE INDEX appkit_outbox_pending_id
    ON appkit_outbox (id)
    WHERE published_at IS NULL AND dead_at IS NULL AND claim_token IS NULL;

COMMIT;
