-- Hold off new static rows between the preflight and the column drops.
LOCK TABLE plans, accounts, nodes, static_sites IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM plans WHERE kind = 'static')
       OR EXISTS (SELECT 1 FROM accounts WHERE kind = 'static')
       OR EXISTS (SELECT 1 FROM nodes WHERE node_type = 'static') THEN
        RAISE EXCEPTION 'cannot roll back while static plans, accounts or nodes exist'
            USING ERRCODE = 'check_violation', CONSTRAINT = 'static_nodes_in_use';
    END IF;
END;
$$;

DROP TRIGGER plans_kind_check_in_use ON plans;
DROP FUNCTION plans_kind_check_in_use();
DROP TRIGGER nodes_type_check_references ON nodes;
DROP FUNCTION nodes_type_check_references();
DROP TRIGGER accounts_node_hosts_check ON accounts;
DROP TRIGGER users_allowed_nodes_check ON users;
DROP TRIGGER account_migrations_node_check ON account_migrations;
DROP TRIGGER cpanel_migrations_node_check ON cpanel_migrations;
DROP FUNCTION node_type_mismatch_among(uuid[], text);

ALTER TABLE static_sites DROP COLUMN canonical_name;
ALTER TABLE nodes DROP CONSTRAINT nodes_node_type_check;
ALTER TABLE nodes ADD CONSTRAINT nodes_node_type_check CHECK (node_type IN ('hosting', 'dns_only'));
ALTER TABLE accounts DROP COLUMN kind;
ALTER TABLE plans DROP COLUMN kind;

-- Restore the placement checks of 000180.
-- dns_only_node_among share-locks the given nodes and returns one that is
-- dns_only, or NULL. The lock conflicts with the row lock a node_type UPDATE
-- takes, so an assignment and a conversion that race serialize: whichever
-- commits second sees the other's change and fails. The type is read by a
-- second statement so it sees the version committed after the wait.
CREATE OR REPLACE FUNCTION dns_only_node_among(ids uuid[]) RETURNS uuid
LANGUAGE plpgsql AS $$
DECLARE
    hit uuid;
BEGIN
    PERFORM 1 FROM nodes WHERE id = ANY(ids) ORDER BY id FOR SHARE;
    SELECT id INTO hit FROM nodes WHERE id = ANY(ids) AND node_type = 'dns_only' LIMIT 1;
    RETURN hit;
END;
$$;

CREATE OR REPLACE FUNCTION accounts_node_hosts_check() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    hit uuid := dns_only_node_among(ARRAY[NEW.node_id]);
BEGIN
    IF hit IS NOT NULL THEN
        RAISE EXCEPTION 'node % is dns_only and cannot host accounts', hit
            USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER accounts_node_hosts_check
    BEFORE INSERT OR UPDATE OF node_id ON accounts
    FOR EACH ROW EXECUTE FUNCTION accounts_node_hosts_check();

CREATE OR REPLACE FUNCTION users_allowed_nodes_check() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    hit uuid;
BEGIN
    IF TG_OP = 'UPDATE' AND NEW.allowed_node_ids IS NOT DISTINCT FROM OLD.allowed_node_ids THEN
        RETURN NEW;
    END IF;
    hit := dns_only_node_among(NEW.allowed_node_ids);
    IF hit IS NOT NULL THEN
        RAISE EXCEPTION 'node % is dns_only and cannot be in a reseller allow-list', hit
            USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER users_allowed_nodes_check
    BEFORE INSERT OR UPDATE OF allowed_node_ids ON users
    FOR EACH ROW EXECUTE FUNCTION users_allowed_nodes_check();

CREATE OR REPLACE FUNCTION account_migrations_node_check() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    hit uuid;
BEGIN
    IF NEW.status <> 'running' THEN
        RETURN NEW;
    END IF;
    hit := dns_only_node_among(ARRAY[NEW.source_node_id, NEW.dest_node_id]);
    IF hit IS NOT NULL THEN
        RAISE EXCEPTION 'node % is dns_only and cannot be a migration endpoint', hit
            USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER account_migrations_node_check
    BEFORE INSERT OR UPDATE OF status, source_node_id, dest_node_id ON account_migrations
    FOR EACH ROW EXECUTE FUNCTION account_migrations_node_check();

CREATE OR REPLACE FUNCTION cpanel_migrations_node_check() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    hit uuid;
BEGIN
    IF NEW.status NOT IN ('pending', 'running') THEN
        RETURN NEW;
    END IF;
    hit := dns_only_node_among(ARRAY[NEW.node_id]);
    IF hit IS NOT NULL THEN
        RAISE EXCEPTION 'node % is dns_only and cannot be a migration target', hit
            USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER cpanel_migrations_node_check
    BEFORE INSERT OR UPDATE OF status, node_id ON cpanel_migrations
    FOR EACH ROW EXECUTE FUNCTION cpanel_migrations_node_check();

-- A node cannot become dns_only while anything still places work on it.
-- The CONSTRAINT names let the panel tell the operator which reference
-- blocked the change.
CREATE OR REPLACE FUNCTION nodes_dns_only_check() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.node_type <> 'dns_only' OR OLD.node_type = 'dns_only' THEN
        RETURN NEW;
    END IF;
    IF EXISTS (SELECT 1 FROM accounts WHERE node_id = NEW.id) THEN
        RAISE EXCEPTION 'node % has accounts and cannot become dns_only', NEW.id
            USING ERRCODE = 'check_violation', CONSTRAINT = 'nodes_dns_only_accounts';
    END IF;
    IF EXISTS (SELECT 1 FROM users WHERE NEW.id = ANY(allowed_node_ids)) THEN
        RAISE EXCEPTION 'node % is in a reseller allow-list and cannot become dns_only', NEW.id
            USING ERRCODE = 'check_violation', CONSTRAINT = 'nodes_dns_only_allow_list';
    END IF;
    IF EXISTS (SELECT 1 FROM account_migrations
               WHERE status = 'running' AND (source_node_id = NEW.id OR dest_node_id = NEW.id))
       OR EXISTS (SELECT 1 FROM cpanel_migrations
                  WHERE status IN ('pending', 'running') AND node_id = NEW.id) THEN
        RAISE EXCEPTION 'node % has an in-flight migration and cannot become dns_only', NEW.id
            USING ERRCODE = 'check_violation', CONSTRAINT = 'nodes_dns_only_migration';
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER nodes_dns_only_check
    BEFORE UPDATE OF node_type ON nodes
    FOR EACH ROW EXECUTE FUNCTION nodes_dns_only_check();
