CREATE TABLE app_registry (
    account_id UUID NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    app        VARCHAR(50) NOT NULL,
    enabled    BOOLEAN NOT NULL DEFAULT TRUE,
    PRIMARY KEY (account_id, app)
);
