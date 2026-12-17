# Core Database Schema

PostgreSQL schema for the PH Panel core application.

## Service access

Migration 201 introduced `service_clients` for reseller billing. Migration 203
keeps those rows and also allows an owner with a single static node. A check
constraint requires exactly one of these scopes. Each client selects a plan
created by that provider. Downgrade to 202 fails while direct clients exist.
Migration 204 stores additional direct grants in `service_client_plans`.
Downgrade to 203 requires clearing grants and moving direct accounts to their default plans.
`service_credentials` holds a digest, the last four characters, source networks,
expiry and revocation. A client can rotate between two usable credentials.
`service_accounts` reserves each (client_id, ref) even after removal. Its
account FK clears on deletion. The original account, node, username and
operation lease remain available to finish the node cleanup.
`accounts.billing_hold` combines with account status when computing access.
`service_removals` records removals for the rolling hourly limits.
API tokens and static deploys record the issuing service credential.
Audit entries carry the actor type, credential ID and optional customer label.

Migration 202 records retired primary addresses in `service_node_addresses`,
independent of node lifetime. It also protects the username, password hash,
email and role of a managed account's synthetic user against changes.

## Role Hierarchy

```
Server Owner (role=owner)
├── Creates plans (resource limit templates)
├── Creates resellers (assigns plan limits)
├── Can act as reseller directly
│
├── Reseller (role=reseller, parent_id=owner)
│   ├── Creates accounts within their allocated limits
│   ├── Can assign plans to accounts
│   ├── Manages domains, email, apps for their accounts
│   │
│   └── Account Owner (role=account, parent_id=reseller)
│       ├── Manages their own domains, subdomains
│       ├── Manages their email accounts, forwarders
│       ├── Uses apps (file-manager, db-manager, etc.)
│       └── Subject to plan limits
```

## Tables

### plans

Resource limit templates created by the server owner and assigned to accounts.

```sql
CREATE TABLE plans (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    name            VARCHAR(100) NOT NULL UNIQUE,
    description     TEXT,
    kind            TEXT NOT NULL DEFAULT 'hosting' CHECK (kind IN ('hosting', 'static')),

    -- Storage limits
    disk_space_mb   BIGINT NOT NULL DEFAULT 0,          -- 0 = unlimited
    bandwidth_mb    BIGINT NOT NULL DEFAULT 0,

    -- Resource limits
    memory_mb       INT NOT NULL DEFAULT 0,
    cpu_cores       INT NOT NULL DEFAULT 0,

    -- Domain limits
    max_domains         INT NOT NULL DEFAULT 1,
    max_subdomains      INT NOT NULL DEFAULT 5,
    max_parked_domains  INT NOT NULL DEFAULT 0,

    -- Email limits
    max_email_accounts  INT NOT NULL DEFAULT 5,
    max_email_forwarders INT NOT NULL DEFAULT 10,
    max_email_lists     INT NOT NULL DEFAULT 0,
    email_quota_mb      INT NOT NULL DEFAULT 250,       -- per-mailbox default

    -- Database limits
    max_databases       INT NOT NULL DEFAULT 1,
    max_database_users  INT NOT NULL DEFAULT 1,

    -- FTP limits
    max_ftp_accounts    INT NOT NULL DEFAULT 2,

    -- App access
    apps_enabled    TEXT[] NOT NULL DEFAULT '{}',        -- e.g. {'file-manager','db-manager','webmail','dns-manager'}

    -- Metadata
    is_default      BOOLEAN NOT NULL DEFAULT FALSE,     -- default plan for new accounts
    created_by      UUID REFERENCES users(id),
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
```

### users

All roles share one table. Parent-child for hierarchy.

