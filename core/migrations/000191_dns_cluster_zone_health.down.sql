DROP TRIGGER IF EXISTS node_dns_identity_state_changed ON node_dns_identity;
DROP FUNCTION IF EXISTS node_dns_identity_state_changed();
ALTER TABLE node_dns_identity DROP COLUMN IF EXISTS state_changed_at;
DROP TRIGGER IF EXISTS dns_cluster_problem_since ON dns_cluster_node_state;
DROP FUNCTION IF EXISTS dns_cluster_problem_since();
ALTER TABLE dns_cluster_node_state DROP COLUMN IF EXISTS problem_since;
DROP TABLE IF EXISTS dns_cluster_health_poll;
DROP TABLE IF EXISTS dns_cluster_zone_health;
