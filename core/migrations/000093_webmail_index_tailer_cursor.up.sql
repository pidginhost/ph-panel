-- Phase 6.1 C0. Singleton cursor for the panel-side webmail
-- composer-index tailer. The tailer polls node_events for rows
-- with event_type starting with 'webmail.' and advances the cursor
-- after each successful Consumer.ApplyBatch commit.
--
-- The cursor is process-global (one logical "webmail" worker per
-- panel database) so the PK is the constant 'webmail'. Multiple
-- webmail processes against the same database race on the cursor
-- update; the guarded WHERE clause in the tailer keeps a stale
-- writer from rolling the cursor backwards. Consumer idempotence
-- (the webmail_index_seq SELECT FOR UPDATE) handles duplicate work
-- between racing processes.
--
-- The composite (last_received_at, last_node_event_id) handles the
-- node_events primary key being a UUID rather than a monotonic
-- bigint. Ordering by (received_at ASC, id ASC) is stable across
-- inserts that share a received_at timestamp; the partial index
-- below makes that ordering cheap.

CREATE TABLE IF NOT EXISTS webmail_index_tailer_cursor (
    id                 text PRIMARY KEY,
    last_received_at   timestamptz NOT NULL,
    last_node_event_id uuid NOT NULL,
    holder             text NOT NULL DEFAULT '',
    updated_at         timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT webmail_index_tailer_cursor_singleton
        CHECK (id = 'webmail')
);

INSERT INTO webmail_index_tailer_cursor (id, last_received_at, last_node_event_id)
VALUES (
    'webmail',
    'epoch'::timestamptz,
    '00000000-0000-0000-0000-000000000000'::uuid
)
ON CONFLICT (id) DO NOTHING;

-- Partial index on node_events: ordered by (received_at, id) and
-- scoped to webmail-prefixed events so the tailer's batch read
-- avoids a sequential scan of the full node_events log. The index
-- is intentionally narrow; non-webmail consumers (alerts,
-- observability) read different prefixes and use the existing
-- node_events_pkey + node_events_node_id_event_id_key indexes.
CREATE INDEX IF NOT EXISTS idx_node_events_webmail_cursor
    ON node_events (received_at ASC, id ASC)
    WHERE event_type LIKE 'webmail.%';
