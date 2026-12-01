-- agent_cert_issued_at records the wall-clock time at which the
-- currently-stored agent_cert_fingerprint was issued. Bootstrap and
-- RenewCert both set it on the same row write that mutates the
-- fingerprint and not-after.
--
-- This column replaces an earlier "compute issuance from not_after
-- minus a fixed validity constant" approximation that broke whenever
-- the validity constant differed from the cert's actual lifetime.
-- The rate-limit check (no more than one renewal per
-- MinRenewalInterval) reads this directly, so a non-1y validity or
-- an externally-issued cert no longer produces nonsense issuance
-- timestamps.
ALTER TABLE nodes
    ADD COLUMN agent_cert_issued_at TIMESTAMPTZ;

-- Backfill existing rows: for nodes that already bootstrapped, the
-- bootstrap timestamp is the only sound lower bound we have. New
-- renewals will overwrite this on the next RenewCert.
UPDATE nodes
   SET agent_cert_issued_at = bootstrapped_at
 WHERE bootstrapped_at IS NOT NULL
   AND agent_cert_issued_at IS NULL;
