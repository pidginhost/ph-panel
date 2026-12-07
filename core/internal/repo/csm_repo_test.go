package repo_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func TestCSMRepo_SecretsRoundTripEncrypted(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	nodeID, cleanup := createTestNode(t, db)
	t.Cleanup(cleanup)

	r := repo.NewCSMRepo(db, testKeyring())
	secrets := &models.CSMAgentSecrets{
		NodeID:      nodeID,
		WebhookHMAC: "webhook-secret",
		VerdictHMAC: "verdict-secret",
	}
	require.NoError(t, r.UpsertAgentSecrets(t.Context(), secrets))

	var webhookRaw, verdictRaw string
	require.NoError(t, db.QueryRow(`SELECT webhook_hmac_enc::text, verdict_hmac_enc::text
		FROM csm_agent_secrets WHERE node_id = $1`, nodeID).Scan(&webhookRaw, &verdictRaw))
	assert.NotContains(t, webhookRaw, "webhook-secret")
	assert.NotContains(t, verdictRaw, "verdict-secret")

	got, err := r.FindAgentSecrets(t.Context(), nodeID)
	require.NoError(t, err)
	assert.Equal(t, secrets.WebhookHMAC, got.WebhookHMAC)
	assert.Equal(t, secrets.VerdictHMAC, got.VerdictHMAC)
}

func TestCSMRepo_EnsureAgentSecretsIsStable(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	nodeID, cleanup := createTestNode(t, db)
	t.Cleanup(cleanup)

	r := repo.NewCSMRepo(db, testKeyring())
	first, err := r.EnsureAgentSecrets(t.Context(), nodeID)
	require.NoError(t, err)
	second, err := r.EnsureAgentSecrets(t.Context(), nodeID)
	require.NoError(t, err)

	assert.Equal(t, first.WebhookHMAC, second.WebhookHMAC)
	assert.Equal(t, first.VerdictHMAC, second.VerdictHMAC)
}

func TestCSMRepo_UpsertFindingDedupesRemoteID(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	nodeID, cleanup := createTestNode(t, db)
	t.Cleanup(cleanup)

	r := repo.NewCSMRepo(db, testKeyring())
	f := &models.CSMFinding{
		NodeID:          nodeID,
		RemoteFindingID: "finding-1",
		Hostname:        "node1.example.com",
		Check:           "waf_rules",
		Severity:        2,
		Message:         "WAF disabled",
		Payload:         json.RawMessage(`{"check":"waf_rules"}`),
		OccurredAt:      time.Now().UTC(),
	}
	inserted, err := r.UpsertFinding(t.Context(), f)
	require.NoError(t, err)
	assert.True(t, inserted)
	assert.Equal(t, 1, f.Occurrences)

	f.Message = "WAF still disabled"
	inserted, err = r.UpsertFinding(t.Context(), f)
	require.NoError(t, err)
	assert.False(t, inserted)
	assert.Equal(t, 2, f.Occurrences)
}

