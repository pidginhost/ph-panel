-- A parked domain shows the site of another domain of its account. Until now
-- only its folder said which; the target is recorded so the two can change
-- together. Removing the target leaves the parked domain with its folder.
ALTER TABLE domains
    ADD COLUMN alias_target_domain_id UUID REFERENCES domains(id) ON DELETE SET NULL,
    ADD CONSTRAINT domains_alias_target_parked
        CHECK (alias_target_domain_id IS NULL OR (type = 'parked' AND alias_target_domain_id <> id));

-- Existing parked domains get the main or addon domain of their account that
-- serves the same folder, when exactly one does. Folders are compared as the
-- node resolves them: blank is public_html, repeated and trailing slashes do
-- not count, and an absolute path inside the home equals the relative one.
-- An account's first domain is stored with its absolute path. One set-based
-- statement, so the time grows with the table, not with its square.
WITH roots AS (
    SELECT d.id, d.account_id, d.type,
           CASE
               WHEN btrim(coalesce(d.document_root, '')) = '' THEN 'public_html'
               WHEN p.home <> '' AND left(p.path, length(p.home) + 1) = p.home || '/'
                   THEN substr(p.path, length(p.home) + 2)
               ELSE p.path
           END AS root
      FROM domains d
      JOIN accounts a ON a.id = d.account_id
     CROSS JOIN LATERAL (
         SELECT rtrim(btrim(a.home_dir), '/') AS home,
                rtrim(regexp_replace(btrim(coalesce(d.document_root, '')), '/{2,}', '/', 'g'), '/') AS path
     ) p
     WHERE d.status <> 'deleted' AND d.type IN ('main', 'addon', 'parked')
), sole_sites AS (
    SELECT account_id, root, (array_agg(id))[1] AS id
      FROM roots
     WHERE type IN ('main', 'addon')
     GROUP BY account_id, root
    HAVING count(*) = 1
)
UPDATE domains d
   SET alias_target_domain_id = s.id
  FROM roots r
  JOIN sole_sites s ON s.account_id = r.account_id AND s.root = r.root
 WHERE r.type = 'parked' AND d.id = r.id;

CREATE INDEX idx_domains_alias_target ON domains (alias_target_domain_id)
    WHERE alias_target_domain_id IS NOT NULL;

