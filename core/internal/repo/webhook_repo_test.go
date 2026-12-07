package repo_test

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/crypto"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func TestWebhookEndpointRepo_CreateStopsAtTheLimit(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	t.Cleanup(func() { db.Close() }) //nolint:errcheck
	endpoints := newWebhookEndpointRepo(t, db)
	accountA := seedWebhookAccount(t, db)
	accountB := seedWebhookAccount(t, db)

	const limit = 3
	for range limit {
		require.NoError(t, endpoints.Create(t.Context(), webhookEndpointFor(accountA), limit))
	}
	err := endpoints.Create(t.Context(), webhookEndpointFor(accountA), limit)
	require.ErrorIs(t, err, repo.ErrWebhookEndpointLimit)

	// The cap is per account: a full account does not block another one.
	require.NoError(t, endpoints.Create(t.Context(), webhookEndpointFor(accountB), limit))

	rows, err := endpoints.ListByScope(t.Context(), &accountA)
	require.NoError(t, err)
	require.Len(t, rows, limit)
}

// A count-then-insert check lets every request that is in flight at once see
// the same count and pass. The cap is the fan-out bound, so it has to hold
// when a tenant fires the create call in parallel.
func TestWebhookEndpointRepo_CreateLimitHoldsUnderConcurrency(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	t.Cleanup(func() { db.Close() }) //nolint:errcheck
	endpoints := newWebhookEndpointRepo(t, db)
	accountID := seedWebhookAccount(t, db)

	const limit, attempts = 3, 12
	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		created  int
		refused  int
		failures []error
	)
	for range attempts {
		wg.Go(func() {
			err := endpoints.Create(context.Background(), webhookEndpointFor(accountID), limit)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				created++
			case errors.Is(err, repo.ErrWebhookEndpointLimit):
				refused++
			default:
				failures = append(failures, err)
			}
		})
	}
	wg.Wait()

	require.Empty(t, failures)
	require.Equal(t, limit, created)
	require.Equal(t, attempts-limit, refused)
	var stored int
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM webhook_endpoints WHERE account_id=$1`, accountID).Scan(&stored))
	require.Equal(t, limit, stored)
}

func TestWebhookEndpointRepo_PanelLimitIncludesDisabledEndpoints(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	t.Cleanup(func() { db.Close() }) //nolint:errcheck
	endpoints := newWebhookEndpointRepo(t, db)
	accountID := seedWebhookAccount(t, db)
	const limit = models.WebhookMaxEndpoints
	var created []uuid.UUID
	t.Cleanup(func() {
		for _, id := range created {
			require.NoError(t, endpoints.Delete(context.Background(), id))
		}
	})
	for range limit {
		row := webhookEndpointFor(accountID)
		row.AccountID = nil
		row.Enabled = false
		require.NoError(t, endpoints.Create(t.Context(), row, limit))
		created = append(created, row.ID)
	}
	row := webhookEndpointFor(accountID)
	row.AccountID = nil
	require.ErrorIs(t, endpoints.Create(t.Context(), row, limit), repo.ErrWebhookEndpointLimit)
	require.NoError(t, endpoints.Create(t.Context(), webhookEndpointFor(accountID), limit),
		"panel-wide endpoints must not consume an account's allowance")
	require.NoError(t, endpoints.Delete(t.Context(), created[0]))
	require.NoError(t, endpoints.Create(t.Context(), row, limit),
		"a refusal must release the transaction lock and deleting an endpoint must free a slot")
	created = append(created, row.ID)
	rows, err := endpoints.ListByScope(t.Context(), nil)
	require.NoError(t, err)
	require.Len(t, rows, limit)
}

// A delivery refused before any attempt (the account's queue is full) is
// written in one statement, so Insert has to keep the status and reason it
// was given rather than only the pending defaults.
func TestWebhookDeliveryRepo_InsertKeepsTheOutcome(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	t.Cleanup(func() { db.Close() }) //nolint:errcheck
	endpoints := newWebhookEndpointRepo(t, db)
	accountID := seedWebhookAccount(t, db)
	endpoint := webhookEndpointFor(accountID)
	require.NoError(t, endpoints.Create(t.Context(), endpoint, models.WebhookMaxEndpoints))

	deliveries := repo.NewWebhookDeliveryRepo(db)
	row := &models.WebhookDelivery{
		EndpointID:     endpoint.ID,
		EventType:      "cron_job.created",
		ScopeAccountID: &accountID,
		Status:         "failed",
		Error:          "delivery queue full",
	}
	require.NoError(t, deliveries.Insert(t.Context(), row))

	got, err := deliveries.ListByEndpoint(t.Context(), endpoint.ID, 10)
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, "failed", got[0].Status)
	require.Equal(t, "delivery queue full", got[0].Error)
	require.Zero(t, got[0].Attempts)
}

func newWebhookEndpointRepo(t *testing.T, db *sql.DB) *repo.WebhookEndpointRepo {
	t.Helper()
	keyring, err := crypto.NewKeyring("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", "")
	require.NoError(t, err)
	return repo.NewWebhookEndpointRepo(db, keyring)
}

func webhookEndpointFor(accountID uuid.UUID) *models.WebhookEndpoint {
	return &models.WebhookEndpoint{
		AccountID:  &accountID,
		Name:       "hook-" + uuid.NewString()[:8],
		URL:        "https://hooks.example.com/in",
		EventTypes: []string{"*"},
		Enabled:    true,
	}
}

// seedWebhookAccount inserts the owner, user, and account rows a webhook
// endpoint's foreign key needs, and removes them (cascading to the
// endpoints and deliveries) when the test ends.
func seedWebhookAccount(t *testing.T, db *sql.DB) uuid.UUID {
	t.Helper()
	ownerID, userID, accountID := uuid.New(), uuid.New(), uuid.New()
	_, err := db.Exec(`INSERT INTO users (id, username, email, password_hash, role)
		VALUES ($1, $2, $3, 'x', 'owner')`,
		ownerID, "o-"+uuid.NewString()[:8], "o-"+uuid.NewString()[:8]+"@wh.test")
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO users (id, username, email, password_hash, role)
		VALUES ($1, $2, $3, 'x', 'account')`,
		userID, "u-"+uuid.NewString()[:8], "u-"+uuid.NewString()[:8]+"@wh.test")
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO accounts (id, user_id, reseller_id, plan_id, node_id, status, main_domain)
		VALUES ($1, $2, $3, NULL, NULL, 'active', $4)`,
		accountID, userID, ownerID, "wh-"+uuid.NewString()[:8]+".test")
	require.NoError(t, err)
	t.Cleanup(func() {
		db.Exec("DELETE FROM accounts WHERE id = $1", accountID)           //nolint:errcheck
		db.Exec("DELETE FROM users WHERE id IN ($1, $2)", userID, ownerID) //nolint:errcheck
	})
	return accountID
}
