package repo_test

import (
	"context"
	"database/sql"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// revisionsFixture is an active account on a node. Its transaction is rolled
// back at the end, and in it no other account's choice is due or claimed.
type revisionsFixture struct {
	*staticFixture
	tx     *sql.Tx
	r      *repo.StaticRevisionsRepo
	nodeID uuid.UUID
}

func newRevisionsFixture(t *testing.T) *revisionsFixture {
	t.Helper()
	f := &revisionsFixture{staticFixture: newStaticFixture(t, models.StatusActive)}
	f.nodeID = placeOnNode(t, f.staticFixture)
	tx, err := f.db.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback() })
	f.tx, f.r = tx, repo.NewStaticRevisionsRepo(tx)
	f.exec(t, `UPDATE static_revisions SET next_attempt_at='infinity', claimed_by=NULL, claimed_until=NULL`)
	return f
}

// placeOnNode puts the account on a node of its own, which goes at the end.
func placeOnNode(t *testing.T, f *staticFixture) uuid.UUID {
	t.Helper()
	nodeID, drop := createTestNode(t, f.db)
	t.Cleanup(func() {
		_, _ = f.db.Exec(`DELETE FROM accounts WHERE id=$1`, f.accountID)
		drop()
	})
	_, err := f.db.ExecContext(t.Context(), `UPDATE accounts SET node_id=$2 WHERE id=$1`, f.accountID, nodeID)
	require.NoError(t, err)
	return nodeID
}

func (f *revisionsFixture) exec(t *testing.T, query string, args ...any) {
	t.Helper()
	_, err := f.tx.ExecContext(t.Context(), query, args...)
	require.NoError(t, err)
}

func (f *revisionsFixture) set(t *testing.T, enabled bool) {
	t.Helper()
	_, err := f.r.Set(t.Context(), f.accountID, enabled)
	require.NoError(t, err)
}

func (f *revisionsFixture) find(t *testing.T) *models.StaticRevisions {
	t.Helper()
	s, err := f.r.Find(t.Context(), f.accountID)
	require.NoError(t, err)
	require.NotNil(t, s)
	return s
}

func (f *revisionsFixture) due(t *testing.T) []repo.StaticRevisionsClaim {
	t.Helper()
	claims, err := f.r.Due(t.Context(), 10, 10, time.Hour)
	require.NoError(t, err)
	return claims
}

func (f *revisionsFixture) claim(t *testing.T) repo.StaticRevisionsClaim {
	t.Helper()
	claims := f.due(t)
	require.Len(t, claims, 1)
	require.Equal(t, f.accountID, claims[0].AccountID)
	return claims[0]
}

// firstChoices are the sites of an account, and what its first choice is.
var firstChoices = []struct {
	name    string
	on      bool     // the domain has a static_sites row
	release bool     // and that has a live version
	deploys []string // states of the domain's finished deploys
	removed bool     // the domain
	want    bool
}{
	{name: "no site"},
	{name: "never published", on: true},
	{name: "live site", on: true, release: true, want: true},
	{name: "live site of a removed domain", on: true, release: true, removed: true},
	{name: "turned off with its versions kept", deploys: []string{models.StaticDeployKept, models.StaticDeployKept}, want: true},
	{name: "off and on again", on: true, deploys: []string{models.StaticDeployKept}, want: true},
	{name: "turned off with its versions deleted", deploys: []string{models.StaticDeployRemoved, models.StaticDeployRemoved}},
	{name: "removed domain with kept versions", deploys: []string{models.StaticDeployKept, models.StaticDeployActive}, removed: true},
	{name: "live version whose row is not updated yet", on: true, deploys: []string{models.StaticDeployActive}, want: true},
	{name: "first version under way", on: true, deploys: []string{models.StaticDeployFailed, models.StaticDeployApplying}},
}

// publish gives f the sites of the case i of firstChoices.
func (f *staticFixture) publish(t *testing.T, i int) {
	t.Helper()
	tc := firstChoices[i]
	d := f.domain(t, models.DomainTypeAddon, "public_html/s")
	if tc.on {
		site := &models.StaticSite{DomainID: d.ID, SPAMode: models.StaticSPAModeAuto}
		if tc.release {
			site.ActiveRelease = new(uuid.New())
		}
		require.NoError(t, repo.NewStaticSiteRepo(f.db).Upsert(t.Context(), site))
	}
	for _, state := range tc.deploys {
		_, err := f.db.ExecContext(t.Context(), `UPDATE static_deploys SET state=$2 WHERE id=$1`, f.applying(t, d.ID).ID, state)
		require.NoError(t, err)
	}
	if tc.removed {
		_, err := f.db.ExecContext(t.Context(), `UPDATE domains SET status='deleted' WHERE id=$1`, d.ID)
		require.NoError(t, err)
	}
}