-- A domain with static hosting turned on.
CREATE TABLE static_sites (
    domain_id              UUID PRIMARY KEY REFERENCES domains(id) ON DELETE CASCADE,
    spa_mode               TEXT NOT NULL DEFAULT 'auto' CHECK (spa_mode IN ('auto', 'on', 'off')),
    -- The document root before the first deploy switched it, byte for byte;
    -- NULL while the root is not switched. Set without confirmed, it marks a
    -- switch, or the undoing of one, that is not finished.
    previous_document_root VARCHAR(500),
    -- The live version as last read from the node. No foreign key: a version
    -- made over SFTP has no deploy row.
    active_release         UUID,
    -- The node confirmed the static vhost after the switch.
    confirmed              BOOLEAN NOT NULL DEFAULT FALSE,
    created_at             TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at             TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- A version on the node that a customer asked to make live: at most one per
-- site, and no deploy of the site is applied meanwhile. The row goes when the
-- version is live, and stays with the error when a site's first one is not.
CREATE TABLE static_activations (
    domain_id     UUID PRIMARY KEY REFERENCES static_sites(domain_id) ON DELETE CASCADE,
    -- No foreign key: a version made over SFTP has no deploy row.
    release_id    UUID NOT NULL,
    -- One per attempt. Only its holder may write for it.
    holder        UUID NOT NULL,
    -- Past this time whoever worked on it is gone. NULL once it failed.
    running_until TIMESTAMPTZ,
    -- Not an activation: the site's last version is being removed from the
    -- node, and nothing else may work on the site meanwhile.
    removing      BOOLEAN NOT NULL DEFAULT FALSE,
    error_code    TEXT NOT NULL DEFAULT '',
    error_message TEXT NOT NULL DEFAULT '',
    error_line    INTEGER NOT NULL DEFAULT 0 CHECK (error_line >= 0),
    CONSTRAINT static_activations_end CHECK ((running_until IS NULL) = (error_code <> '')),
    CONSTRAINT static_activations_removing CHECK (NOT removing OR running_until IS NOT NULL)
);

-- Folders sites/<domain> of removed domains that the node still has to
-- delete. Kept until the node did it: it refuses until it has applied the
-- removal of the domain, and for a while after its agent starts.
CREATE TABLE static_site_removals (
    domain_id       UUID PRIMARY KEY REFERENCES domains(id) ON DELETE CASCADE,
    attempts        INTEGER NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    next_attempt_at TIMESTAMPTZ NOT NULL,
    last_error      TEXT NOT NULL DEFAULT '',
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- Set with the first static site of an account that is switched, and never
-- cleared: the node may hold the site after the panel forgot it.
ALTER TABLE accounts ADD COLUMN had_static_site BOOLEAN NOT NULL DEFAULT FALSE;

-- One upload of a version; its id is also the release id on the node.
CREATE TABLE static_deploys (
    id                UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    domain_id         UUID NOT NULL REFERENCES domains(id) ON DELETE CASCADE,
    account_id        UUID NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    state             TEXT NOT NULL DEFAULT 'pending'
        CHECK (state IN ('pending', 'uploading', 'applying', 'active', 'failed', 'expired', 'kept', 'removed')),
    -- SHA-256 of the ticket; the ticket itself is never stored.
    ticket_hash       BYTEA NOT NULL UNIQUE CHECK (octet_length(ticket_hash) = 32),
    -- Uploads and finish until ticket_expires_at, reading the state until
    -- status_expires_at.
    ticket_expires_at TIMESTAMPTZ NOT NULL,
    status_expires_at TIMESTAMPTZ NOT NULL,
    staging_id        TEXT NOT NULL DEFAULT '',
    archive_sha256    BYTEA CHECK (archive_sha256 IS NULL OR octet_length(archive_sha256) = 32),
    total_bytes       BIGINT NOT NULL DEFAULT 0 CHECK (total_bytes >= 0),
    received_bytes    BIGINT NOT NULL DEFAULT 0 CHECK (received_bytes BETWEEN 0 AND total_bytes),
    files             INTEGER NOT NULL DEFAULT 0 CHECK (files >= 0),
    bytes             BIGINT NOT NULL DEFAULT 0 CHECK (bytes >= 0),
    skipped           INTEGER NOT NULL DEFAULT 0 CHECK (skipped >= 0),
    notices           JSONB NOT NULL DEFAULT '[]'::jsonb CHECK (jsonb_typeof(notices) = 'array'),
    note              VARCHAR(200) NOT NULL DEFAULT '',
    source            TEXT NOT NULL CHECK (source IN ('session', 'api_token')),
    created_by        UUID REFERENCES users(id) ON DELETE SET NULL,
    -- No foreign key: revoking a token deletes its row, and a deploy it
    -- opened must still be told apart from one opened in a session.
    api_token_id      UUID,
    error_code        TEXT NOT NULL DEFAULT '',
    error_message     TEXT NOT NULL DEFAULT '',
    error_line        INTEGER NOT NULL DEFAULT 0 CHECK (error_line >= 0),
    -- Order and time of the accepted finish. Deploys of a domain apply in
    -- finish_seq order.
    finish_seq        BIGINT UNIQUE,
    finished_at       TIMESTAMPTZ,
    -- Attempts the node did not answer, when the next one is due and why
    -- the last one failed.
    attempts          INTEGER NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    next_attempt_at   TIMESTAMPTZ,
    last_error        TEXT NOT NULL DEFAULT '',
    claimed_by        TEXT NOT NULL DEFAULT '',
    claimed_at        TIMESTAMPTZ,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT static_deploys_expiry_order CHECK (ticket_expires_at <= status_expires_at),
    CONSTRAINT static_deploys_token_source CHECK ((source = 'api_token') = (api_token_id IS NOT NULL)),
    CONSTRAINT static_deploys_finish_pair CHECK ((finish_seq IS NULL) = (finished_at IS NULL)),
    -- Only a deploy whose finish was accepted is applied or kept; one that
    -- never finished is pending, uploading or expired. Either may fail.
    CONSTRAINT static_deploys_finish_state
        CHECK (state = 'failed' OR (finish_seq IS NULL) = (state IN ('pending', 'uploading', 'expired'))),
    CONSTRAINT static_deploys_claim_pair CHECK ((claimed_by = '') = (claimed_at IS NULL))
);

CREATE SEQUENCE static_deploys_finish_seq;

CREATE INDEX idx_static_deploys_domain ON static_deploys (domain_id, created_at DESC);
CREATE INDEX idx_static_deploys_account ON static_deploys (account_id);
CREATE INDEX idx_static_deploys_applying ON static_deploys (domain_id, finish_seq)
    WHERE state = 'applying';
CREATE INDEX idx_static_deploys_unfinished ON static_deploys (ticket_expires_at)
    WHERE state IN ('pending', 'uploading');
