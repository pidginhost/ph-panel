-- Track which sub-path under a domain a database belongs to. The
-- WordPress installer creates one DB per (domain, install path)
-- so a single domain can host example.com + example.com/blog
-- with their own DB each. Empty string means "the domain root" — the
-- only mode we supported before this migration.
--
-- Combined with #46's domain_id, the cascade-on-delete now scopes
-- correctly: deleting a domain drops every install at every path
-- under it, but installs on a different domain stay alone.
ALTER TABLE databases
    ADD COLUMN install_path TEXT NOT NULL DEFAULT '';

-- Same DB name twice within a domain would still be silly even at
-- different paths, but this makes (domain_id, install_path) usable
-- as the install identifier going forward.
CREATE UNIQUE INDEX IF NOT EXISTS idx_databases_install_path
    ON databases(domain_id, install_path)
    WHERE domain_id IS NOT NULL;