```sql
CREATE TYPE user_role AS ENUM ('owner', 'reseller', 'account');
CREATE TYPE user_status AS ENUM ('active', 'suspended', 'deleted');

CREATE TABLE users (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    email           VARCHAR(255) NOT NULL UNIQUE,
    username        VARCHAR(100) NOT NULL UNIQUE,
    password_hash   VARCHAR(255) NOT NULL,
    role            user_role NOT NULL,
    parent_id       UUID REFERENCES users(id),          -- reseller→owner, account→reseller
    display_name    VARCHAR(255),
    status          user_status NOT NULL DEFAULT 'active',
    last_login_at   TIMESTAMPTZ,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX idx_users_parent ON users(parent_id);
CREATE INDEX idx_users_role ON users(role);
```

### accounts

Migration 000197 gives existing plans and accounts the kind `hosting`.
An account keeps its kind for life. Any assigned plan must have the same kind,
and its kind cannot change while an account references it. A static account
starts with runtime `static` and an empty runtime version.

```sql
CREATE TYPE account_status AS ENUM ('active', 'suspended', 'deleted');

CREATE TABLE accounts (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id         UUID NOT NULL REFERENCES users(id),         -- the account owner (role=account)
    reseller_id     UUID NOT NULL REFERENCES users(id),         -- managing reseller (or owner)
    plan_id         UUID REFERENCES plans(id),
    node_id         UUID REFERENCES nodes(id),
    kind            TEXT NOT NULL DEFAULT 'hosting' CHECK (kind IN ('hosting', 'static')),
    main_domain     VARCHAR(255),                               -- primary domain
    home_dir        VARCHAR(500),                                -- e.g. /home/username
    status          account_status NOT NULL DEFAULT 'active',
    suspension_reason TEXT NOT NULL DEFAULT '',                -- 'bandwidth' when the bandwidth enforcer suspended it

    -- Usage tracking (updated periodically from agent tenant_usage events)
    disk_used_mb    BIGINT NOT NULL DEFAULT 0,
    bandwidth_used_mb BIGINT NOT NULL DEFAULT 0,
    cpu_pct_5min    DOUBLE PRECISION NOT NULL DEFAULT 0,   -- 100% = one core
    concurrent_procs INT NOT NULL DEFAULT 0,
    error_count_5min INT NOT NULL DEFAULT 0,
    memory_used_mb  BIGINT NOT NULL DEFAULT 0,
    memory_limit_mb BIGINT NOT NULL DEFAULT 0,             -- 0 = no cgroup ceiling

    -- Override limits (NULL = use plan defaults)
    override_disk_space_mb      BIGINT,
    override_bandwidth_mb       BIGINT,
    override_max_domains        INT,
    override_max_subdomains     INT,
    override_max_email_accounts INT,
    override_max_databases      INT,

    had_static_site BOOLEAN NOT NULL DEFAULT FALSE,              -- a static site was switched once (000196); never cleared

    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX idx_accounts_user ON accounts(user_id);
CREATE INDEX idx_accounts_reseller ON accounts(reseller_id);
```

### Node placement

`nodes.node_type` defaults to `hosting`. A `hosting` or `static` node can host
only accounts of that kind. A `dns_only` node cannot host accounts or appear
in `users.allowed_node_ids`. Resellers can include both other types in one list.

Both endpoints of a running account migration must match the account kind.
Pending and running cPanel imports require a hosting node. Accounts and
in-flight migrations block any change of node type. Placement triggers take
share locks on the referenced rows so a concurrent conversion cannot leave
a conflicting assignment.

Rolling back 000197 requires that no static plans, accounts or nodes remain.
Static sites on hosting accounts predate the migration and can stay.

### node_ip_addresses

Dedicated addresses of a node, held by accounts on a plan with `dedicated_ip`
(000208). An account holds at most one address per family, always on its own
node: the foreign key on `(account_id, node_id)` is checked at commit, so a
node change that keeps an address fails.

