-- Admin Runtime Manager: panel-side runtime definition catalog. The
-- table is the source of truth for the operator-managed layer the
-- agent receives via SetRuntimes. Mirrors the on-disk YAML shape
-- closely so future imports / exports stay 1:1.
--
-- (name, version) is the primary identity tuple — same family can
-- carry multiple versions, but every (php, 8.4) row is unique.
--
-- packages, env, and health_check ride as JSON because their nested
-- shape (per-distro lists, free-form key/value, polymorphic probe
-- spec) doesn't justify normalised tables yet.
--
-- scope (Phase B): empty array = fleet-wide push; non-empty array
-- = label-scoped — only nodes with at least one matching label
-- receive this runtime. Default empty preserves Phase A behaviour
-- when migration 000059 (nodes.labels) hasn't shipped yet.
CREATE TABLE IF NOT EXISTS runtimes (
    id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    name            VARCHAR(64)  NOT NULL,
    version         VARCHAR(32)  NOT NULL,
    "binary"        VARCHAR(255) NOT NULL DEFAULT '',
    args            TEXT[]       NOT NULL DEFAULT '{}',
    socket_type     VARCHAR(16)  NOT NULL DEFAULT 'unix',
    socket_path     VARCHAR(255) NOT NULL DEFAULT '',
    packages        JSONB        NOT NULL DEFAULT '{}'::jsonb,
    config_template VARCHAR(255) NOT NULL DEFAULT '',
    nsjail_profile  VARCHAR(64)  NOT NULL DEFAULT '',
    env             JSONB        NOT NULL DEFAULT '{}'::jsonb,
    health_check    JSONB        NOT NULL DEFAULT '{}'::jsonb,
    scope           TEXT[]       NOT NULL DEFAULT '{}',
    created_at      TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT now(),
    updated_at      TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT now(),
    UNIQUE(name, version)
);

CREATE INDEX IF NOT EXISTS idx_runtimes_name ON runtimes(name);
