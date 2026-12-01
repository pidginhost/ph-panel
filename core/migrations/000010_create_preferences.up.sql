CREATE TABLE preferences (
    user_id    UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    app        VARCHAR(50),
    key        VARCHAR(100) NOT NULL,
    value      JSONB NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE(user_id, app, key)
);

CREATE INDEX idx_preferences_user ON preferences(user_id);
