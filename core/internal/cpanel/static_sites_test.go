package cpanel

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func destinations(req *agentv1.ApplyDataRequest) []string {
	out := []string{}
	for _, d := range req.GetDocroots() {
		out = append(out, d.GetDestRel())
	}
	return out
}

func TestStaticSiteFoldersAreLeftOutOfAnImport(t *testing.T) {
	live := func(name, root, previous string) []StaticSite {
		return []StaticSite{{Domain: name, Folders: []string{root, previous}}}
	}
	plan := []DomainEntry{
		{Name: "Example.com", DocumentRoot: "public_html"},
		{Name: "alias.test", DocumentRoot: "public_html"},
		{Name: "shop.test", DocumentRoot: "public_html/shop"},
		{Name: "odd.test", DocumentRoot: "sites/example.com/extra"},
	}
	for name, tc := range map[string]struct {
		sites []StaticSite
		kept  []string
	}{
		"none": {nil, []string{"public_html", "public_html/shop", "sites/example.com/extra"}},
		"live": {live("example.com", "sites/example.com/current", "public_html"), []string{"public_html/shop"}},
		// The plan's folder of the domain, though the panel has another one.
		"other folder": {live("example.com", "sites/example.com/current", "www"), []string{"public_html/shop"}},
		// Copying public_html writes into the folder inside it too.
		"nested": {live("shop.test", "public_html/shop", "public_html/shop"), []string{"sites/example.com/extra"}},
		"not in the plan": {live("new.test", "sites/new.test/current", "public_html/new"),
			[]string{"public_html/shop", "sites/example.com/extra"}},
	} {
		t.Run(name, func(t *testing.T) {
			p := &MigrationPlan{Domains: plan}
			req, err := buildApplyWork("tenant", p, nil)
			require.NoError(t, err)
			before := destinations(req)
			outcome := refuseStaticSites(req, p, tc.sites)
			assert.Equal(t, tc.kept, destinations(req))
			assert.Len(t, outcome.Actions, len(before)-len(tc.kept))
			assert.Len(t, outcome.Problems, len(outcome.Actions))
			assert.Equal(t, len(outcome.Actions) > 0, outcome.HasProblems)
			for i, action := range outcome.Actions {
				assert.Equal(t, "docroot", action.Kind)
				assert.Equal(t, "error", action.Status)
				assert.NotContains(t, tc.kept, action.Name)
				assert.Contains(t, action.Detail, tc.sites[0].Domain)
				assert.Contains(t, action.Detail, "static hosting is on")
				assert.Contains(t, outcome.Problems[i], action.Detail)
			}
		})
	}
}

// Both roads that have the node unpack an archive leave such a domain out,
// say so in the report, and bring in the rest.
func TestImportLeavesOutDomainsWithAStaticSite(t *testing.T) {
	accountID := uuid.New()
	asked := 0
	sites := func(_ context.Context, id uuid.UUID) ([]StaticSite, error) {
		asked++
		require.Equal(t, accountID, id)
		return []StaticSite{{Domain: "example.com", Folders: []string{"sites/example.com/current", "www"}}}, nil
	}
	newAgent := func() *applyClient {
		return &applyClient{
			upload:    &uploadStream{resp: &agentv1.UploadArchiveResponse{StagingId: "slot", BytesWritten: 4}},
			applyMsgs: []*agentv1.ApplyProgress{{Kind: "docroot", Name: "public_html/shop", Status: "ok"}},
		}
	}

	t.Run("runner", func(t *testing.T) {
		store, agent := &fakeStore{}, newAgent()
		svc := NewMigrationService(MigrationDeps{Store: store, Keyring: testKeyring(t), Agent: agentFor(agent), StaticSites: sites})
		job := nodeJob(models.CpanelMigrationPhaseTransferring)
		job.AccountID = &accountID
		job.PlanJSON = []byte(`{"domains":[{"name":"example.com","document_root":"public_html"},{"name":"shop.test","document_root":"public_html/shop"}]}`)
		err := svc.phaseTransferring(t.Context(), job)
		require.ErrorContains(t, err, "1 problem(s)")
		assert.Equal(t, []string{"public_html/shop"}, destinations(agent.applyReq))
		assert.Contains(t, string(store.resultJSON), "static hosting is on for example.com")
		assert.Contains(t, string(store.resultJSON), "public_html/shop")
	})
	t.Run("command line", func(t *testing.T) {
		agent := newAgent()
		outcome, err := TransferArchive(t.Context(), agent, TransferRequest{
			TenantID: accountID.String(), Archive: bytes.NewReader([]byte("data")), Size: 4,
			Plan: applyPlan(), Credentials: applyCredentials(), StaticSites: sites,
		})
		require.ErrorContains(t, err, "1 problem(s)")
		assert.Equal(t, []string{"public_html/shop"}, destinations(agent.applyReq))
		require.Len(t, outcome.Actions, 2)
		assert.Contains(t, outcome.Problems[0], "static hosting is on for example.com")
	})
	assert.Equal(t, 2, asked)
}

