ALTER TABLE plans ADD COLUMN kind TEXT NOT NULL DEFAULT 'hosting' CHECK (kind IN ('hosting', 'static'));
ALTER TABLE accounts ADD COLUMN kind TEXT NOT NULL DEFAULT 'hosting' CHECK (kind IN ('hosting', 'static'));
ALTER TABLE nodes DROP CONSTRAINT nodes_node_type_check;
ALTER TABLE nodes ADD CONSTRAINT nodes_node_type_check CHECK (node_type IN ('hosting', 'static', 'dns_only'));
ALTER TABLE static_sites ADD COLUMN canonical_name VARCHAR(253) NOT NULL DEFAULT '';

-- FOR SHARE conflicts with a node type update. The second statement sees
-- the version committed after the wait. In the other order the type update
-- waits for the assignment and then sees the new reference. A reseller
-- allow-list (NULL kind) accepts both kinds, but never a DNS-only node.
CREATE FUNCTION node_type_mismatch_among(ids uuid[], kind text) RETURNS uuid
LANGUAGE plpgsql AS $$
DECLARE
    hit uuid;
BEGIN
    PERFORM 1 FROM nodes WHERE id = ANY(ids) ORDER BY id FOR SHARE;
    SELECT id INTO hit FROM nodes WHERE id = ANY(ids)
        AND (node_type = 'dns_only' OR node_type <> kind) LIMIT 1;
    RETURN hit;
END;
$$;

CREATE FUNCTION plans_kind_check_in_use() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.kind <> OLD.kind AND EXISTS (SELECT 1 FROM accounts WHERE plan_id = OLD.id) THEN
        RAISE EXCEPTION 'plan % has accounts and cannot change kind', OLD.id
            USING ERRCODE = 'check_violation', CONSTRAINT = 'plans_kind_in_use';
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER plans_kind_check_in_use
    BEFORE UPDATE OF kind ON plans
    FOR EACH ROW EXECUTE FUNCTION plans_kind_check_in_use();

CREATE OR REPLACE FUNCTION accounts_node_hosts_check() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    hit uuid;
BEGIN
    IF TG_OP = 'UPDATE' AND NEW.kind <> OLD.kind THEN
        RAISE EXCEPTION 'account % cannot change kind', OLD.id
            USING ERRCODE = 'check_violation', CONSTRAINT = 'accounts_kind_immutable';
    END IF;
    IF NEW.plan_id IS NOT NULL AND (TG_OP = 'INSERT' OR NEW.plan_id IS DISTINCT FROM OLD.plan_id) THEN
        -- Serialize plan assignment with plan conversion just as for nodes.
        PERFORM 1 FROM plans WHERE id = NEW.plan_id FOR SHARE;
        IF EXISTS (SELECT 1 FROM plans WHERE id = NEW.plan_id AND kind <> NEW.kind) THEN
            RAISE EXCEPTION 'plan % does not match account kind %', NEW.plan_id, NEW.kind
                USING ERRCODE = 'check_violation', CONSTRAINT = 'accounts_plan_kind';
        END IF;
    END IF;
    IF NEW.node_id IS NOT NULL AND (TG_OP = 'INSERT' OR NEW.node_id IS DISTINCT FROM OLD.node_id) THEN
        hit := node_type_mismatch_among(ARRAY[NEW.node_id], NEW.kind);
        IF hit IS NOT NULL THEN
            RAISE EXCEPTION 'node % is % and cannot host % accounts', hit, (SELECT node_type FROM nodes WHERE id = hit), NEW.kind
                USING ERRCODE = 'check_violation', CONSTRAINT = 'accounts_node_kind';
        END IF;
    END IF;
    RETURN NEW;
END;
$$;

DROP TRIGGER accounts_node_hosts_check ON accounts;
CREATE TRIGGER accounts_node_hosts_check
    BEFORE INSERT OR UPDATE OF node_id, plan_id, kind ON accounts
    FOR EACH ROW EXECUTE FUNCTION accounts_node_hosts_check();