// A repeat of a known finding refreshes it in place: one row, a higher
// count, a later last_seen_at, and the attribution of the newest sighting.
func TestCSMRepo_UpsertFindingCountsRepeatsAndKeepsAttribution(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	nodeID, cleanup := createTestNode(t, db)
	t.Cleanup(cleanup)
	accountID, _, cleanupAccount := seedCSMAccount(t, db, nodeID)
	t.Cleanup(cleanupAccount)

	r := repo.NewCSMRepo(db, testKeyring())
	first := &models.CSMFinding{
		NodeID: nodeID, RemoteFindingID: "identity-1", Check: "ssh_bruteforce", Severity: 1,
		Attacker: "203.0.113.7", Payload: json.RawMessage(`{}`), OccurredAt: time.Now().UTC(),
	}
	inserted, err := r.UpsertFinding(t.Context(), first)
	require.NoError(t, err)
	require.True(t, inserted)
	assert.Nil(t, first.AccountID)

	repeat := &models.CSMFinding{
		NodeID: nodeID, RemoteFindingID: "identity-1", Check: "ssh_bruteforce", Severity: 2,
		Attacker: "203.0.113.7", AccountID: &accountID, Payload: json.RawMessage(`{}`),
		OccurredAt: time.Now().UTC().Add(time.Hour),
	}
	inserted, err = r.UpsertFinding(t.Context(), repeat)
	require.NoError(t, err)
	assert.False(t, inserted)
	assert.Equal(t, first.ID, repeat.ID)
	assert.Equal(t, 2, repeat.Occurrences)
	assert.False(t, repeat.LastSeenAt.Before(first.LastSeenAt))

	var (
		rows     int
		attacker string
		account  uuid.UUID
		severity int
	)
	require.NoError(t, db.QueryRow(`SELECT count(*), max(attacker), max(account_id::text)::uuid, max(severity)
		FROM csm_findings WHERE node_id = $1`, nodeID).Scan(&rows, &attacker, &account, &severity))
	assert.Equal(t, 1, rows)
	assert.Equal(t, "203.0.113.7", attacker)
	assert.Equal(t, accountID, account)
	assert.Equal(t, 2, severity)
}

// Attribution only ever lands on an account of the reporting node: a
// username first (tenant_id, then cp_user), then a domain or subdomain.
func TestCSMRepo_ResolveFindingAccount(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	nodeID, cleanup := createTestNode(t, db)
	t.Cleanup(cleanup)
	otherNodeID, cleanupOther := createTestNode(t, db)
	t.Cleanup(cleanupOther)
	accountID, username, cleanupAccount := seedCSMAccount(t, db, nodeID)
	t.Cleanup(cleanupAccount)
	secondID, secondName, cleanupSecond := seedCSMAccount(t, db, nodeID)
	t.Cleanup(cleanupSecond)
	foreignID, foreignName, cleanupForeign := seedCSMAccount(t, db, otherNodeID)
	t.Cleanup(cleanupForeign)

	suffix := uuid.NewString()[:8]
	domain := "csm-" + suffix + ".test"
	var domainID uuid.UUID
	require.NoError(t, db.QueryRow(`INSERT INTO domains (account_id, name, type) VALUES ($1, $2, 'addon') RETURNING id`,
		secondID, domain).Scan(&domainID))
	_, err := db.Exec(`INSERT INTO subdomains (domain_id, account_id, prefix) VALUES ($1, $2, 'shop')`, domainID, secondID)
	require.NoError(t, err)
	foreignDomain := "csm-foreign-" + suffix + ".test"
	_, err = db.Exec(`INSERT INTO domains (account_id, name, type) VALUES ($1, $2, 'addon')`, foreignID, foreignDomain)
	require.NoError(t, err)

	r := repo.NewCSMRepo(db, testKeyring())
	for _, c := range []struct {
		name      string
		usernames []string
		domain    string
		want      *uuid.UUID
	}{
		{"tenant username", []string{username}, "", &accountID},
		{"tenant username beats domain", []string{username}, domain, &accountID},
		{"first username wins", []string{secondName, username}, "", &secondID},
		{"unknown tenant falls back to cp_user", []string{"nobody-" + suffix, username}, "", &accountID},
		{"domain", nil, domain, &secondID},
		{"subdomain row", nil, "shop." + domain, &secondID},
		{"username on another node", []string{foreignName}, "", nil},
		{"domain on another node", nil, foreignDomain, nil},
		{"nothing to go on", nil, "", nil},
	} {
		got, err := r.ResolveFindingAccount(t.Context(), nodeID, c.usernames, c.domain)
		require.NoError(t, err, c.name)
		assert.Equal(t, c.want, got, c.name)
	}

	// A deleted account is no longer anyone's tenant.
	_, err = db.Exec(`UPDATE accounts SET status = 'deleted' WHERE id = $1`, accountID)
	require.NoError(t, err)
	got, err := r.ResolveFindingAccount(t.Context(), nodeID, []string{username}, "")
	require.NoError(t, err)
	assert.Nil(t, got)
}

