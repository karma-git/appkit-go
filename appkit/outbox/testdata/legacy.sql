-- Minimal pre-lease schema for testing upgrades and fresh installations.
CREATE TABLE appkit_outbox (
    id bigserial PRIMARY KEY,
    message_id uuid NOT NULL UNIQUE,
    topic text NOT NULL,
    partition_key text NOT NULL DEFAULT '',
    payload bytea NOT NULL,
    headers jsonb NOT NULL DEFAULT '{}',
    created_at timestamptz NOT NULL DEFAULT now(),
    attempts integer NOT NULL DEFAULT 0,
    next_attempt_at timestamptz NOT NULL DEFAULT now(),
    last_error text,
    dead_at timestamptz,
    published_at timestamptz
);

CREATE FUNCTION notify_outbox() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    PERFORM pg_notify(TG_TABLE_NAME, '');
    RETURN NEW;
END $$;

CREATE TRIGGER notify_outbox AFTER INSERT ON appkit_outbox
    FOR EACH ROW EXECUTE FUNCTION notify_outbox();