CREATE OR REPLACE FUNCTION users_allowed_nodes_check() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    hit uuid;
BEGIN
    IF TG_OP = 'UPDATE' AND NEW.allowed_node_ids IS NOT DISTINCT FROM OLD.allowed_node_ids THEN
        RETURN NEW;
    END IF;
    hit := node_type_mismatch_among(NEW.allowed_node_ids, NULL);
    IF hit IS NOT NULL THEN
        RAISE EXCEPTION 'node % is dns_only and cannot be in a reseller allow-list', hit
            USING ERRCODE = 'check_violation', CONSTRAINT = 'users_allowed_nodes_kind';
    END IF;
    RETURN NEW;
END;
$$;

CREATE OR REPLACE FUNCTION account_migrations_node_check() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    hit uuid;
BEGIN
    IF NEW.status <> 'running' THEN
        RETURN NEW;
    END IF;
    hit := node_type_mismatch_among(ARRAY[NEW.source_node_id, NEW.dest_node_id],
        (SELECT kind FROM accounts WHERE id = NEW.account_id));
    IF hit IS NOT NULL THEN
        RAISE EXCEPTION 'node % is % and cannot migrate account %', hit, (SELECT node_type FROM nodes WHERE id = hit), NEW.account_id
            USING ERRCODE = 'check_violation', CONSTRAINT = 'account_migrations_node_kind';
    END IF;
    RETURN NEW;
END;
$$;

DROP TRIGGER account_migrations_node_check ON account_migrations;
CREATE TRIGGER account_migrations_node_check
    BEFORE INSERT OR UPDATE OF account_id, status, source_node_id, dest_node_id ON account_migrations
    FOR EACH ROW EXECUTE FUNCTION account_migrations_node_check();

CREATE OR REPLACE FUNCTION cpanel_migrations_node_check() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    hit uuid;
BEGIN
    IF NEW.status NOT IN ('pending', 'running') THEN
        RETURN NEW;
    END IF;
    hit := node_type_mismatch_among(ARRAY[NEW.node_id], 'hosting');
    IF hit IS NOT NULL THEN
        RAISE EXCEPTION 'node % is % and cannot be a cPanel migration target', hit, (SELECT node_type FROM nodes WHERE id = hit)
            USING ERRCODE = 'check_violation', CONSTRAINT = 'cpanel_migrations_node_kind';
    END IF;
    RETURN NEW;
END;
$$;

DROP TRIGGER nodes_dns_only_check ON nodes;
DROP FUNCTION nodes_dns_only_check();
DROP FUNCTION dns_only_node_among(uuid[]);

CREATE FUNCTION nodes_type_check_references() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    -- Keep the names that identify a blocked DNS-only conversion to the panel.
    prefix text := CASE WHEN NEW.node_type = 'dns_only' THEN 'nodes_dns_only_' ELSE 'nodes_type_' END;
BEGIN
    IF NEW.node_type = OLD.node_type THEN
        RETURN NEW;
    END IF;
    IF EXISTS (SELECT 1 FROM accounts WHERE node_id = OLD.id) THEN
        RAISE EXCEPTION 'node % has accounts and cannot become %', OLD.id, NEW.node_type
            USING ERRCODE = 'check_violation', CONSTRAINT = prefix || 'accounts';
    END IF;
    IF NEW.node_type = 'dns_only' AND EXISTS (SELECT 1 FROM users WHERE OLD.id = ANY(allowed_node_ids)) THEN
        RAISE EXCEPTION 'node % is in a reseller allow-list and cannot become dns_only', OLD.id
            USING ERRCODE = 'check_violation', CONSTRAINT = 'nodes_dns_only_allow_list';
    END IF;
    IF EXISTS (SELECT 1 FROM account_migrations
               WHERE status = 'running' AND (source_node_id = OLD.id OR dest_node_id = OLD.id))
       OR EXISTS (SELECT 1 FROM cpanel_migrations
                  WHERE status IN ('pending', 'running') AND node_id = OLD.id) THEN
        RAISE EXCEPTION 'node % has an in-flight migration and cannot become %', OLD.id, NEW.node_type
            USING ERRCODE = 'check_violation', CONSTRAINT = prefix || 'migration';
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER nodes_type_check_references
    BEFORE UPDATE OF node_type ON nodes
    FOR EACH ROW EXECUTE FUNCTION nodes_type_check_references();