```sql
ALTER TABLE accounts ADD CONSTRAINT accounts_id_node_id_key UNIQUE (id, node_id);

CREATE TABLE node_ip_addresses (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    node_id         UUID NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
    address         INET NOT NULL UNIQUE,                        -- host address only
    hostname        TEXT NOT NULL DEFAULT '',                    -- reverse DNS name; empty keeps mail on the node address
    account_id      UUID,                                        -- NULL = free
    last_account_id UUID,                                        -- previous holder, preferred when it asks again
    released_at     TIMESTAMPTZ,                                 -- set by trigger on release
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    FOREIGN KEY (account_id, node_id) REFERENCES accounts (id, node_id)
        ON DELETE SET NULL (account_id) DEFERRABLE INITIALLY DEFERRED
);
```

### domains

Domains owned by accounts.

```sql
CREATE TYPE domain_type AS ENUM ('main', 'addon', 'parked', 'subdomain');
CREATE TYPE domain_status AS ENUM ('active', 'suspended', 'pending_dns', 'deleted');

CREATE TABLE domains (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    account_id      UUID NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    name            VARCHAR(255) NOT NULL,                       -- e.g. "example.com"
    type            domain_type NOT NULL DEFAULT 'addon',
    document_root   VARCHAR(500),                                -- e.g. /home/user/public_html/addon
    status          domain_status NOT NULL DEFAULT 'active',
    ssl_enabled     BOOLEAN NOT NULL DEFAULT FALSE,
    ssl_expires_at  TIMESTAMPTZ,
    php_version     TEXT NOT NULL DEFAULT '',                    -- MultiPHP override; '' inherits accounts.runtime_version (000146)
    waf_mode        TEXT NOT NULL DEFAULT '',                    -- ModSecurity: ''/'off', 'on', 'detect' (000147)
    -- The main or addon domain whose site a parked domain shows (000196).
    -- Removing the domain, or giving the parked domain a folder of its own,
    -- clears it; the parked domain keeps its folder.
    alias_target_domain_id UUID REFERENCES domains(id) ON DELETE SET NULL,
    -- Ownership verification (000207). The domain's mail stays off while
    -- ownership_verified_at is NULL. Existing domains were set to 'legacy'.
    ownership_verified_at  TIMESTAMPTZ,
    ownership_verified_via TEXT
        CHECK (ownership_verified_via IN ('legacy','delegation','txt','parent','owner','import')),
    ownership_token        TEXT NOT NULL DEFAULT replace(gen_random_uuid()::text, '-', ''),
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT domains_alias_target_parked
        CHECK (alias_target_domain_id IS NULL OR (type = 'parked' AND alias_target_domain_id <> id)),
    CONSTRAINT domains_ownership_verified_pair
        CHECK ((ownership_verified_at IS NULL) = (ownership_verified_via IS NULL))
);

-- Soft-deleted rows do not hold the name (000045).
CREATE UNIQUE INDEX idx_domains_name_active ON domains(name) WHERE status <> 'deleted';
CREATE INDEX idx_domains_account ON domains(account_id);
CREATE INDEX idx_domains_alias_target ON domains(alias_target_domain_id)
    WHERE alias_target_domain_id IS NOT NULL;
CREATE INDEX idx_domains_ownership_unverified ON domains (created_at)
    WHERE ownership_verified_at IS NULL AND status <> 'deleted';
```

Migration 000196 filled in the target of existing parked domains when exactly
one live main or addon domain of the same account used the same folder,
compared after removing the account's home prefix and trailing slashes. Other
parked domains were left without a target. A cPanel import and an orphan
adoption link the parked domains they create by the same rule
(`models.ParkedTargets`), once the domains exist. Moving a main or addon
domain to another folder by hand unlinks the parked domains left on the old
one.

### static_sites

Domains with static hosting turned on (000196). Deleting the domain row
deletes it.

```sql
CREATE TABLE static_sites (
    domain_id              UUID PRIMARY KEY REFERENCES domains(id) ON DELETE CASCADE,
    canonical_name         VARCHAR(253) NOT NULL DEFAULT '',      -- static account's domain or one of its extra names
    spa_mode               TEXT NOT NULL DEFAULT 'auto',         -- 'auto', 'on', 'off'
    previous_document_root VARCHAR(500),                         -- root before the first deploy switched it; NULL until then
    active_release         UUID,                                 -- live version as last read from the node
    confirmed              BOOLEAN NOT NULL DEFAULT FALSE,       -- node confirmed the static vhost after the switch
    created_at             TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at             TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
```

