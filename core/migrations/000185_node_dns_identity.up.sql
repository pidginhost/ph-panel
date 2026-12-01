-- A node's DNS transfer identity and cluster status from its heartbeat.
-- Everything but the pin columns is replaced on every beat; the approved
-- pin is what peers trust and only changes by enrollment or approval.
CREATE TABLE node_dns_identity (
    node_id              UUID PRIMARY KEY REFERENCES nodes(id) ON DELETE CASCADE,
    reported_pin         BYTEA CHECK (octet_length(reported_pin) = 32),
    approved_pin         BYTEA CHECK (octet_length(approved_pin) = 32),
    pending_pin          BYTEA CHECK (octet_length(pending_pin) = 32),
    knot_version         TEXT NOT NULL DEFAULT '',
    knot_tls             BOOLEAN NOT NULL DEFAULT false,
    csm_tcp_in_allow     BOOLEAN NOT NULL DEFAULT false,
    csm_firewall_active  BOOLEAN NOT NULL DEFAULT false,
    csm_ipv6_filtering   BOOLEAN NOT NULL DEFAULT false,
    state                TEXT NOT NULL DEFAULT 'unavailable' CHECK (state IN (
                             'unavailable', 'invalid_identity', 'standalone', 'prerequisites_missing',
                             'configuring', 'ready', 'degraded', 'blocked')),
    reason               TEXT NOT NULL DEFAULT '',
    desired_generation   BIGINT NOT NULL DEFAULT 0 CHECK (desired_generation >= 0),
    applied_generation   BIGINT NOT NULL DEFAULT 0 CHECK (applied_generation >= 0),
    tls_listen_addresses TEXT[] NOT NULL DEFAULT '{}',
    csm_warnings         TEXT[] NOT NULL DEFAULT '{}',
    reported_at          TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    pin_approved_at      TIMESTAMPTZ,
    pin_approved_by      UUID REFERENCES users(id) ON DELETE SET NULL,
    CHECK (pending_pin IS NULL OR approved_pin IS NOT NULL)
);
