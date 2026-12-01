-- Enforce uniqueness of DNS records by identity. The default-record hooks
-- (domain-create, account-update reconcile, node move) seed the same apex/www
-- A and NS rows and run in goroutines, so a plain insert accumulated duplicate
-- identical rows. Those duplicates broke the agent's knot record sync —
-- `knotc zone-set` rejects an exact duplicate ("such record already exists in
-- zone") and aborts the whole zone transaction every reconcile.

-- Identity is (zone_id, type, name, content, priority): that is what maps to a
-- distinct DNS RDATA on the agent (priority is part of MX/SRV RDATA, folded in
-- by the knot provisioner). ttl/comment are NOT identity. Round-robin records
-- (same name+type, different content) stay distinct.

-- Take a write lock so a concurrent insert can't slip a duplicate in between
-- the dedupe DELETE and the unique-index build (online-migration safety).
LOCK TABLE dns_records IN SHARE ROW EXCLUSIVE MODE;

-- 1) Collapse existing duplicate rows, keeping one (lowest ctid) per identity.
DELETE FROM dns_records a
USING dns_records b
WHERE a.ctid > b.ctid
  AND a.zone_id  = b.zone_id
  AND a.type     = b.type
  AND a.name     = b.name
  AND a.content  = b.content
  AND a.priority = b.priority;

-- 2) Prevent future duplicates.
CREATE UNIQUE INDEX IF NOT EXISTS idx_dns_records_identity
    ON dns_records (zone_id, type, name, content, priority);
