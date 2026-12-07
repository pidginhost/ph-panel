package appinit

import (
	"database/sql"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/crypto"
)

func TestConnectDBSealsLegacyTOTP(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		t.Skip("skipping integration test: DATABASE_URL is unset")
	}
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	require.NoError(t, db.PingContext(t.Context()))
	const secret = "JBSWY3DPEHPK3PXP"
	const key = "3c5e7a9b1d2f4a6c8e0b2d4f6a8c0e2b4d6f8a0c2e4b6d8f0a2c4e6b8d0f2a4c"
	id := uuid.New()
	_, err = db.ExecContext(t.Context(), `INSERT INTO users (id, email, username, password_hash, role, totp_secret, totp_enabled)
		VALUES ($1, $2, $2, 'x', 'owner', $3, true)`, id, id.String(), secret)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := db.Exec(`DELETE FROM users WHERE id=$1`, id)
		require.NoError(t, err)
	})
	connected, err := ConnectDB(&Config{DatabaseURL: dsn, EncryptionKey: key})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, connected.Close()) })
	var legacy sql.NullString
	var sealed []byte
	require.NoError(t, connected.QueryRowContext(t.Context(), `SELECT totp_secret, totp_secret_enc FROM users WHERE id=$1`, id).Scan(&legacy, &sealed))
	require.False(t, legacy.Valid, "combined-server startup must clear plaintext secrets")
	plaintext, err := crypto.Decrypt(sealed, key)
	require.NoError(t, err)
	require.Equal(t, secret, string(plaintext))
}