func TestDecide(t *testing.T) {
	for i, tc := range firstChoices {
		t.Run(tc.name, func(t *testing.T) {
			f := newStaticFixture(t, models.StatusActive)
			r := repo.NewStaticRevisionsRepo(f.db)
			none, err := r.Find(t.Context(), f.accountID)
			require.NoError(t, err)
			require.Nil(t, none, "no choice yet")
			f.publish(t, i)
			first, err := r.Decide(t.Context(), f.accountID)
			require.NoError(t, err)
			assert.Equal(t, tc.want, first.Enabled)
			assert.EqualValues(t, 1, first.Version)
			assert.True(t, first.Pending())

			// The other choice, so a second decision would show.
			_, err = f.db.Exec(`UPDATE static_revisions SET enabled = NOT enabled, version = 7, confirmed_version = 7 WHERE account_id=$1`, f.accountID)
			require.NoError(t, err)
			again, err := r.Decide(t.Context(), f.accountID)
			require.NoError(t, err)
			assert.Equal(t, !tc.want, again.Enabled)
			assert.EqualValues(t, 7, again.Version)
			assert.False(t, again.Pending())
		})
	}

	t.Run("two at once", func(t *testing.T) {
		f := newStaticFixture(t, models.StatusActive)
		tx, err := f.db.BeginTx(t.Context(), nil)
		require.NoError(t, err)
		defer tx.Rollback() //nolint:errcheck
		_, err = repo.NewStaticRevisionsRepo(tx).Set(t.Context(), f.accountID, true)
		require.NoError(t, err)
		type answer struct {
			s   *models.StaticRevisions
			err error
		}
		got := make(chan answer, 1)
		go func() {
			s, err := repo.NewStaticRevisionsRepo(f.db).Decide(t.Context(), f.accountID)
			got <- answer{s, err}
		}()
		select {
		case <-got:
			t.Fatal("the second must wait for the first")
		case <-time.After(200 * time.Millisecond):
		}
		require.NoError(t, tx.Commit())
		second := <-got
		require.NoError(t, second.err)
		assert.True(t, second.s.Enabled, "the first choice stays")
		assert.EqualValues(t, 1, second.s.Version)
	})
}

func TestSet(t *testing.T) {
	f := newRevisionsFixture(t)
	changed, err := f.r.Set(t.Context(), f.accountID, false)
	require.NoError(t, err)
	assert.True(t, changed, "the first choice")
	assert.EqualValues(t, 0, f.find(t).Keep())

	f.exec(t, `UPDATE static_revisions SET confirmed_version=1, attempts=3, next_attempt_at='2100-01-01' WHERE account_id=$1`, f.accountID)
	changed, err = f.r.Set(t.Context(), f.accountID, false)
	require.NoError(t, err)
	assert.False(t, changed)
	assert.False(t, f.find(t).Pending(), "the same choice needs no new confirmation")

	changed, err = f.r.Set(t.Context(), f.accountID, true)
	require.NoError(t, err)
	assert.True(t, changed)
	s := f.find(t)
	assert.EqualValues(t, 5, s.Keep())
	assert.EqualValues(t, 2, s.Version)
	assert.True(t, s.Pending())
	assert.Zero(t, s.Attempts)
	f.claim(t)
}

func TestSetWins(t *testing.T) {
	f := newRevisionsFixture(t)
	f.set(t, true)
	old := f.claim(t)
	require.Equal(t, f.nodeID, old.NodeID)
	require.EqualValues(t, 5, old.Keep())
	f.set(t, false)
	f.set(t, true)
	assert.Empty(t, f.due(t), "one call per account at a time")

	confirmed, err := f.r.Confirm(t.Context(), old)
	require.NoError(t, err)
	assert.False(t, confirmed, "the same choice, but an earlier one")
	assert.True(t, f.find(t).Pending())

	last := f.claim(t)
	assert.EqualValues(t, 3, last.Version)
	confirmed, err = f.r.Confirm(t.Context(), last)
	require.NoError(t, err)
	assert.True(t, confirmed)
	assert.False(t, f.find(t).Pending())
	assert.Empty(t, f.due(t))
}

