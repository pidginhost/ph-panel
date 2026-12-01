-- Per-account runtime selection: which language stack the agent
-- should spawn for this account's domains. Maps directly to the
-- agent's RuntimeConfig (`tenant.runtime` in the proto) and gates
-- whether the runtime provisioner brings up a per-tenant php-fpm
-- pool, gunicorn worker, or node process.
--
-- Defaults are 'php' / '8.4' because that is the modern stable
-- PHP series the agent's runtime registry already supports and
-- aligns with the typical shared-hosting workload (WordPress,
-- Laravel, etc.). Existing accounts pick up the defaults on
-- migration without operator intervention; the next agent
-- ApplyChange UPDATE for any of them will roll their stack to
-- PHP 8.4.
--
-- runtime_name is constrained to the values the agent registers in
-- internal/provisioner/runtime: php / python / node / static. A
-- CHECK rather than a CREATE TYPE is used here because the
-- supported set is expected to grow with each agent release and
-- enums are far more painful to extend than a CHECK.
ALTER TABLE accounts
    ADD COLUMN runtime_name    TEXT NOT NULL DEFAULT 'php',
    ADD COLUMN runtime_version TEXT NOT NULL DEFAULT '8.4';

ALTER TABLE accounts
    ADD CONSTRAINT accounts_runtime_name_check
    CHECK (runtime_name IN ('php', 'python', 'node', 'static'));