The [site token selector](book/src/static-sites.md) lists domains in the
account with this row, excluding deleted domains. A null `active_release` still
allows the first deploy. Turning hosting off removes the row even when
the customer keeps older versions on disk.

Turning the feature on inserts the row under the account row lock. It is
refused while the domain has any `installed_apps` row without a subdomain,
whatever its status, until that install is uninstalled, or a WordPress
install: a `databases` row of the domain that no `installed_apps` row owns,
whose `wp-config.php` the node still has or which is younger than five
minutes, or a `wp-config.php` in the document root. An install checks for
this row under the same lock.

An install with its own database or none inserts its row as `installing` in
that transaction and asks the node only after it commits. When the node
refuses, the row and the database made for the install are removed. When the
answer does not show whether the node started the install (a time limit, a
lost connection, an unexplained error), the row stays `installing` without an
`agent_job_id` and keeps its database. The node gives an install at most 15
minutes, so such a row ends as `failed` after 16 minutes, in the status poll
or when it is uninstalled; before that, uninstall answers
`install_in_progress`. Uninstall then removes the files and the database.

An install on the account's shared database works differently: it asks the
node under the lock and inserts its row only after the node answers, and on
any error from the node, a clear refusal or not, it stores no row and the
shared database stays.

Turning the feature off deletes the row in one transaction that also puts
`previous_document_root` back, as stored, on the domain and on the parked
domains that follow it from the static folder, ends the domain's pending,
uploading and applying deploys as `failed` with `error_code`
`site_removed`, and makes its `active` deploy `kept`. Locks are taken in
this order: the `static_sites` row, the account row, domain rows, deploy
rows, the `static_activations` row.

The first version of a site switches it: one transaction stores the old root
in `previous_document_root` and the version in `active_release`, and moves
the domain and the parked domains that follow it to `sites/<domain>/current`.
`confirmed` is set only once the node serves the version. Without that within
a minute of the push, the roots go back and `active_release` is cleared in
one transaction. `previous_document_root` is cleared only when the node
accepted the restored roots and has no static vhost loaded for the domain and
those parked domains. So a row that is not confirmed and has a previous root is
a switch or an undoing that is not finished. One that stays unchanged for ten
minutes, with no applying deploy or unfinished activation on the domain, lost
its panel process or did not reach the node, and a runner finishes it once the
account is active. The runner takes it up in a transaction that locks the row,
requires it to be as it was listed and stores it again; the new `updated_at`
keeps other panels away and puts off the next try by ten minutes. Sending an
undoing again is no `domain.updated` for the customer's webhooks, nor is a
switch that a failed attempt of the deploy already sent. After a panel that
stopped or died it is one, also for an activation, as that panel may not have
told of every domain. On a confirmed site a new version only changes
`active_release`.

The switch also sets `accounts.had_static_site`. A version made over SFTP has
no deploy row, and after a turning off whose push was lost this mark is what
makes a full push of the account send its domains in the order for static
sites.

### static_site_removals

Folders `sites/<domain>` of removed domains that the node still has to delete
(000196). A domain is removed by its status, so its row stays and names the
account and the folder.

```sql
CREATE TABLE static_site_removals (
    domain_id       UUID PRIMARY KEY REFERENCES domains(id) ON DELETE CASCADE,
    attempts        INTEGER NOT NULL DEFAULT 0,
    next_attempt_at TIMESTAMPTZ NOT NULL,
    last_error      TEXT NOT NULL DEFAULT '',
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
```

The row is inserted in the transaction that removes the domain, and goes when
the node has deleted the folder or the folder is to stay. Whoever works on it
locks the account and queue rows together, skipping locked accounts, and
checks under both that the account
has not added the name again and that no other domain or subdomain of it uses
the folder. Both locks are held until the node can no longer be deleting.
Rows of a suspended account wait. A full restore, and a restore of paths that
overwrites, delete the account's rows first, so that what they bring back
stays.

