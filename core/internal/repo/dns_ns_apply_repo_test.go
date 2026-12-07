package repo_test

import (
	"database/sql"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

var nsApplyTestNames = []string{"ns1.apply.test.", "ns2.apply.test."}

// nsApplySetting stores a fleet-shaped setting at revision under a key of
// the test's own and returns the key.
func nsApplySetting(t *testing.T, db *sql.DB, revision int64) string {
	t.Helper()
	key := "test.nsapply." + uuid.NewString()
	raw, err := json.Marshal(map[string]any{"version": 1, "revision": revision, "entries": []any{}})
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO system_settings (key, value) VALUES ($1, $2)`, key, string(raw))
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM system_settings WHERE key = $1`, key) })
	return key
}

// clearNSApplyJobs leaves the job table empty for the test and afterwards.
func clearNSApplyJobs(t *testing.T, db *sql.DB) {
	t.Helper()
	_, err := db.Exec(`DELETE FROM dns_ns_apply_jobs`)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM dns_ns_apply_jobs`) })
}

func seedNSApplyZone(t *testing.T, db *sql.DB) *models.DnsZone {
	t.Helper()
	accountID, cleanup := seedDomainRepoAccount(t, db)
	t.Cleanup(cleanup)
	domain := &models.Domain{AccountID: accountID, Name: "nsapply-" + uuid.NewString()[:8] + ".test",
		Type: models.DomainTypeAddon, DocumentRoot: "public_html", Status: models.DomainStatusActive}
	require.NoError(t, repo.NewDomainRepo(db).Create(t.Context(), domain))
	zone, err := repo.NewDnsZoneRepo(db).CreateWithApexNS(t.Context(), &models.DnsZone{
		DomainID: domain.ID, Status: models.DnsZoneStatusActive, AdminEmail: "admin." + domain.Name + ".",
		Serial: 1, Refresh: 3600, Retry: 900, Expire: 1209600, MinimumTTL: 300,
	}, []string{"old.apply.test."})
	require.NoError(t, err)
	return zone
}

func TestNSApplyCreateGuards(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	clearNSApplyJobs(t, db)
	jobs := repo.NewDnsNSApplyRepo(db)
	key := nsApplySetting(t, db, 4)

	_, err := jobs.Create(t.Context(), key, 3, nsApplyTestNames)
	require.ErrorIs(t, err, repo.ErrNSApplyRevisionChanged)

	job, err := jobs.Create(t.Context(), key, 4, nsApplyTestNames)
	require.NoError(t, err)
	require.Equal(t, models.NSApplyPhaseApply, job.Phase)
	require.Equal(t, int64(4), job.SettingsRevision)
	require.Equal(t, nsApplyTestNames, []string(job.Nameservers))

	_, err = jobs.Create(t.Context(), key, 4, nsApplyTestNames)
	require.ErrorIs(t, err, repo.ErrNSApplyRunning)

	canceled, err := jobs.Cancel(t.Context())
	require.NoError(t, err)
	require.Equal(t, job.ID, canceled.ID)
	require.Equal(t, models.NSApplyPhaseCanceled, canceled.Phase)
	_, err = jobs.Cancel(t.Context())
	require.ErrorIs(t, err, repo.ErrNSApplyNotRunning)

	next, err := jobs.Create(t.Context(), key, 4, nsApplyTestNames)
	require.NoError(t, err)
	latest, err := jobs.Latest(t.Context())
	require.NoError(t, err)
	require.Equal(t, next.ID, latest.ID)
}

func TestNSApplyClaimHonorsLease(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	clearNSApplyJobs(t, db)
	jobs := repo.NewDnsNSApplyRepo(db)
	job, err := jobs.Create(t.Context(), nsApplySetting(t, db, 1), 1, nsApplyTestNames)
	require.NoError(t, err)

	a, err := jobs.ClaimNext(t.Context(), "runner-a", time.Minute)
	require.NoError(t, err)
	require.Equal(t, job.ID, a.ID)
	b, err := jobs.ClaimNext(t.Context(), "runner-b", time.Minute)
	require.NoError(t, err)
	require.Nil(t, b, "a live lease is passed over")

	_, err = db.Exec(`UPDATE dns_ns_apply_jobs SET claimed_at = NOW() - interval '2 minutes' WHERE id = $1`, job.ID)
	require.NoError(t, err)
	b, err = jobs.ClaimNext(t.Context(), "runner-b", time.Minute)
	require.NoError(t, err)
	require.Equal(t, job.ID, b.ID)
	require.ErrorIs(t, jobs.RefreshLease(t.Context(), job.ID, "runner-a"), repo.ErrJobNotRunning)
	require.NoError(t, jobs.RefreshLease(t.Context(), job.ID, "runner-b"))
}

func TestNSApplyZoneWriteStopsAfterCancel(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	clearNSApplyJobs(t, db)
	jobs := repo.NewDnsNSApplyRepo(db)
	zone := seedNSApplyZone(t, db)
	_, err := jobs.Create(t.Context(), nsApplySetting(t, db, 1), 1, nsApplyTestNames)
	require.NoError(t, err)
	job, err := jobs.ClaimNext(t.Context(), "runner", time.Minute)
	require.NoError(t, err)
	_, err = jobs.Cancel(t.Context())
	require.NoError(t, err)

	_, err = jobs.ApplyZone(t.Context(), job, "runner", zone.ID)
	require.ErrorIs(t, err, repo.ErrJobNotRunning)
	after, err := repo.NewDnsZoneRepo(db).FindByID(t.Context(), zone.ID)
	require.NoError(t, err)
	require.Equal(t, []string{"old.apply.test."}, []string(after.Nameservers), "the zone write rolls back with the job write")
	require.Equal(t, zone.Serial, after.Serial)
}

func TestNSApplyPendingZonesAreCapped(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	clearNSApplyJobs(t, db)
	jobs := repo.NewDnsNSApplyRepo(db)
	job, err := jobs.Create(t.Context(), nsApplySetting(t, db, 1), 1, nsApplyTestNames)
	require.NoError(t, err)
	for range 3 {
		zone := seedNSApplyZone(t, db)
		_, err := db.Exec(`INSERT INTO dns_ns_apply_zones (job_id, zone_id, served) VALUES ($1, $2, 'served something else')`, job.ID, zone.ID)
		require.NoError(t, err)
	}
	unchecked := seedNSApplyZone(t, db)
	_, err = db.Exec(`INSERT INTO dns_ns_apply_zones (job_id, zone_id) VALUES ($1, $2)`, job.ID, unchecked.ID)
	require.NoError(t, err)

	zones, total, err := jobs.PendingZones(t.Context(), job.ID, 2)
	require.NoError(t, err)
	require.Len(t, zones, 2)
	require.Equal(t, 3, total, "unchecked zones are not listed")
	require.Equal(t, "served something else", zones[0].Served)
}
