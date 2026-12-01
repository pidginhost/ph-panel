-- Per-account Git repositories (cPanel "Git Version Control" parity).
-- The panel is the source of truth for repo metadata; the agent's
-- GitService performs the actual clone/pull/deploy as the tenant user.
-- repo_path and deploy_path are relative to the tenant home; the agent
-- re-validates containment before touching the filesystem.

CREATE TABLE git_repositories (
    id                  UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    account_id          UUID NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    name                VARCHAR(100) NOT NULL,
    repo_path           VARCHAR(512) NOT NULL,
    clone_url           TEXT NOT NULL DEFAULT '',
    deploy_path         VARCHAR(512) NOT NULL DEFAULT '',
    default_branch      VARCHAR(255) NOT NULL DEFAULT '',
    last_commit         VARCHAR(64) NOT NULL DEFAULT '',
    last_commit_message TEXT NOT NULL DEFAULT '',
    last_commit_at      TIMESTAMPTZ,
    created_at          TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE(account_id, repo_path)
);

CREATE INDEX idx_git_repositories_account ON git_repositories(account_id);
