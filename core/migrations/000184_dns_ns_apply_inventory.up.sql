-- Running apply jobs predate inventory snapshots. Preserve their cursor
-- while retaining the current inventory for the rest of their pass.
INSERT INTO dns_ns_apply_zones (job_id, zone_id)
SELECT j.id, z.id
FROM dns_ns_apply_jobs j CROSS JOIN dns_zones z
WHERE j.phase = 'apply'
ON CONFLICT DO NOTHING;

-- Older runners recorded recovery before delivery. Pending zones may
-- therefore need a replay even when this flag was already set.
UPDATE dns_ns_apply_zones SET repushed = false
WHERE job_id IN (SELECT id FROM dns_ns_apply_jobs WHERE phase = 'verify');
