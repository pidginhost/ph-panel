ALTER TABLE node_health ADD COLUMN static_storage jsonb
    CHECK (jsonb_typeof(static_storage) = 'array' AND jsonb_array_length(static_storage) BETWEEN 1 AND 4);
ALTER TABLE node_health ADD COLUMN storage_observed_at timestamptz;