// Nothing is copied when it cannot be told which domains have one.
func TestImportStopsWhenStaticSitesCannotBeRead(t *testing.T) {
	accountID := uuid.New()
	fails := func(context.Context, uuid.UUID) ([]StaticSite, error) { return nil, errors.New("database away") }
	agent := &applyClient{upload: &uploadStream{resp: &agentv1.UploadArchiveResponse{StagingId: "slot", BytesWritten: 4}}}
	svc := NewMigrationService(MigrationDeps{Store: &fakeStore{}, Keyring: testKeyring(t), Agent: agentFor(agent), StaticSites: fails})
	job := nodeJob(models.CpanelMigrationPhaseTransferring)
	job.AccountID = &accountID
	job.PlanJSON = []byte(`{"domains":[{"name":"example.com"}]}`)
	require.ErrorContains(t, svc.phaseTransferring(t.Context(), job), "database away")
	_, err := TransferArchive(t.Context(), agent, TransferRequest{
		TenantID: accountID.String(), Archive: bytes.NewReader([]byte("data")), Size: 4,
		Plan: applyPlan(), Credentials: applyCredentials(), StaticSites: fails,
	})
	require.ErrorContains(t, err, "database away")
	assert.Nil(t, agent.applyReq)
}

func TestAccountStaticSites(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openImportTestDB(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	owner, _, cleanup := seedImportOwnerAndNode(t, db)
	t.Cleanup(cleanup)
	accountID := uuid.New()
	_, err := db.Exec(`INSERT INTO accounts (id, user_id, reseller_id, main_domain, home_dir) VALUES ($1, $2, $2, 'm.static.test', '/home/jdoe')`, accountID, owner)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := db.Exec(`DELETE FROM accounts WHERE id=$1`, accountID)
		require.NoError(t, err)
	})
	domains := repo.NewDomainRepo(db)
	add := func(name, kind, root string, target *uuid.UUID) *models.Domain {
		d := &models.Domain{AccountID: accountID, Name: name + "-" + uuid.NewString()[:8] + ".static.test", Type: kind,
			Status: models.DomainStatusActive, DocumentRoot: root, AliasTargetDomainID: target}
		require.NoError(t, domains.Create(t.Context(), d))
		return d
	}
	live := add("live", models.DomainTypeMain, "/home/jdoe/sites/live/current", nil)
	parked := add("parked", models.DomainTypeParked, "/home/jdoe/sites/live/current", &live.ID)
	add("plain", models.DomainTypeAddon, "public_html/plain", nil)
	gone := add("gone", models.DomainTypeAddon, "public_html/gone", nil)
	for _, id := range []uuid.UUID{live.ID, gone.ID} {
		_, err := db.Exec(`INSERT INTO static_sites (domain_id, previous_document_root) VALUES ($1, '/home/jdoe/public_html')`, id)
		require.NoError(t, err)
	}
	require.NoError(t, domains.Delete(t.Context(), gone.ID))

	sites, err := AccountStaticSites(db)(t.Context(), accountID)
	require.NoError(t, err)
	assert.ElementsMatch(t, []StaticSite{
		{Domain: live.Name, Folders: []string{"sites/live/current", "public_html"}},
		{Domain: parked.Name, Folders: []string{"sites/live/current", "public_html"}},
	}, sites)
}

func TestRunnerServiceReadsStaticSites(t *testing.T) {
	db := openClosedDB(t)
	_, err := NewMigrationRunnerService(db, nil, nil, nil, nil).staticSites(t.Context(), uuid.New())
	require.ErrorContains(t, err, "static sites")
}

func openClosedDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("postgres", "postgres://localhost/none")
	require.NoError(t, err)
	require.NoError(t, db.Close())
	return db
}
