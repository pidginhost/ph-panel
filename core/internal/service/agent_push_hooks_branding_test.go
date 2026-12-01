package service_test

import (
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"

	"github.com/pidginhost/phpanel/core/internal/models"
	"github.com/pidginhost/phpanel/core/internal/repo"
	"github.com/pidginhost/phpanel/core/internal/service"
)

// TestAgentPushHooks_TenantStatusChanged_IncludesBranding proves the
// suspend/activate push carries the tenant's effective whitelabel
// branding (resolved via EffectiveForAccount → proto), so the agent can
// render the branded "account suspended" placeholder page.
func TestAgentPushHooks_TenantStatusChanged_IncludesBranding(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID := seedNode(t, db)
	accountID := seedAccountOnNode(t, nodeID)
	_, err := db.Exec(`UPDATE accounts SET status='suspended' WHERE id=$1`, accountID)
	require.NoError(t, err)

	// The seeded account's reseller is a role='owner' user (never gated),
	// so its whitelabel settings resolve for the account.
	var resellerID uuid.UUID
	require.NoError(t, db.QueryRow(`SELECT reseller_id FROM accounts WHERE id=$1`, accountID).Scan(&resellerID))
	require.NoError(t, repo.NewWhitelabelRepo(db).Upsert(t.Context(), &models.WhitelabelSettings{
		UserID:       resellerID,
		BrandName:    "Acme Hosting",
		LogoURL:      "https://cdn.acme.example/logo.png",
		PrimaryColor: "#ff8800",
		ContactEmail: "help@acme.example",
		ContactURL:   "https://acme.example",
	}))
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM whitelabel_settings WHERE user_id=$1`, resellerID)
	})

	stub := &recordingProvisioning{}
	dialer := startRecordingStub(t, stub)

	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(dialer)

	hooks := service.NewAgentPushHooks(pusher, db, nil, quietLogger())
	hooks.WithWhitelabelResolver(service.NewWhitelabelResolver(db))
	var wg sync.WaitGroup
	hooks.WithSpawn(service.InlineSpawn(&wg))

	events := service.NewEventDispatcher()
	service.RegisterAgentPushHooks(events, hooks)

	events.Emit(t.Context(), service.Event{
		Type:      service.EventTenantStatusChanged,
		AccountID: accountID,
		Account:   &models.Account{ID: accountID, Status: models.StatusSuspended},
		User:      &models.User{Username: "acct-user"},
	})
	wg.Wait()

	reqs := stub.snapshotRequests()
	require.Len(t, reqs, 1, "expected one ApplyChange call")
	assert.Equal(t, agentv1.ChangeType_UPDATE, reqs[0].Type)

	tc, ok := reqs[0].Change.(*agentv1.ChangeRequest_Tenant)
	require.True(t, ok, "expected Tenant oneof branch")
	require.NotNil(t, tc.Tenant.Branding, "status-change push must carry resolved branding")
	assert.Equal(t, "Acme Hosting", tc.Tenant.Branding.BrandName)
	assert.Equal(t, "https://cdn.acme.example/logo.png", tc.Tenant.Branding.LogoUrl)
	assert.Equal(t, "#ff8800", tc.Tenant.Branding.PrimaryColor)
	assert.Equal(t, "help@acme.example", tc.Tenant.Branding.ContactEmail)
	assert.Equal(t, "https://acme.example", tc.Tenant.Branding.ContactUrl)
}

// TestAgentPushHooks_TenantStatusChanged_NoResolverNilBranding proves the
// branding wiring is non-fatal: with no resolver attached, the push still
// fires and simply carries nil branding (the agent falls back to a
// generic page).
func TestAgentPushHooks_TenantStatusChanged_NoResolverNilBranding(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID := seedNode(t, db)
	accountID := seedAccountOnNode(t, nodeID)
	_, err := db.Exec(`UPDATE accounts SET status='suspended' WHERE id=$1`, accountID)
	require.NoError(t, err)

	stub := &recordingProvisioning{}
	dialer := startRecordingStub(t, stub)

	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(dialer)

	// No WithWhitelabelResolver — brandingFor must short-circuit to nil.
	hooks := service.NewAgentPushHooks(pusher, db, nil, quietLogger())
	var wg sync.WaitGroup
	hooks.WithSpawn(service.InlineSpawn(&wg))

	events := service.NewEventDispatcher()
	service.RegisterAgentPushHooks(events, hooks)

	events.Emit(t.Context(), service.Event{
		Type:      service.EventTenantStatusChanged,
		AccountID: accountID,
		Account:   &models.Account{ID: accountID, Status: models.StatusSuspended},
		User:      &models.User{Username: "acct-user"},
	})
	wg.Wait()

	reqs := stub.snapshotRequests()
	require.Len(t, reqs, 1)
	tc, ok := reqs[0].Change.(*agentv1.ChangeRequest_Tenant)
	require.True(t, ok)
	assert.Nil(t, tc.Tenant.Branding, "nil resolver must yield nil branding, not a panic")
}