func TestCSMRepo_UpsertFindingRechecksAccountOwnership(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	t.Cleanup(func() { assert.NoError(t, db.Close()) })
	nodeID, cleanup := createTestNode(t, db)
	t.Cleanup(cleanup)
	otherNodeID, cleanupOther := createTestNode(t, db)
	t.Cleanup(cleanupOther)
	accountID, username, cleanupAccount := seedCSMAccount(t, db, nodeID)
	t.Cleanup(cleanupAccount)
	r := repo.NewCSMRepo(db, testKeyring())
	for _, state := range []struct {
		name   string
		nodeID uuid.UUID
		status string
	}{
		{"moved", otherNodeID, "active"},
		{"deleted", nodeID, "deleted"},
	} {
		t.Run(state.name, func(t *testing.T) {
			_, err := db.Exec(`UPDATE accounts SET node_id = $2, status = 'active' WHERE id = $1`, accountID, nodeID)
			require.NoError(t, err)
			resolved, err := r.ResolveFindingAccount(t.Context(), nodeID, []string{username}, "")
			require.NoError(t, err)
			require.Equal(t, &accountID, resolved)

			// The account can move or be deleted between the handler's
			// lookup and its write. Neither a new nor a repeated report
			// may persist that stale attribution or notify the account.
			f := &models.CSMFinding{NodeID: nodeID, RemoteFindingID: state.name, Check: "webshell", Severity: 2, AccountID: resolved}
			_, err = r.UpsertFinding(t.Context(), f)
			require.NoError(t, err)
			require.Equal(t, resolved, f.AccountID)
			_, err = db.Exec(`UPDATE accounts SET node_id = $2, status = $3 WHERE id = $1`, accountID, state.nodeID, state.status)
			require.NoError(t, err)
			for _, remoteID := range []string{state.name, state.name + "-new"} {
				f.RemoteFindingID, f.AccountID = remoteID, resolved
				_, err = r.UpsertFinding(t.Context(), f)
				require.NoError(t, err)
				assert.Nil(t, f.AccountID, "the handler must not notify a stale account")
				var stored uuid.NullUUID
				require.NoError(t, db.QueryRow(`SELECT account_id FROM csm_findings WHERE id = $1`, f.ID).Scan(&stored))
				assert.False(t, stored.Valid, "stale ownership must not be stored")
			}
		})
	}
}

