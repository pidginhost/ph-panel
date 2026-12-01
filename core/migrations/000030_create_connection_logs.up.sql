CREATE TABLE connection_logs (
    id         UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    level      VARCHAR(10) NOT NULL DEFAULT 'success',
    node_id    UUID REFERENCES nodes(id),
    node_name  TEXT NOT NULL DEFAULT '',
    target     TEXT NOT NULL DEFAULT '',
    method     TEXT NOT NULL DEFAULT '',
    path       TEXT NOT NULL DEFAULT '',
    status     INTEGER NOT NULL DEFAULT 0,
    duration_ms INTEGER NOT NULL DEFAULT 0,
    message    TEXT NOT NULL DEFAULT '',
    error      TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX idx_connection_logs_created ON connection_logs(created_at DESC);
CREATE INDEX idx_connection_logs_level ON connection_logs(level);
CREATE INDEX idx_connection_logs_node ON connection_logs(node_id) WHERE node_id IS NOT NULL;
