package core

import "testing"

func TestNSApplyInventoryMigrationKeepsUnfinishedJobs(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	tx := beginMigrationTestTx(t)
	mustMigrationExec(t, tx, `
		CREATE TEMP TABLE dns_ns_apply_jobs (id integer PRIMARY KEY, phase text, cursor integer);
		CREATE TEMP TABLE dns_zones (id integer PRIMARY KEY);
		CREATE TEMP TABLE dns_ns_apply_zones (
			job_id integer, zone_id integer, served text DEFAULT '', repushed boolean DEFAULT false,
			PRIMARY KEY (job_id, zone_id));
		INSERT INTO dns_ns_apply_jobs VALUES (1, 'apply', 10), (2, 'verify', NULL), (3, 'done', NULL);
		INSERT INTO dns_zones VALUES (10), (20);
		INSERT INTO dns_ns_apply_zones VALUES (2, 20, 'stale', true);`)
	for range 2 {
		runEmbeddedMigration(t, tx, "migrations/000184_dns_ns_apply_inventory.up.sql")
	}
	assertMigrationCount(t, tx, `SELECT count(*) FROM dns_ns_apply_zones WHERE job_id = 1`, 2)
	assertMigrationCount(t, tx, `SELECT count(*) FROM dns_ns_apply_jobs WHERE id = 1 AND cursor = 10`, 1)
	assertMigrationCount(t, tx, `SELECT count(*) FROM dns_ns_apply_zones WHERE job_id = 2 AND zone_id = 20 AND served = 'stale' AND NOT repushed`, 1)
	assertMigrationCount(t, tx, `SELECT count(*) FROM dns_ns_apply_zones`, 3)
}
