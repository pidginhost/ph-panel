-- One admin-started pass that rewrites every zone's apex NS to a fleet
-- nameserver revision, then checks what each zone's node serves. The
-- partial unique index allows one unfinished job at a time.
CREATE TABLE dns_ns_apply_jobs (
    id                uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    settings_revision bigint      NOT NULL,
    nameservers       text[]      NOT NULL,
    phase             text        NOT NULL DEFAULT 'apply'
        CHECK (phase IN ('apply', 'verify', 'done', 'canceled')),
    cursor            uuid,
    changed           integer     NOT NULL DEFAULT 0,
    unchanged         integer     NOT NULL DEFAULT 0,
    failed            integer     NOT NULL DEFAULT 0,
    verified          integer     NOT NULL DEFAULT 0,
    pending           integer     NOT NULL DEFAULT 0,
    last_error        text        NOT NULL DEFAULT '',
    claimed_by        text        NOT NULL DEFAULT '',
    claimed_at        timestamptz,
    created_at        timestamptz NOT NULL DEFAULT NOW(),
    updated_at        timestamptz NOT NULL DEFAULT NOW()
);

CREATE UNIQUE INDEX dns_ns_apply_jobs_one_running
    ON dns_ns_apply_jobs ((true)) WHERE phase IN ('apply', 'verify');

-- Zones a job has not yet seen served correctly. served is what the last
-- check found, '' before the first check.
CREATE TABLE dns_ns_apply_zones (
    job_id   uuid    NOT NULL REFERENCES dns_ns_apply_jobs(id) ON DELETE CASCADE,
    zone_id  uuid    NOT NULL REFERENCES dns_zones(id) ON DELETE CASCADE,
    served   text    NOT NULL DEFAULT '',
    repushed boolean NOT NULL DEFAULT false,
    PRIMARY KEY (job_id, zone_id)
);