### static_activations

The version a customer asked to make live (000196), at most one per site.
Turning the site off deletes it.

```sql
CREATE TABLE static_activations (
    domain_id     UUID PRIMARY KEY REFERENCES static_sites(domain_id) ON DELETE CASCADE,
    release_id    UUID NOT NULL,                                -- no foreign key: a version made over SFTP has no deploy
    holder        UUID NOT NULL,                                -- one per attempt; only it may write for the activation
    running_until TIMESTAMPTZ,                                  -- past it, whoever worked on it is gone; NULL once failed
    removing      BOOLEAN NOT NULL DEFAULT FALSE,               -- no activation: the last version is being removed from the node
    error_code    TEXT NOT NULL DEFAULT '',                     -- set exactly when running_until is NULL
    error_message TEXT NOT NULL DEFAULT '',
    error_line    INTEGER NOT NULL DEFAULT 0
);
```

Every write is made with the domain's `static_sites` row locked. Under that
lock an activation starts only while no deploy of the domain is applying or
still held by a runner, and while no other activation runs. A deploy finished
later waits: no deploy of a domain is claimed while its activation runs. So
one caller at a time changes what the node serves. An activation runs for 90
seconds, and for ten minutes from the moment it switches the roots of a site
without a live version. A panel that stops sets `running_until` to now, and a
runner goes on at once. The activation of a suspended account waits for the
account, like its deploys.

The node's link still names a version when the site was turned off and on again
or its first switch was undone, and the node deletes that version only with the
whole site. When it is the only one, the panel holds the site with a `removing`
row for up to a minute while the node removes it. The row goes away with the
answer; without an answer it stays for its time, and a runner then drops it.
`static_sites` keeps its row, so the site stays on.

Who deletes an account locks the `static_sites` rows of its domains before the
account row, in the order above.

The row is deleted in the transaction that records the version as live. When
the version does not go live, the row of a confirmed site is deleted, as the
site goes on with what it has, and that of any other site stays with the error
until the next activation; the list of versions shows it while no version is
live. An activation past its time belongs to a panel that died, and a runner
takes it up: for a confirmed site it reads the versions from the node and
deletes the row, and for any other it carries the activation out again. When a
deploy is applying or the domain is gone it only deletes the row.

### static_deploys

One upload of a static site version; `id` is also the release id on the node
(000196). Deleting the domain row deletes its deploys. The ticket is stored
only as its SHA-256.

```sql
CREATE TABLE static_deploys (
    id                UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    domain_id         UUID NOT NULL REFERENCES domains(id) ON DELETE CASCADE,
    account_id        UUID NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    state             TEXT NOT NULL DEFAULT 'pending',            -- pending, uploading, applying, active, failed, expired, kept, removed
    ticket_hash       BYTEA NOT NULL UNIQUE,                      -- 32 bytes
    ticket_expires_at TIMESTAMPTZ NOT NULL,                       -- uploads and finish until then
    status_expires_at TIMESTAMPTZ NOT NULL,                       -- reading the state until then
    staging_id        TEXT NOT NULL DEFAULT '',
    archive_sha256    BYTEA,
    total_bytes       BIGINT NOT NULL DEFAULT 0,
    received_bytes    BIGINT NOT NULL DEFAULT 0,
    files             INTEGER NOT NULL DEFAULT 0,
    bytes             BIGINT NOT NULL DEFAULT 0,
    skipped           INTEGER NOT NULL DEFAULT 0,
    notices           JSONB NOT NULL DEFAULT '[]',
    note              VARCHAR(200) NOT NULL DEFAULT '',
    source            TEXT NOT NULL,                              -- 'session' or 'api_token'
    created_by        UUID REFERENCES users(id) ON DELETE SET NULL,
    api_token_id      UUID,                                       -- no FK: a revoked token's row is gone
    error_code        TEXT NOT NULL DEFAULT '',
    error_message     TEXT NOT NULL DEFAULT '',
    error_line        INTEGER NOT NULL DEFAULT 0,
    finish_seq        BIGINT UNIQUE,                              -- from static_deploys_finish_seq when finish is accepted
    finished_at       TIMESTAMPTZ,
    attempts          INTEGER NOT NULL DEFAULT 0,                 -- attempts to apply it that got no usable answer
    next_attempt_at   TIMESTAMPTZ,
    last_error        TEXT NOT NULL DEFAULT '',                   -- why the last attempt failed; never shown to the customer
    claimed_by        TEXT NOT NULL DEFAULT '',                   -- runner lease
    claimed_at        TIMESTAMPTZ,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE SEQUENCE static_deploys_finish_seq;
CREATE INDEX idx_static_deploys_domain ON static_deploys(domain_id, created_at DESC);
CREATE INDEX idx_static_deploys_account ON static_deploys(account_id);
CREATE INDEX idx_static_deploys_applying ON static_deploys(domain_id, finish_seq) WHERE state = 'applying';
CREATE INDEX idx_static_deploys_unfinished ON static_deploys(ticket_expires_at) WHERE state IN ('pending', 'uploading');
```

