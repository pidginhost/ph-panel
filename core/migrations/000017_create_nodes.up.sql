CREATE TYPE node_mode AS ENUM ('all_in_one', 'independent');
CREATE TYPE node_status AS ENUM ('active', 'provisioning', 'disabled');

CREATE TABLE nodes (
    id           UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    name         VARCHAR(255) NOT NULL,
    hostname     VARCHAR(255) NOT NULL,
    ip_address   VARCHAR(45) DEFAULT '',
    mode         node_mode NOT NULL DEFAULT 'all_in_one',
    status       node_status NOT NULL DEFAULT 'active',
    max_accounts INT NOT NULL DEFAULT 0,
    notes        TEXT DEFAULT '',
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE UNIQUE INDEX idx_nodes_name ON nodes(name);

CREATE TABLE node_services (
    id           UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    node_id      UUID NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
    service_type VARCHAR(50) NOT NULL,
    engine       VARCHAR(50),
    protocol     VARCHAR(50) NOT NULL,
    host         VARCHAR(255) NOT NULL,
    port         INT NOT NULL,
    root_path    VARCHAR(500) DEFAULT '',
    extra_config JSONB DEFAULT '{}',
    is_default   BOOLEAN NOT NULL DEFAULT false,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE(node_id, service_type, engine)
);

CREATE INDEX idx_node_services_node ON node_services(node_id);

ALTER TABLE accounts ADD COLUMN node_id UUID REFERENCES nodes(id);
CREATE INDEX idx_accounts_node ON accounts(node_id);
