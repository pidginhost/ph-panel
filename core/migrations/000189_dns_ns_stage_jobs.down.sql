DROP TRIGGER IF EXISTS dns_zone_wake_ns_stage_phase ON dns_ns_stage_jobs;
DROP TRIGGER IF EXISTS dns_zone_wake_ns_stage_inserted ON dns_ns_stage_jobs;
DROP TRIGGER IF EXISTS dns_cluster_ns_stage_phase ON dns_ns_stage_jobs;
DROP TRIGGER IF EXISTS dns_cluster_ns_stage_inserted ON dns_ns_stage_jobs;
DROP TABLE IF EXISTS dns_ns_stage_jobs;