Check constraints keep the states consistent: only a finished deploy
(`finish_seq` and `finished_at` set together) is applying, active, kept or
removed; pending, uploading and expired ones never finished; a failed one may
be either. `api_token_id` is set exactly for `api_token` deploys, and a lease
has both `claimed_by` and `claimed_at`.

A runner leases an applying deploy only when its retry is due, its account is
active, it is the first by `finish_seq` of its domain still applying, and no
other deploy of the domain is under a live lease. A lease lasts five minutes
from `claimed_at` for every runner. So one runner at a time holds a site, and
its deploys apply in the order of finish. Every write of a runner to a deploy,
and to the site on its behalf, is in a transaction that checks the lease; a
runner renews it each minute and gives it back when the deploy ends or the
panel stops.

A deploy ends `active` when the node made the version live and, for a first
one, serves it; the version before becomes `kept`, and kept ones the node no
longer has become `removed`. A refusal of the node ends it `failed` with the
node's code, message and line. An attempt without a usable answer adds one to
`attempts` and is repeated after 15, 30, 60, 120 and then every 300 seconds.
The reason of the last such attempt is kept in `last_error`, for the operator
only. One hour after `finished_at` the deploy ends `failed`, whatever the state
of its account: `node_unreachable` (whatever kept the version from going live,
also a full node), `account_suspended` or `site_removed`. After the first two
the runner reads the versions from the node once more; when this one is live on
a confirmed site, the deploy becomes `active` after all, with the files and
bytes the node lists and `skipped` 0. The other codes a
runner sets are `node_unsupported`, `vhost_not_confirmed`, `limit_exceeded`
(the archive is above a limit lowered since its upload; checked before the
first attempt only, as the node may have the version after it) and
`deploy_refused` (a refusal without a code). The runner also marks unfinished
deploys past `ticket_expires_at` as `expired`.

A version deleted through the panel keeps its deploy, as `removed`.

Finishing an upload locks the
domain's `static_sites` row before taking `finish_seq`, so the numbers commit
in order.

Opening a deploy locks the `static_sites` row, then the account row, and
counts the account's pending and uploading deploys whose
`ticket_expires_at` has not passed; the eleventh is refused. A ticket is
found by `id` and compared with `ticket_hash` in constant time. One slice
upload holds the deploy row (`FOR UPDATE NOWAIT`, so a second upload is
refused at once rather than queued) only while the node writes the slice,
which the panel has already read into memory. Under that lock it reads,
without locking them, the domain and its `static_sites` row; when either is
gone the deploy ends `failed` with `site_removed`, and with `upload_lost` when
the node lost its archive, in the same transaction. So no finish can start a
deploy between that answer and its end. `received_bytes` is what the node held
after the last slice; the state answer asks the node instead while the deploy
uploads. A pending or uploading deploy whose API token is
gone ends `failed` with `cancelled` when its ticket is next used; a
finished one is left to be applied.