func TestStaticRevisionsConfirmOfAnotherNode(t *testing.T) {
	f := newRevisionsFixture(t)
	f.set(t, true)
	c := f.claim(t)
	c.NodeID = uuid.New()
	confirmed, err := f.r.Confirm(t.Context(), c)
	require.NoError(t, err)
	assert.False(t, confirmed)
	assert.True(t, f.find(t).Pending())
	f.claim(t)
}

func TestStaticRevisionsPostpone(t *testing.T) {
	f := newRevisionsFixture(t)
	f.set(t, false)
	require.NoError(t, f.r.Postpone(t.Context(), f.claim(t), time.Hour))
	s := f.find(t)
	assert.Equal(t, 1, s.Attempts)
	assert.WithinDuration(t, time.Now().Add(time.Hour), s.NextAttemptAt, 5*time.Minute)
	assert.Empty(t, f.due(t))

	f.exec(t, `UPDATE static_revisions SET next_attempt_at=NOW() WHERE account_id=$1`, f.accountID)
	old := f.claim(t)
	assert.Equal(t, 1, old.Attempts)
	f.set(t, true)
	require.NoError(t, f.r.Postpone(t.Context(), old, time.Hour))
	assert.Zero(t, f.find(t).Attempts, "a new choice does not wait for the failures of the old one")
	f.claim(t)
}

// A worker whose time passed may still answer after another took over.
func TestStaticRevisionsPassedClaim(t *testing.T) {
	f := newRevisionsFixture(t)
	f.set(t, true)
	lost := f.claim(t)
	f.exec(t, `UPDATE static_revisions SET claimed_until=NOW() WHERE account_id=$1`, f.accountID)
	held := f.claim(t)
	require.NotEqual(t, lost.Holder, held.Holder)

	require.NoError(t, f.r.Postpone(t.Context(), lost, 0))
	assert.Zero(t, f.find(t).Attempts)
	assert.Empty(t, f.due(t), "the other one still holds it")
	confirmed, err := f.r.Confirm(t.Context(), lost)
	require.NoError(t, err)
	assert.False(t, confirmed)
	confirmed, err = f.r.Confirm(t.Context(), held)
	require.NoError(t, err)
	assert.True(t, confirmed)
}

func TestStaticRevisionsReopen(t *testing.T) {
	f := newRevisionsFixture(t)
	require.NoError(t, f.r.Reopen(t.Context(), f.accountID), "no choice, nothing to confirm")
	none, err := f.r.Find(t.Context(), f.accountID)
	require.NoError(t, err)
	require.Nil(t, none)

	f.set(t, true)
	before := f.find(t)
	running := f.claim(t)
	require.NoError(t, f.r.Reopen(t.Context(), f.accountID))
	confirmed, err := f.r.Confirm(t.Context(), running)
	require.NoError(t, err)
	assert.False(t, confirmed, "an answer from before does not count")
	after := f.claim(t)
	assert.True(t, after.Enabled)
	assert.Equal(t, before.ChangedAt, after.ChangedAt, "the choice did not change")
}

// A suspended account may be in a restore or on its way to another node.
func TestStaticRevisionsDueLeavesAccounts(t *testing.T) {
	for name, change := range map[string]string{
		"suspended":    `UPDATE accounts SET status='suspended' WHERE id=$1`,
		"deleted":      `UPDATE accounts SET status='deleted' WHERE id=$1`,
		"billing hold": `UPDATE accounts SET billing_hold=true WHERE id=$1`,
		"no node":      `UPDATE accounts SET node_id=NULL WHERE id=$1`,
	} {
		t.Run(name, func(t *testing.T) {
			f := newRevisionsFixture(t)
			f.set(t, true)
			f.exec(t, change, f.accountID)
			assert.Empty(t, f.due(t))
			assert.True(t, f.find(t).Pending())
		})
	}
}

