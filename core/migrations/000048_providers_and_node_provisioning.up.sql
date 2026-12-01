-- Cloud-provider integration. The panel can now hold a registry
-- of compute providers (PidginHost first, others later) and drive
-- VM creation directly when an operator clicks "Add node from
-- provider" instead of asking them to spin up a VM by hand.
--
-- A `provider` is essentially "credentials + provider type" — the
-- panel-side adapter for that type knows how to call the provider's
-- API. A `node` may optionally reference a `provider` and a
-- provider-side VM id; manual nodes (existing) leave both null.

CREATE TABLE providers (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    type            TEXT NOT NULL,         -- "pidginhost", "digitalocean", ...
    name            TEXT NOT NULL,         -- operator-friendly label
    -- AES-256-GCM ciphertext of the JSON credentials blob. Each
    -- provider type interprets the cleartext shape itself; the
    -- panel never reads this without the encryption key in hand.
    credentials_enc BYTEA NOT NULL,
    -- Free-form provider-specific config (default region, default
    -- ssh-key id, ...). NOT credentials — kept separate so an audit
    -- log of changes can render this without leaking secrets.
    config          JSONB NOT NULL DEFAULT '{}'::jsonb,
    enabled         BOOLEAN NOT NULL DEFAULT TRUE,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (type, name)
);

ALTER TABLE nodes
    ADD COLUMN provider_id     UUID REFERENCES providers(id) ON DELETE SET NULL,
    -- Provider-side VM identifier (PidginHost server id, DO droplet
    -- id, ...). Stringly-typed because providers don't agree on
    -- whether the id is a number, UUID, or slug.
    ADD COLUMN provider_vm_id  TEXT,
    -- Lifecycle state separate from `status` — `status` reflects
    -- "is the node usable for tenants", `provision_state` reflects
    -- "where in the auto-provisioning workflow are we". Manual
    -- nodes default to "ready" and never transition. Auto nodes
    -- walk: pending → creating → cloud_init → registering → ready,
    -- with `error` as a terminal failure that the operator either
    -- retries or destroys.
    ADD COLUMN provision_state TEXT NOT NULL DEFAULT 'ready',
    ADD COLUMN provision_error TEXT,
    ADD COLUMN provision_spec  JSONB NOT NULL DEFAULT '{}'::jsonb;

CREATE INDEX idx_nodes_provider_id ON nodes(provider_id) WHERE provider_id IS NOT NULL;
CREATE INDEX idx_nodes_provision_state ON nodes(provision_state)
    WHERE provision_state NOT IN ('ready', 'manual');

-- Bootstrap-token storage stays in the existing bootstrap_tokens
-- table. The auto-provisioner re-uses TokenService.Issue and the
-- agent's regular Bootstrap dance; nothing new needed here.