### subdomains

Subdomains under account domains.

```sql
CREATE TABLE subdomains (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    domain_id       UUID NOT NULL REFERENCES domains(id) ON DELETE CASCADE,
    account_id      UUID NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    prefix          VARCHAR(100) NOT NULL,                       -- e.g. "blog" for blog.example.com
    document_root   VARCHAR(500),
    status          domain_status NOT NULL DEFAULT 'active',
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- Soft-deleted rows do not hold the prefix (000162).
CREATE UNIQUE INDEX idx_subdomains_domain_prefix_active
    ON subdomains(domain_id, prefix) WHERE status <> 'deleted';
CREATE INDEX idx_subdomains_domain ON subdomains(domain_id);
CREATE INDEX idx_subdomains_account ON subdomains(account_id);
```

### email_accounts

Email mailboxes under domains.

```sql
CREATE TYPE email_status AS ENUM ('active', 'suspended', 'deleted');

CREATE TABLE email_accounts (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    account_id      UUID NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    domain_id       UUID NOT NULL REFERENCES domains(id) ON DELETE CASCADE,
    local_part      VARCHAR(255) NOT NULL,                       -- e.g. "info" for info@example.com
    password_hash   VARCHAR(255) NOT NULL,
    quota_mb        INT NOT NULL DEFAULT 250,
    used_mb         INT NOT NULL DEFAULT 0,
    status          email_status NOT NULL DEFAULT 'active',
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- Soft-deleted rows do not hold the address (000162).
CREATE UNIQUE INDEX idx_email_accounts_domain_local_part_active
    ON email_accounts(domain_id, local_part) WHERE status <> 'deleted';
CREATE INDEX idx_email_accounts_account ON email_accounts(account_id);
CREATE INDEX idx_email_accounts_domain ON email_accounts(domain_id);
```

### email_forwarders

Email forwarding rules.

```sql
CREATE TABLE email_forwarders (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    account_id      UUID NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    domain_id       UUID NOT NULL REFERENCES domains(id) ON DELETE CASCADE,
    source          VARCHAR(255) NOT NULL,                       -- local part or "*" for catch-all
    destination     VARCHAR(255) NOT NULL,                       -- full email address
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    UNIQUE(domain_id, source, destination)
);

CREATE INDEX idx_email_forwarders_account ON email_forwarders(account_id);
CREATE INDEX idx_email_forwarders_domain ON email_forwarders(domain_id);
```

### app_connections

Storage/service credentials per account per app, encrypted at rest.

```sql
CREATE TABLE app_connections (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    account_id      UUID NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    app             VARCHAR(50) NOT NULL,                        -- file-manager, db-manager, etc.
    protocol        VARCHAR(50) NOT NULL,                        -- per-app allowlist, see app-contracts.md
    host            VARCHAR(255) NOT NULL,
    port            INT NOT NULL,
    username        VARCHAR(255),
    credentials_enc BYTEA,                                       -- AES-256-GCM encrypted password/token
    root_path       VARCHAR(500),
    extra_config    JSONB DEFAULT '{}',
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    UNIQUE(account_id, app)
);

CREATE INDEX idx_app_connections_account ON app_connections(account_id);
```

### app_registry

Which apps are enabled per account (overrides plan defaults).

```sql
CREATE TABLE app_registry (
    account_id      UUID NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    app             VARCHAR(50) NOT NULL,
    enabled         BOOLEAN NOT NULL DEFAULT TRUE,
    PRIMARY KEY (account_id, app)
);
```

### preferences

Per-user, per-app preferences (key-value).

```sql
CREATE TABLE preferences (
    user_id         UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    app             VARCHAR(50),                                 -- NULL = global preferences
    key             VARCHAR(100) NOT NULL,
    value           JSONB NOT NULL,
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    UNIQUE(user_id, app, key)
);

CREATE INDEX idx_preferences_user ON preferences(user_id);
```

### api_tokens

