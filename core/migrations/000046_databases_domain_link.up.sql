-- Link a database row to the domain it was provisioned for. The
-- WordPress installer creates one DB per (domain, install) and we
-- need that link so a "delete domain + wipe everything" cascade
-- can drop the right databases. Nullable so manually-created
-- databases (CLI-driven, no associated domain) and pre-migration
-- rows continue to make sense.
--
-- ON DELETE SET NULL on the FK so deleting a domain doesn't
-- automatically drop the panel-side DB row — the cascade handler
-- in api/account/domains.go is the explicit driver. That keeps
-- the panel-DB delete + agent-DB DROP in lockstep instead of a
-- silent orphan on the agent.
ALTER TABLE databases
    ADD COLUMN domain_id UUID REFERENCES domains(id) ON DELETE SET NULL;

CREATE INDEX idx_databases_domain ON databases(domain_id);
