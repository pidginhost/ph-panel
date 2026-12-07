package repo_test

import (
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/crypto"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// testHexKey is an all-zero 32-byte key used by the crypto package for
// deterministic encrypt/decrypt round-trips in tests. It is never used
// outside this file.
const testHexKey = "0000000000000000000000000000000000000000000000000000000000000000"

func TestPKIRepo_SaveLoad_RoundTrip(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	// Clean any prior state from other test runs.
	_, _ = db.Exec(`DELETE FROM pki_material WHERE kind = $1`, string(models.PKIKindCARoot))
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM pki_material WHERE kind = $1`, string(models.PKIKindCARoot)) })

	r := repo.NewPKIRepo(db, mustKeyring(testHexKey))

	now := time.Now().UTC().Truncate(time.Second)
	in := &models.PKIMaterial{
		Kind:       models.PKIKindCARoot,
		CertPEM:    []byte("-----BEGIN CERTIFICATE-----\nFAKE\n-----END CERTIFICATE-----\n"),
		PrivateKey: []byte("private-key-bytes"),
		NotBefore:  now,
		NotAfter:   now.Add(10 * 365 * 24 * time.Hour),
	}
	require.NoError(t, r.Save(t.Context(), in))

	out, err := r.Load(t.Context(), models.PKIKindCARoot)
	require.NoError(t, err)
	assert.Equal(t, in.Kind, out.Kind)
	assert.Equal(t, in.CertPEM, out.CertPEM)
	assert.Equal(t, in.PrivateKey, out.PrivateKey, "private key must round-trip through encrypt/decrypt")
	assert.WithinDuration(t, in.NotBefore, out.NotBefore, time.Second)
	assert.WithinDuration(t, in.NotAfter, out.NotAfter, time.Second)
}

func TestPKIRepo_Load_NotFound(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	_, _ = db.Exec(`DELETE FROM pki_material WHERE kind = $1`, string(models.PKIKindPanelCert))

	r := repo.NewPKIRepo(db, mustKeyring(testHexKey))
	_, err := r.Load(t.Context(), models.PKIKindPanelCert)
	require.Error(t, err)
	assert.True(t, errors.Is(err, repo.ErrPKINotFound))
}

func TestPKIRepo_Save_Upserts(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	_, _ = db.Exec(`DELETE FROM pki_material WHERE kind = $1`, string(models.PKIKindPanelCert))
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM pki_material WHERE kind = $1`, string(models.PKIKindPanelCert)) })

	r := repo.NewPKIRepo(db, mustKeyring(testHexKey))
	now := time.Now().UTC().Truncate(time.Second)

	first := &models.PKIMaterial{
		Kind:       models.PKIKindPanelCert,
		CertPEM:    []byte("first"),
		PrivateKey: []byte("first-key"),
		NotBefore:  now,
		NotAfter:   now.Add(time.Hour),
	}
	require.NoError(t, r.Save(t.Context(), first))

	second := &models.PKIMaterial{
		Kind:       models.PKIKindPanelCert,
		CertPEM:    []byte("second"),
		PrivateKey: []byte("second-key"),
		NotBefore:  now,
		NotAfter:   now.Add(2 * time.Hour),
	}
	require.NoError(t, r.Save(t.Context(), second))

	out, err := r.Load(t.Context(), models.PKIKindPanelCert)
	require.NoError(t, err)
	assert.Equal(t, []byte("second"), out.CertPEM)
	assert.Equal(t, []byte("second-key"), out.PrivateKey)
}

func TestPKIRepo_Load_RejectsBadKey(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	_, _ = db.Exec(`DELETE FROM pki_material WHERE kind = $1`, string(models.PKIKindCARoot))
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM pki_material WHERE kind = $1`, string(models.PKIKindCARoot)) })

	now := time.Now().UTC().Truncate(time.Second)
	goodRepo := repo.NewPKIRepo(db, mustKeyring(testHexKey))
	require.NoError(t, goodRepo.Save(t.Context(), &models.PKIMaterial{
		Kind:       models.PKIKindCARoot,
		CertPEM:    []byte("cert"),
		PrivateKey: []byte("secret"),
		NotBefore:  now,
		NotAfter:   now.Add(time.Hour),
	}))

	// A different encryption key must not decrypt the prior row.
	badKey := "1111111111111111111111111111111111111111111111111111111111111111"
	badRepo := repo.NewPKIRepo(db, mustKeyring(badKey))
	_, err := badRepo.Load(t.Context(), models.PKIKindCARoot)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "decrypt")
}

// TestPKIRepo_Load_DecryptsAfterKeyRotation proves the online
// ENCRYPTION_KEY rotation path: a row sealed under the old key stays
// readable once the panel restarts with the new key as primary and the
// old key as the previous fallback, but becomes unreadable after the
// previous key is dropped at the end of the rotation window.
func TestPKIRepo_Load_DecryptsAfterKeyRotation(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	_, _ = db.Exec(`DELETE FROM pki_material WHERE kind = $1`, string(models.PKIKindCARoot))
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM pki_material WHERE kind = $1`, string(models.PKIKindCARoot)) })

	const (
		oldKey = "0000000000000000000000000000000000000000000000000000000000000000"
		newKey = "2222222222222222222222222222222222222222222222222222222222222222"
	)
	now := time.Now().UTC().Truncate(time.Second)

	// Seal a row while oldKey is primary (pre-rotation panel).
	oldRepo := repo.NewPKIRepo(db, mustKeyring(oldKey))
	require.NoError(t, oldRepo.Save(t.Context(), &models.PKIMaterial{
		Kind:       models.PKIKindCARoot,
		CertPEM:    []byte("cert"),
		PrivateKey: []byte("ca-private-key"),
		NotBefore:  now,
		NotAfter:   now.Add(time.Hour),
	}))

	// Rotation window: new key primary, old key kept as previous.
	rotated, err := crypto.NewKeyring(newKey, oldKey)
	require.NoError(t, err)
	loaded, err := repo.NewPKIRepo(db, rotated).Load(t.Context(), models.PKIKindCARoot)
	require.NoError(t, err, "row sealed under the old key must decrypt via the previous-key fallback")
	assert.Equal(t, []byte("ca-private-key"), loaded.PrivateKey)

	// End of rotation: previous key dropped. The same row no longer decrypts
	// until it is rewritten under the new key.
	_, err = repo.NewPKIRepo(db, mustKeyring(newKey)).Load(t.Context(), models.PKIKindCARoot)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "decrypt")
}
