package repo_test

import (
	"encoding/hex"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/crypto"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func testEncryptionKey() string {
	// 32-byte hex key matching the production format.
	return hex.EncodeToString([]byte("0123456789abcdef0123456789abcdef"))
}

// mustKeyring wraps a hex key in a primary-only keyring for repos that now
// take a *crypto.Keyring. It panics only if a test passes a malformed key.
func mustKeyring(hexKey string) *crypto.Keyring {
	kr, err := crypto.NewKeyring(hexKey, "")
	if err != nil {
		panic(err)
	}
	return kr
}

func testKeyring() *crypto.Keyring { return mustKeyring(testEncryptionKey()) }

func TestAlertChannelRepo_CreateAndRoundtrip(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	r := repo.NewAlertChannelRepo(db, testKeyring())
	ctx := t.Context()

	cfg := json.RawMessage(`{"url":"https://example.com/hook","secret":"abc"}`)
	c := &models.AlertChannel{
		Name: "test-webhook", Kind: models.AlertChannelKindWebhook,
		Config: cfg, Enabled: true, MinSeverity: models.AlertSeverityWarn,
	}
	require.NoError(t, r.Create(ctx, c))
	require.NotEmpty(t, c.ID)
	defer func() { _ = r.Delete(ctx, c.ID) }()

	got, err := r.FindByID(ctx, c.ID)
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, c.Name, got.Name)
	assert.JSONEq(t, string(cfg), string(got.Config), "config plaintext must round-trip via decrypt")
	assert.True(t, got.Enabled)
}

func TestAlertChannelRepo_UpdateKeepsConfigWhenNil(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	r := repo.NewAlertChannelRepo(db, testKeyring())
	ctx := t.Context()

	original := json.RawMessage(`{"url":"https://example.com/h","secret":"keep-me"}`)
	c := &models.AlertChannel{
		Name: "keep-cfg", Kind: models.AlertChannelKindWebhook, Config: original,
		Enabled: true, MinSeverity: models.AlertSeverityWarn,
	}
	require.NoError(t, r.Create(ctx, c))
	defer func() { _ = r.Delete(ctx, c.ID) }()

	require.NoError(t, r.Update(ctx, c.ID, "renamed", models.AlertSeverityError, false, nil))

	got, err := r.FindByID(ctx, c.ID)
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, "renamed", got.Name)
	assert.False(t, got.Enabled)
	assert.Equal(t, models.AlertSeverityError, got.MinSeverity)
	assert.JSONEq(t, string(original), string(got.Config), "nil config must keep the existing ciphertext")
}

func TestAlertChannelRepo_ListEnabled(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	r := repo.NewAlertChannelRepo(db, testKeyring())
	ctx := t.Context()

	enabled := &models.AlertChannel{
		Name: "list-enabled", Kind: models.AlertChannelKindWebhook,
		Config: json.RawMessage(`{"url":"https://e/x"}`), Enabled: true,
		MinSeverity: models.AlertSeverityWarn,
	}
	disabled := &models.AlertChannel{
		Name: "list-disabled", Kind: models.AlertChannelKindWebhook,
		Config: json.RawMessage(`{"url":"https://d/x"}`), Enabled: false,
		MinSeverity: models.AlertSeverityWarn,
	}
	require.NoError(t, r.Create(ctx, enabled))
	require.NoError(t, r.Create(ctx, disabled))
	defer func() {
		_ = r.Delete(ctx, enabled.ID)
		_ = r.Delete(ctx, disabled.ID)
	}()

	got, err := r.ListEnabled(ctx)
	require.NoError(t, err)
	ids := map[string]bool{}
	for _, c := range got {
		ids[c.ID.String()] = true
	}
	assert.True(t, ids[enabled.ID.String()], "enabled channel must surface")
	assert.False(t, ids[disabled.ID.String()], "disabled channel must NOT surface")
}
