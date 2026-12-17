-- Dedicated addresses of accounts. The operator adds each address to a
-- node's interfaces and to this pool; an account on a plan with
-- dedicated_ip holds one IPv4 and, when the pool has one, one IPv6 of its
-- node. The composite key ties a held address to the account's node, so a
-- change of node that does not first release the address fails at commit.
ALTER TABLE accounts ADD CONSTRAINT accounts_id_node_id_key UNIQUE (id, node_id);

CREATE TABLE node_ip_addresses (
    id              UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    node_id         UUID        NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
    address         INET        NOT NULL UNIQUE
        CHECK (masklen(address) = CASE family(address) WHEN 4 THEN 32 ELSE 128 END),
    -- The address's reverse DNS name, announced as HELO by mail sent from
    -- it. Empty keeps mail on the node's shared address.
    hostname        TEXT        NOT NULL DEFAULT '',
    account_id      UUID,
    -- The holder before the last release, preferred when it asks again so
    -- a move back or a re-upgrade gets the same address.
    last_account_id UUID,
    released_at     TIMESTAMPTZ,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    FOREIGN KEY (account_id, node_id) REFERENCES accounts (id, node_id)
        ON DELETE SET NULL (account_id) DEFERRABLE INITIALLY DEFERRED
);

CREATE UNIQUE INDEX node_ip_addresses_account_family
    ON node_ip_addresses (account_id, family(address)) WHERE account_id IS NOT NULL;
CREATE INDEX node_ip_addresses_free ON node_ip_addresses (node_id) WHERE account_id IS NULL;

-- Every release, the account delete's SET NULL included, records when and
-- from whom, so allocation reuses the address released longest ago.
CREATE FUNCTION node_ip_address_released() RETURNS trigger AS $$
BEGIN
    NEW.released_at := NOW();
    NEW.last_account_id := OLD.account_id;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

CREATE TRIGGER node_ip_address_released
    BEFORE UPDATE OF account_id ON node_ip_addresses
    FOR EACH ROW WHEN (OLD.account_id IS NOT NULL AND NEW.account_id IS NULL)
    EXECUTE FUNCTION node_ip_address_released();
