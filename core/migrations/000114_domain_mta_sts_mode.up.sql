-- MTA-STS (RFC 8461) policy mode per domain. Default 'testing' rolls
-- the policy out to every mail domain in report-only mode: senders
-- report TLS failures (via TLS-RPT) but still deliver, so a missing or
-- misconfigured policy host cannot bounce mail. The agent serves the
-- mta-sts.<domain> policy host automatically, so deploy the agent
-- release before (or with) the panel. Operators raise a domain to
-- 'enforce' after validating the served policy and MX TLS, or set
-- 'none' to opt out entirely.
ALTER TABLE domains
    ADD COLUMN mta_sts_mode TEXT NOT NULL DEFAULT 'testing'
    CHECK (mta_sts_mode IN ('none', 'testing', 'enforce'));