func TestCSMRepo_UpsertFindingWaitsForAccountMove(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	t.Cleanup(func() { assert.NoError(t, db.Close()) })
	nodeID, cleanup := createTestNode(t, db)
	t.Cleanup(cleanup)
	otherNodeID, cleanupOther := createTestNode(t, db)
	t.Cleanup(cleanupOther)
	accountID, _, cleanupAccount := seedCSMAccount(t, db, nodeID)
	t.Cleanup(cleanupAccount)

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer tx.Rollback() //nolint:errcheck
	_, err = tx.ExecContext(ctx, `UPDATE accounts SET node_id = $2 WHERE id = $1`, accountID, otherNodeID)
	require.NoError(t, err)
	var pid int
	require.NoError(t, tx.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&pid))
	f := &models.CSMFinding{NodeID: nodeID, RemoteFindingID: "moving", Check: "webshell", AccountID: &accountID}
	done := make(chan error, 1)
	go func() {
		_, err := repo.NewCSMRepo(db, testKeyring()).UpsertFinding(ctx, f)
		done <- err
	}()
	require.Eventually(t, func() bool {
		var blocked bool
		err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid)))`, pid).Scan(&blocked)
		return err == nil && blocked
	}, 5*time.Second, 10*time.Millisecond)
	require.NoError(t, tx.Commit())
	require.NoError(t, <-done)
	assert.Nil(t, f.AccountID, "a move committed during persistence must invalidate attribution")
}

// The alert rule reads high and critical findings seen since a cutoff,
// with the node and account names an operator reads them by.
func TestCSMRepo_ActiveFindings(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	nodeID, cleanup := createTestNode(t, db)
	t.Cleanup(cleanup)
	accountID, username, cleanupAccount := seedCSMAccount(t, db, nodeID)
	t.Cleanup(cleanupAccount)

	r := repo.NewCSMRepo(db, testKeyring())
	insert := func(id string, severity int, account *uuid.UUID) {
		t.Helper()
		_, err := r.UpsertFinding(t.Context(), &models.CSMFinding{
			NodeID: nodeID, RemoteFindingID: id, Check: "check-" + id, Severity: severity,
			Attacker: "203.0.113.9", AccountID: account, Payload: json.RawMessage(`{}`), OccurredAt: time.Now().UTC(),
		})
		require.NoError(t, err)
	}
	insert("critical", 2, &accountID)
	insert("high", 1, nil)
	insert("warning", 0, nil)
	insert("stale", 2, nil)
	_, err := db.Exec(`UPDATE csm_findings SET last_seen_at = NOW() - INTERVAL '3 hours'
		WHERE node_id = $1 AND remote_finding_id = 'stale'`, nodeID)
	require.NoError(t, err)

	rows, err := r.ActiveFindings(t.Context(), time.Now().Add(-time.Hour), 1)
	require.NoError(t, err)
	got := map[string]models.CSMFindingView{}
	for _, row := range rows {
		if row.NodeID == nodeID {
			got[row.RemoteFindingID] = row
		}
	}
	require.Len(t, got, 2, "high and critical inside the window only")
	crit := got["critical"]
	assert.Equal(t, "health-test-host", crit.NodeHostname)
	assert.Equal(t, &accountID, crit.AccountID)
	assert.Equal(t, username, crit.AccountUsername)
	assert.Equal(t, "203.0.113.9", crit.Attacker)
	assert.Empty(t, got["high"].AccountUsername)
}

// Retention deletes findings by last_seen_at and verdicts by created_at,
// in batches, and keeps everything inside the window.
func TestCSMRepo_PruneBefore(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	nodeID, cleanup := createTestNode(t, db)
	t.Cleanup(cleanup)

	// One more stale finding than a delete batch holds, so the loop has to
	// come back for the rest.
	_, err := db.Exec(`INSERT INTO csm_findings (node_id, remote_finding_id, check_name, severity, occurred_at, last_seen_at)
		SELECT $1, 'old-' || g, 'c', 1, NOW(), NOW() - INTERVAL '40 days' FROM generate_series(1, 5001) g`, nodeID)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO csm_findings (node_id, remote_finding_id, check_name, severity, occurred_at, last_seen_at)
		VALUES ($1, 'recent', 'c', 1, NOW(), NOW() - INTERVAL '1 day')`, nodeID)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO csm_verdicts (node_id, ip, reason, verdict, created_at) VALUES
		($1, '203.0.113.1', 'r', 'block', NOW() - INTERVAL '40 days'),
		($1, '203.0.113.2', 'r', 'block', NOW() - INTERVAL '1 day')`, nodeID)
	require.NoError(t, err)

	r := repo.NewCSMRepo(db, testKeyring())
	findings, verdicts, err := r.PruneBefore(t.Context(), time.Now().Add(-30*24*time.Hour))
	require.NoError(t, err)
	assert.GreaterOrEqual(t, findings, int64(5001))
	assert.GreaterOrEqual(t, verdicts, int64(1))

	var leftFindings, leftVerdicts int
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM csm_findings WHERE node_id = $1`, nodeID).Scan(&leftFindings))
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM csm_verdicts WHERE node_id = $1`, nodeID).Scan(&leftVerdicts))
	assert.Equal(t, 1, leftFindings)
	assert.Equal(t, 1, leftVerdicts)
}

func TestCSMRepo_PruneBeforeKeepsConcurrentRefresh(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	t.Cleanup(func() { assert.NoError(t, db.Close()) })
	nodeID, cleanup := createTestNode(t, db)
	t.Cleanup(cleanup)
	r := repo.NewCSMRepo(db, testKeyring())
	f := &models.CSMFinding{NodeID: nodeID, RemoteFindingID: "refresh", Check: "check", Severity: 2}
	_, err := r.UpsertFinding(t.Context(), f)
	require.NoError(t, err)
	_, err = db.Exec(`UPDATE csm_findings SET last_seen_at = NOW() - INTERVAL '40 days' WHERE id = $1`, f.ID)
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer tx.Rollback() //nolint:errcheck
	// Hold the refresh uncommitted so the pruner selects the old row,
	// then waits for the row lock before it can delete anything.
	_, err = tx.ExecContext(ctx, `UPDATE csm_findings SET last_seen_at = NOW(), occurrences = occurrences + 1 WHERE id = $1`, f.ID)
	require.NoError(t, err)
	var pid int
	require.NoError(t, tx.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&pid))
	done := make(chan error, 1)
	go func() {
		_, _, err := r.PruneBefore(ctx, time.Now().Add(-30*24*time.Hour))
		done <- err
	}()
	require.Eventually(t, func() bool {
		var blocked bool
		err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid)))`, pid).Scan(&blocked)
		return err == nil && blocked
	}, 5*time.Second, 10*time.Millisecond)
	require.NoError(t, tx.Commit())
	require.NoError(t, <-done)

	var occurrences int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT occurrences FROM csm_findings WHERE id = $1`, f.ID).Scan(&occurrences),
		"a repeat committed while pruning waits must keep its finding and history")
	assert.Equal(t, 2, occurrences)
}

// seedCSMAccount inserts an account homed on nodeID and returns its id and
// hosting username.
func seedCSMAccount(t *testing.T, db *sql.DB, nodeID uuid.UUID) (uuid.UUID, string, func()) {
	t.Helper()
	userID, resellerID, accountID := uuid.New(), uuid.New(), uuid.New()
	suffix := uuid.NewString()[:8]
	username := "csm" + suffix
	_, err := db.Exec(`INSERT INTO users (id, username, email, password_hash, role)
		VALUES ($1, $2, $3, 'x', 'account'), ($4, $5, $6, 'x', 'reseller')`,
		userID, username, username+"@csm.test", resellerID, "csm-r-"+suffix, "csm-r-"+suffix+"@csm.test")
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO accounts (id, user_id, reseller_id, node_id, main_domain, home_dir, status)
		VALUES ($1, $2, $3, $4, $5, $6, 'active')`,
		accountID, userID, resellerID, nodeID, username+".test", "/home/"+username)
	require.NoError(t, err)
	return accountID, username, func() {
		_, _ = db.Exec(`DELETE FROM accounts WHERE id = $1`, accountID)
		_, _ = db.Exec(`DELETE FROM users WHERE id IN ($1, $2)`, userID, resellerID)
	}
}