Long-lived API tokens for programmatic access and app integration. Scope
names and the route each scope reaches are in the mdBook security chapter
(`docs/book/src/security.md`, "API tokens").

```sql
CREATE TABLE api_tokens (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id         UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name            VARCHAR(100) NOT NULL,
    token_hash      VARCHAR(255) NOT NULL UNIQUE,
    scopes          TEXT[] NOT NULL DEFAULT '{}',                 -- e.g. {'dns:read','db:write'}
    last_used_at    TIMESTAMPTZ,
    expires_at      TIMESTAMPTZ,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX idx_api_tokens_user ON api_tokens(user_id);
CREATE INDEX idx_api_tokens_hash ON api_tokens(token_hash);
```

## Updated API Routes

```
/api/
├── auth/
│   ├── POST /login
│   ├── POST /logout
│   ├── POST /refresh
│   └── CRUD /api-tokens
│
├── admin/                              (owner only)
│   ├── CRUD /plans                     plans management
│   ├── CRUD /resellers                 reseller management
│   ├── GET  /accounts                  all accounts
│   └── GET  /stats                     global usage stats
│
├── reseller/                           (reseller + owner)
│   ├── CRUD /accounts                  account management
│   ├── PUT  /accounts/:id/plan         assign plan
│   ├── PUT  /accounts/:id/limits       override plan limits
│   ├── PUT  /accounts/:id/apps         enable/disable apps
│   └── PUT  /accounts/:id/connections  set app credentials
│
├── account/                            (account user — self-service)
│   ├── GET/PUT  /profile
│   ├── GET      /usage                 disk/bandwidth usage vs limits
│   ├── CRUD     /domains               domain management
│   ├── CRUD     /domains/:id/subdomains
│   ├── CRUD     /domains/:id/email-accounts
│   ├── CRUD     /domains/:id/email-forwarders
│   ├── GET      /email-accounts        mailboxes on all live domains
│   ├── GET      /email-accounts/:id    one mailbox
│   ├── PATCH    /email-accounts/:id/quota  change the mailbox quota
│   ├── PATCH    /email-accounts/:id/suspension  suspend login, incoming or outgoing mail
│   ├── GET      /email-forwarders      forwarders on all live domains
│   ├── PATCH    /email-forwarders/:id  change source or destination
│   ├── GET      /domains/:id/mail-client-settings  IMAP/SMTP settings
│   ├── GET      /apps                  list enabled apps
│   ├── GET      /apps/:app/session     bootstrap token for app
│   └── GET/PUT  /preferences/:app
│
└── GET /health
```

Standalone app endpoints are not nested under the core `/api` router. Core
returns a bootstrap token from `GET /api/account/apps/:app/session`; the browser
then submits that token to the selected app's `POST /` launch endpoint.

## Frontend Pages by Role

### Server Owner
```
/dashboard              Global stats (total accounts, disk usage, bandwidth)
/plans                  Plan CRUD — create/edit/delete resource plans
/plans/:id              Plan detail with assigned accounts
/resellers              Reseller list with usage summaries
/resellers/:id          Reseller detail, their accounts
/accounts               All accounts across all resellers
/accounts/:id           Account detail (domains, email, apps, usage)
/settings               Server-wide settings
```

### Reseller
```
/dashboard              Reseller stats (their accounts, usage)
/accounts               Their accounts
/accounts/new           Create account (assign plan)
/accounts/:id           Account detail
/accounts/:id/domains   Domain management
/accounts/:id/email     Email management
/accounts/:id/apps      App access + connection config
```

### Account Owner
```
/dashboard              Account overview (usage, domains, email count)
/domains                Domain list + add/remove
/domains/:id            Domain detail (subdomains, email, DNS)
/email                  Email accounts + forwarders
/apps/file-manager      Lazy-loaded file manager
/apps/db-manager        Lazy-loaded database manager
/apps/dns-manager       Lazy-loaded DNS manager
/apps/webmail           Lazy-loaded webmail
/profile                Profile settings
```
