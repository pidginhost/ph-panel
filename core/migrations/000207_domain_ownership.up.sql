-- Mail for a domain turns on once the account proves it owns the domain:
-- through its delegation to the fleet nameservers, a TXT record holding
-- ownership_token, a verified parent domain of the same account, an owner
-- import or an owner override. Until then the node gets the domain without
-- local delivery, forwarders, sender rights or DKIM.
ALTER TABLE domains
    ADD COLUMN ownership_verified_at TIMESTAMPTZ,
    ADD COLUMN ownership_verified_via TEXT
        CHECK (ownership_verified_via IN ('legacy', 'delegation', 'txt', 'parent', 'owner', 'import')),
    ADD COLUMN ownership_token TEXT NOT NULL DEFAULT replace(gen_random_uuid()::text, '-', ''),
    ADD CONSTRAINT domains_ownership_verified_pair
        CHECK ((ownership_verified_at IS NULL) = (ownership_verified_via IS NULL));

-- Domains that already exist keep their mail.
UPDATE domains
   SET ownership_verified_at = NOW(), ownership_verified_via = 'legacy'
 WHERE status <> 'deleted';

-- The sweep reads the unverified live domains.
CREATE INDEX idx_domains_ownership_unverified ON domains (created_at)
    WHERE ownership_verified_at IS NULL AND status <> 'deleted';
