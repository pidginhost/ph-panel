CREATE TABLE account_traffic (
    account_id uuid NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    month text NOT NULL CHECK (month ~ '^[0-9]{4}-(0[1-9]|1[012])$'),
    used_bytes bigint NOT NULL CHECK (used_bytes >= 0),
    sites jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(sites) = 'object'),
    PRIMARY KEY (account_id, month)
);