func TestCSMRepo_InsertVerdict(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	nodeID, cleanup := createTestNode(t, db)
	t.Cleanup(cleanup)

	r := repo.NewCSMRepo(db, testKeyring())
	v := &models.CSMVerdict{
		NodeID:  nodeID,
		IP:      "203.0.113.44",
		Reason:  "mail_bruteforce",
		Verdict: "allow",
		Note:    "address of fleet node node-7",
		Nonce:   "9a7e84f0c123ab45e102d4f8b9c1d3e0",
		Payload: json.RawMessage(`{"ip":"203.0.113.44"}`),
	}
	require.NoError(t, r.InsertVerdict(t.Context(), v))
	assert.NotEqual(t, uuid.Nil, v.ID)
	assert.False(t, v.CreatedAt.IsZero())

	var verdict, note, nonce string
	require.NoError(t, db.QueryRow(`SELECT verdict, note, nonce FROM csm_verdicts WHERE id = $1`, v.ID).
		Scan(&verdict, &note, &nonce))
	assert.Equal(t, []string{"allow", "address of fleet node node-7", v.Nonce}, []string{verdict, note, nonce})
}

// A nonce is answered once per node. The same nonce from another node is a
// different request.
func TestCSMRepo_InsertVerdictRefusesAReplayedNonce(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	nodeID, cleanup := createTestNode(t, db)
	t.Cleanup(cleanup)
	otherNodeID, cleanupOther := createTestNode(t, db)
	t.Cleanup(cleanupOther)

	r := repo.NewCSMRepo(db, testKeyring())
	nonce := strings.ReplaceAll(uuid.NewString(), "-", "")
	verdict := func(node uuid.UUID) *models.CSMVerdict {
		return &models.CSMVerdict{NodeID: node, IP: "203.0.113.45", Reason: "r", Verdict: "block", Nonce: nonce}
	}
	require.NoError(t, r.InsertVerdict(t.Context(), verdict(nodeID)))
	require.ErrorIs(t, r.InsertVerdict(t.Context(), verdict(nodeID)), repo.ErrCSMVerdictReplay)
	require.NoError(t, r.InsertVerdict(t.Context(), verdict(otherNodeID)))
}