// The limit counts the claims of every process, also those in another
// transaction that has not ended.
func TestStaticRevisionsDueLimit(t *testing.T) {
	ctx := t.Context()
	accounts := map[uuid.UUID]bool{}
	var db *sql.DB
	for range 4 {
		f := newStaticFixture(t, models.StatusActive)
		placeOnNode(t, f)
		db = f.db
		_, err := repo.NewStaticRevisionsRepo(db).Set(ctx, f.accountID, true)
		require.NoError(t, err)
		// Ahead of what another test left.
		_, err = db.Exec(`UPDATE static_revisions SET next_attempt_at='2000-01-01' WHERE account_id=$1`, f.accountID)
		require.NoError(t, err)
		accounts[f.accountID] = true
	}
	var held int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM static_revisions WHERE claimed_until > NOW()`).Scan(&held))
	require.Zero(t, held)

	var (
		wg     sync.WaitGroup
		mu     sync.Mutex
		claims []repo.StaticRevisionsClaim
	)
	for range 8 {
		conn := openCpanelTestDB(t)
		wg.Go(func() {
			got, err := repo.NewStaticRevisionsRepo(conn).Due(context.WithoutCancel(ctx), 3, 3, time.Hour)
			mu.Lock()
			defer mu.Unlock()
			assert.NoError(t, err)
			claims = append(claims, got...)
		})
	}
	wg.Wait()
	require.Len(t, claims, 3)
	for _, c := range claims {
		assert.True(t, accounts[c.AccountID], "each account once")
		delete(accounts, c.AccountID)
	}
	r := repo.NewStaticRevisionsRepo(db)
	confirmed, err := r.Confirm(ctx, claims[0])
	require.NoError(t, err)
	require.True(t, confirmed)
	next, err := r.Due(ctx, 3, 3, time.Hour)
	require.NoError(t, err)
	require.Len(t, next, 1)
	assert.True(t, accounts[next[0].AccountID])
}

// more gives n further accounts of f's node a choice that is due from at on,
// as version says a first one or one that was changed.
func (f *revisionsFixture) more(t *testing.T, n int, node uuid.UUID, version int, at string) map[uuid.UUID]bool {
	t.Helper()
	ids := map[uuid.UUID]bool{}
	for range n {
		id := newStaticFixture(t, models.StatusActive).accountID
		f.exec(t, `UPDATE accounts SET node_id=$2 WHERE id=$1`, id, node)
		f.exec(t, `INSERT INTO static_revisions (account_id, enabled, version, next_attempt_at) VALUES ($1, true, $2, $3)`, id, version, at)
		ids[id] = true
	}
	// Before the accounts go, which the transaction holds.
	t.Cleanup(func() { _ = f.tx.Rollback() })
	return ids
}

// A node that is slow to answer holds its places until the lease passes, also
// when the process that claimed them is gone. The others are not kept waiting.
func TestStaticRevisionsDuePerNode(t *testing.T) {
	f := newRevisionsFixture(t)
	busy := placeOnNode(t, newStaticFixture(t, models.StatusActive))
	slow := f.more(t, 4, busy, 2, "2000-01-01")
	f.set(t, true)
	due := func(limit int) (ofSlow, others int) {
		t.Helper()
		claims, err := f.r.Due(t.Context(), limit, 2, time.Hour)
		require.NoError(t, err)
		for _, c := range claims {
			if slow[c.AccountID] {
				assert.Equal(t, busy, c.NodeID)
				ofSlow++
			} else {
				assert.Equal(t, f.accountID, c.AccountID)
				others++
			}
		}
		return ofSlow, others
	}
	ofSlow, others := due(4)
	assert.Equal(t, 2, ofSlow)
	assert.Equal(t, 1, others)
	ofSlow, others = due(4)
	assert.Zero(t, ofSlow, "both places of the node are held")
	assert.Zero(t, others)

	// One of the claims was left by a killed process, and its time passes.
	f.exec(t, `UPDATE static_revisions SET claimed_until=NOW(), next_attempt_at='infinity'
		WHERE account_id=(SELECT account_id FROM static_revisions WHERE claimed_until > NOW() AND account_id<>$1 LIMIT 1)`, f.accountID)
	ofSlow, others = due(4)
	assert.Equal(t, 1, ofSlow)
	assert.Zero(t, others)
}

// The places of a node are counted over all panel processes.
func TestStaticRevisionsDuePerNodeTogether(t *testing.T) {
	ctx := t.Context()
	first := newStaticFixture(t, models.StatusActive)
	node := placeOnNode(t, first)
	for range 3 {
		f := newStaticFixture(t, models.StatusActive)
		_, err := f.db.Exec(`UPDATE accounts SET node_id=$2 WHERE id=$1`, f.accountID, node)
		require.NoError(t, err)
	}
	_, err := first.db.Exec(`INSERT INTO static_revisions (account_id, enabled, next_attempt_at) SELECT id, true, '2000-01-01' FROM accounts WHERE node_id=$1`, node)
	require.NoError(t, err)
	var wg sync.WaitGroup
	for range 6 {
		conn := openCpanelTestDB(t)
		wg.Go(func() {
			_, err := repo.NewStaticRevisionsRepo(conn).Due(context.WithoutCancel(ctx), 4, 2, time.Hour)
			assert.NoError(t, err)
		})
	}
	wg.Wait()
	var held int
	require.NoError(t, first.db.QueryRow(`SELECT COUNT(*) FROM static_revisions s JOIN accounts a ON a.id=s.account_id
		WHERE a.node_id=$1 AND s.claimed_until > NOW()`, node).Scan(&held))
	assert.Equal(t, 2, held)
}

// After an upgrade every account of a node has a first choice to confirm. A
// customer who changed theirs does not wait for all of them.
func TestStaticRevisionsDueChangedFirst(t *testing.T) {
	f := newRevisionsFixture(t)
	f.more(t, 2, f.nodeID, 1, "2000-01-01")
	f.set(t, false)
	f.set(t, true)
	claims, err := f.r.Due(t.Context(), 1, 2, time.Hour)
	require.NoError(t, err)
	require.Len(t, claims, 1)
	assert.Equal(t, f.accountID, claims[0].AccountID)
}

func TestStaticRevisionsReopenOnNodeChange(t *testing.T) {
	f := newRevisionsFixture(t)
	other, drop := createTestNode(t, f.db)
	t.Cleanup(drop)
	accounts := repo.NewAccountRepo(f.tx)
	f.set(t, false)
	confirm := func() {
		t.Helper()
		f.exec(t, `UPDATE accounts SET status='active' WHERE id=$1`, f.accountID)
		ok, err := f.r.Confirm(t.Context(), f.claim(t))
		require.NoError(t, err)
		require.True(t, ok)
	}
	confirm()

	a, err := accounts.FindByID(t.Context(), f.accountID)
	require.NoError(t, err)
	require.NoError(t, accounts.Update(t.Context(), a))
	assert.False(t, f.find(t).Pending(), "an edit on the same node")
	a.NodeID = &other
	require.NoError(t, accounts.Update(t.Context(), a))
	assert.True(t, f.find(t).Pending(), "an edit that changes the node")
	confirm()

	require.NoError(t, accounts.MoveSuspendedAccount(t.Context(), f.accountID, f.nodeID))
	s := f.find(t)
	assert.True(t, s.Pending(), "a move")
	assert.False(t, s.Enabled, "the choice goes with the account")
}

// Accounts of any kind and status get their first choice once their node
// reports the capability on a fresh heartbeat; one that has a choice keeps it.
func TestDecideMissing(t *testing.T) {
	live := uuid.New()
	since := time.Now().Add(-time.Minute)
	capable := []string{models.StaticSitesCapability, models.StaticRevisionsCapability}
	for _, tc := range []struct {
		name   string
		change string // of the account
		caps   []string
		beat   time.Time
		live   bool
		stored *bool
		want   *bool
	}{
		{name: "no site", caps: capable, beat: time.Now(), want: new(false)},
		{name: "live site", caps: capable, beat: time.Now(), live: true, want: new(true)},
		{name: "suspended", change: `status='suspended'`, caps: capable, beat: time.Now(), live: true, want: new(true)},
		{name: "deleted", change: `status='deleted'`, caps: capable, beat: time.Now(), live: true},
		{name: "without a node", change: `node_id=NULL`, caps: capable, beat: time.Now(), live: true},
		{name: "node without the capability", caps: capable[:1], beat: time.Now(), live: true},
		{name: "node not heard of", caps: capable, beat: since.Add(-time.Second), live: true},
		{name: "has a choice", caps: capable, beat: time.Now(), live: true, stored: new(false), want: new(false)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRevisionsFixture(t)
			require.NoError(t, repo.NewNodeHealthRepo(f.db).Upsert(t.Context(), &models.NodeHealth{NodeID: f.nodeID, ReceivedAt: tc.beat, Capabilities: tc.caps}))
			if tc.live {
				require.NoError(t, repo.NewStaticSiteRepo(f.db).Upsert(t.Context(), &models.StaticSite{
					DomainID: f.domain(t, models.DomainTypeAddon, "public_html/s").ID, SPAMode: models.StaticSPAModeAuto, ActiveRelease: &live}))
			}
			if tc.change != "" {
				f.exec(t, `UPDATE accounts SET `+tc.change+` WHERE id=$1`, f.accountID)
			}
			if tc.stored != nil {
				f.set(t, *tc.stored)
			}
			for range 2 { // the second changes nothing
				require.NoError(t, f.r.DecideMissing(t.Context(), since))
				got, err := f.r.Find(t.Context(), f.accountID)
				require.NoError(t, err)
				if tc.want == nil {
					assert.Nil(t, got)
					continue
				}
				require.NotNil(t, got)
				assert.Equal(t, *tc.want, got.Enabled)
				assert.EqualValues(t, 1, got.Version)
				assert.True(t, got.Pending())
			}
		})
	}
}

func TestDecideMissingLooksAtTheVersions(t *testing.T) {
	for i, tc := range firstChoices {
		t.Run(tc.name, func(t *testing.T) {
			f := newRevisionsFixture(t)
			require.NoError(t, repo.NewNodeHealthRepo(f.db).Upsert(t.Context(), &models.NodeHealth{
				NodeID: f.nodeID, ReceivedAt: time.Now(), Capabilities: []string{models.StaticRevisionsCapability}}))
			f.publish(t, i)
			require.NoError(t, f.r.DecideMissing(t.Context(), time.Now().Add(-time.Minute)))
			assert.Equal(t, tc.want, f.find(t).Enabled)
		})
	}
}

// The removal of a deleted DNS zone locks its account like this while it calls
// a node. The others get their choice, and nobody waits for them.
func TestDecideMissingPassesALockedAccount(t *testing.T) {
	ctx := t.Context()
	since := time.Now().Add(-time.Minute)
	var fixtures []*staticFixture
	for range 3 {
		f := newStaticFixture(t, models.StatusActive)
		require.NoError(t, repo.NewNodeHealthRepo(f.db).Upsert(ctx, &models.NodeHealth{
			NodeID: placeOnNode(t, f), ReceivedAt: time.Now(), Capabilities: []string{models.StaticRevisionsCapability}}))
		fixtures = append(fixtures, f)
	}
	locked := fixtures[1]
	tx, err := locked.db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer tx.Rollback() //nolint:errcheck
	_, err = tx.Exec(`SELECT 1 FROM accounts WHERE id=$1 FOR UPDATE`, locked.accountID)
	require.NoError(t, err)

	short, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	choices := repo.NewStaticRevisionsRepo(locked.db)
	require.NoError(t, choices.DecideMissing(short, since))
	for _, f := range fixtures {
		got, err := choices.Find(ctx, f.accountID)
		require.NoError(t, err)
		assert.Equal(t, f == locked, got == nil)
	}
	require.NoError(t, tx.Rollback())
	require.NoError(t, choices.DecideMissing(ctx, since))
	got, err := choices.Find(ctx, locked.accountID)
	require.NoError(t, err)
	assert.NotNil(t, got)
}

func TestDecideMissingInBatches(t *testing.T) {
	f := newRevisionsFixture(t)
	require.NoError(t, repo.NewNodeHealthRepo(f.db).Upsert(t.Context(), &models.NodeHealth{
		NodeID: f.nodeID, ReceivedAt: time.Now(), Capabilities: []string{models.StaticRevisionsCapability}}))
	f.exec(t, `INSERT INTO accounts SELECT (jsonb_populate_record(a, jsonb_build_object('id', gen_random_uuid()))).*
		FROM accounts a, generate_series(1, 250) WHERE a.id=$1`, f.accountID)
	require.NoError(t, f.r.DecideMissing(t.Context(), time.Now().Add(-time.Minute)))
	var decided int
	require.NoError(t, f.tx.QueryRow(`SELECT COUNT(*) FROM static_revisions s JOIN accounts a ON a.id=s.account_id WHERE a.node_id=$1`, f.nodeID).Scan(&decided))
	assert.Equal(t, 251, decided)
}