// The verdict policy allows the address of any node the panel still
// trusts, compared as parsed addresses.
func TestCSMRepo_FleetNodeByAddress(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	nodeID, cleanup := createTestNode(t, db)
	t.Cleanup(cleanup)
	revokedID, cleanupRevoked := createTestNode(t, db)
	t.Cleanup(cleanupRevoked)

	suffix := strings.ReplaceAll(uuid.NewString(), "-", "")[:4]
	addr := "2001:db8:" + suffix + "::7"
	revokedAddr := "2001:db8:" + suffix + "::8"
	_, err := db.Exec(`UPDATE nodes SET ip_address = $2, bootstrapped_at = NOW() WHERE id = $1`, nodeID, strings.ToUpper(addr))
	require.NoError(t, err)
	_, err = db.Exec(`UPDATE nodes SET ip_address = $2, bootstrapped_at = NOW(), revoked_at = NOW() WHERE id = $1`, revokedID, revokedAddr)
	require.NoError(t, err)
	var name string
	require.NoError(t, db.QueryRow(`SELECT name FROM nodes WHERE id = $1`, nodeID).Scan(&name))

	r := repo.NewCSMRepo(db, testKeyring())
	got, ok, err := r.FleetNodeByAddress(t.Context(), netip.MustParseAddr("2001:db8:"+suffix+":0:0:0:0:7"))
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Equal(t, name, got)

	_, ok, err = r.FleetNodeByAddress(t.Context(), netip.MustParseAddr(revokedAddr))
	require.NoError(t, err)
	assert.False(t, ok, "a revoked node is no longer the fleet's")

	_, err = db.Exec(`UPDATE nodes SET bootstrapped_at = NULL WHERE id = $1`, nodeID)
	require.NoError(t, err)
	_, ok, err = r.FleetNodeByAddress(t.Context(), netip.MustParseAddr(addr))
	require.NoError(t, err)
	assert.False(t, ok, "a node that has never enrolled must not bypass blocking")

	_, err = db.Exec(`UPDATE nodes SET bootstrapped_at = NOW(), ip_address = '::ffff:192.0.2.231' WHERE id = $1`, nodeID)
	require.NoError(t, err)
	for _, raw := range []string{"192.0.2.231", "::ffff:192.0.2.231"} {
		got, ok, err = r.FleetNodeByAddress(t.Context(), netip.MustParseAddr(raw))
		require.NoError(t, err)
		assert.True(t, ok, raw)
		assert.Equal(t, name, got)
	}
}
