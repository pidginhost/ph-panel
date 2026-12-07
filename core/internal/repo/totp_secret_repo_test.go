package repo_test

import (
	"bytes"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pquerna/otp/totp"

	"github.com/pidginhost/ph-panel/core/internal/auth"
	"github.com/pidginhost/ph-panel/core/internal/crypto"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

const (
	totpTestKey      = "7a1e5c0b9d2f4e6a8c3b5d7f9e1a2c4b6d8f0e2a4c6b8d0f2e4a6c8b0d2f4e6a"
	totpTestOtherKey = "5b3d7f9e1a2c4b6d8f0e2a4c6b8d0f2e4a6c8b0d2f4e6a7a1e5c0b9d2f4e6a8c"
)

func totpTestKeyring(t *testing.T, key string) *crypto.Keyring {
	t.Helper()
	keyring, err := crypto.NewKeyring(key, "")
	if err != nil {
		t.Fatalf("build keyring: %v", err)
	}
	return keyring
}

// seedTOTPUser inserts a bare owner row. When legacySecret is non-empty it is
// written to the pre-encryption plaintext column, the state every install
// that enrolled 2FA before secrets were sealed is in.
func seedTOTPUser(t *testing.T, db *sql.DB, legacySecret string, enabled bool) uuid.UUID {
	t.Helper()
	id := uuid.New()
	name := "totp-" + id.String()[:8]
	var legacy any
	if legacySecret != "" {
		legacy = legacySecret
	}
	if _, err := db.Exec(`
		INSERT INTO users (id, email, username, password_hash, role, totp_secret, totp_enabled)
		VALUES ($1, $2, $3, 'x', 'owner', $4, $5)`,
		id, name+"@example.test", name, legacy, enabled,
	); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	return id
}

func deleteTOTPUser(db *sql.DB, id uuid.UUID) {
	_, _ = db.Exec(`DELETE FROM users WHERE id = $1`, id)
}

type storedTOTP struct {
	legacy sql.NullString
	sealed []byte
}

func readStoredTOTP(t *testing.T, db *sql.DB, id uuid.UUID) storedTOTP {
	t.Helper()
	var s storedTOTP
	if err := db.QueryRow(`SELECT totp_secret, totp_secret_enc FROM users WHERE id = $1`, id).
		Scan(&s.legacy, &s.sealed); err != nil {
		t.Fatalf("read stored totp: %v", err)
	}
	return s
}

func newTOTPSecret(t *testing.T) string {
	t.Helper()
	key, err := auth.GenerateTOTPKey("totp-test")
	if err != nil {
		t.Fatalf("generate totp key: %v", err)
	}
	return key.Secret()
}

// requireStoredSecret proves the user's stored secret is want: a fresh code
// generated from want is accepted.
func requireStoredSecret(t *testing.T, store *repo.TOTPSecretRepo, id uuid.UUID, want string, enabled bool) {
	t.Helper()
	code, err := totp.GenerateCode(want, time.Now())
	if err != nil {
		t.Fatalf("generate code: %v", err)
	}
	ok, err := store.VerifyCode(t.Context(), id, code, enabled)
	if err != nil || !ok {
		t.Fatalf("a code from the expected secret was not accepted: ok=%v err=%v", ok, err)
	}
}

func requireSealed(t *testing.T, s storedTOTP, key, want string) {
	t.Helper()
	if s.legacy.Valid {
		t.Fatal("plaintext totp_secret column still holds a value")
	}
	if len(s.sealed) == 0 {
		t.Fatal("totp_secret_enc is empty")
	}
	if bytes.Contains(s.sealed, []byte(want)) {
		t.Fatal("totp_secret_enc contains the plaintext secret")
	}
	plain, err := crypto.Decrypt(s.sealed, key)
	if err != nil {
		t.Fatalf("decrypt totp_secret_enc with the panel key: %v", err)
	}
	if string(plain) != want {
		t.Fatal("totp_secret_enc does not decrypt to the enrolled secret")
	}
}

func TestTOTPSecretRepo_SetSealsSecret(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck
	id := seedTOTPUser(t, db, "", false)
	defer deleteTOTPUser(db, id)

	store := repo.NewTOTPSecretRepo(db, totpTestKeyring(t, totpTestKey))
	secret := newTOTPSecret(t)
	if err := store.Set(t.Context(), id, secret); err != nil {
		t.Fatalf("set: %v", err)
	}

	requireSealed(t, readStoredTOTP(t, db, id), totpTestKey, secret)
	requireStoredSecret(t, store, id, secret, false)
}

func TestTOTPSecretRepo_SetReplacesLegacyPlaintext(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck
	id := seedTOTPUser(t, db, newTOTPSecret(t), false)
	defer deleteTOTPUser(db, id)

	store := repo.NewTOTPSecretRepo(db, totpTestKeyring(t, totpTestKey))
	secret := newTOTPSecret(t)
	if err := store.Set(t.Context(), id, secret); err != nil {
		t.Fatalf("set: %v", err)
	}
	requireSealed(t, readStoredTOTP(t, db, id), totpTestKey, secret)
}

func TestTOTPSecretRepo_SetRefusesWithoutKey(t *testing.T) {
	// The check runs before any query, so a nil DB proves nothing is
	// written: a plaintext write would panic on the nil handle.
	store := repo.NewTOTPSecretRepo(nil, totpTestKeyring(t, ""))
	err := store.Set(t.Context(), uuid.New(), "JBSWY3DPEHPK3PXP")
	if !errors.Is(err, repo.ErrTOTPEncryptionNotConfigured) {
		t.Fatalf("set without a key: got %v, want ErrTOTPEncryptionNotConfigured", err)
	}
}

func TestTOTPSecretRepo_VerifyCodeReadsLegacyPlaintext(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck
	secret := newTOTPSecret(t)
	id := seedTOTPUser(t, db, secret, true)
	defer deleteTOTPUser(db, id)

	requireStoredSecret(t, repo.NewTOTPSecretRepo(db, totpTestKeyring(t, totpTestKey)), id, secret, true)
}

func TestTOTPSecretRepo_VerifyCodeWithoutSecret(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck
	id := seedTOTPUser(t, db, "", false)
	defer deleteTOTPUser(db, id)

	store := repo.NewTOTPSecretRepo(db, totpTestKeyring(t, totpTestKey))
	for _, userID := range []uuid.UUID{id, uuid.New()} {
		ok, err := store.VerifyCode(t.Context(), userID, "123456", false)
		if !errors.Is(err, repo.ErrNoTOTPSecret) || ok {
			t.Fatalf("verify with no secret: ok=%v err=%v, want ErrNoTOTPSecret", ok, err)
		}
	}
}

func TestTOTPSecretRepo_VerifyCodeWrongKeyDoesNotLeak(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck
	id := seedTOTPUser(t, db, "", false)
	defer deleteTOTPUser(db, id)

	secret := newTOTPSecret(t)
	if err := repo.NewTOTPSecretRepo(db, totpTestKeyring(t, totpTestKey)).Set(t.Context(), id, secret); err != nil {
		t.Fatalf("set: %v", err)
	}
	code, err := totp.GenerateCode(secret, time.Now())
	if err != nil {
		t.Fatalf("generate code: %v", err)
	}
	ok, err := repo.NewTOTPSecretRepo(db, totpTestKeyring(t, totpTestOtherKey)).VerifyCode(t.Context(), id, code, false)
	if err == nil || ok || errors.Is(err, repo.ErrNoTOTPSecret) {
		t.Fatalf("verify with the wrong key: ok=%v err=%v, want an unseal error", ok, err)
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatal("decrypt error carries the secret")
	}
}

func TestTOTPSecretRepo_SealLegacyMigratesPlaintext(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	enabledSecret := newTOTPSecret(t)
	pendingSecret := newTOTPSecret(t)
	enabledID := seedTOTPUser(t, db, enabledSecret, true)
	defer deleteTOTPUser(db, enabledID)
	pendingID := seedTOTPUser(t, db, pendingSecret, false)
	defer deleteTOTPUser(db, pendingID)

	store := repo.NewTOTPSecretRepo(db, totpTestKeyring(t, totpTestKey))
	sealed, err := store.SealLegacy(t.Context())
	if err != nil {
		t.Fatalf("seal legacy: %v", err)
	}
	if sealed < 2 {
		t.Fatalf("seal legacy sealed %d rows, want at least the 2 seeded", sealed)
	}

	for id, secret := range map[uuid.UUID]string{enabledID: enabledSecret, pendingID: pendingSecret} {
		requireSealed(t, readStoredTOTP(t, db, id), totpTestKey, secret)
		requireStoredSecret(t, store, id, secret, id == enabledID)
	}

	again, err := store.SealLegacy(t.Context())
	if err != nil {
		t.Fatalf("second seal legacy: %v", err)
	}
	if again != 0 {
		t.Fatalf("second seal legacy sealed %d rows, want 0", again)
	}
}

func TestTOTPSecretRepo_SealLegacyWithoutKeyKeepsPlaintext(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck
	secret := newTOTPSecret(t)
	id := seedTOTPUser(t, db, secret, true)
	defer deleteTOTPUser(db, id)

	store := repo.NewTOTPSecretRepo(db, totpTestKeyring(t, ""))
	if _, err := store.SealLegacy(t.Context()); !errors.Is(err, repo.ErrTOTPEncryptionNotConfigured) {
		t.Fatalf("seal legacy without a key: got %v, want ErrTOTPEncryptionNotConfigured", err)
	}
	s := readStoredTOTP(t, db, id)
	if !s.legacy.Valid || s.legacy.String != secret || len(s.sealed) != 0 {
		t.Fatal("seal legacy without a key changed the stored secret")
	}
	requireStoredSecret(t, store, id, secret, true)
}

func TestUserRepo_DisableTOTPClearsSealedSecret(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck
	id := seedTOTPUser(t, db, "", false)
	defer deleteTOTPUser(db, id)

	store := repo.NewTOTPSecretRepo(db, totpTestKeyring(t, totpTestKey))
	if err := store.Set(t.Context(), id, newTOTPSecret(t)); err != nil {
		t.Fatalf("set: %v", err)
	}
	users := repo.NewUserRepo(db)
	if err := users.EnableTOTP(t.Context(), id, []string{"hash"}); err != nil {
		t.Fatalf("enable: %v", err)
	}
	if err := users.DisableTOTP(t.Context(), id); err != nil {
		t.Fatalf("disable: %v", err)
	}

	s := readStoredTOTP(t, db, id)
	if s.legacy.Valid || len(s.sealed) != 0 {
		t.Fatal("disable left a TOTP secret behind")
	}
	if ok, err := store.VerifyCode(t.Context(), id, "123456", true); !errors.Is(err, repo.ErrNoTOTPSecret) || ok {
		t.Fatalf("verify after disable: ok=%v err=%v, want ErrNoTOTPSecret", ok, err)
	}
}

func TestUserRepo_ConsumeBackupCodeIsSingleUse(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck
	id := seedTOTPUser(t, db, "", false)
	defer deleteTOTPUser(db, id)

	users := repo.NewUserRepo(db)
	ok, err := users.ConsumeBackupCode(t.Context(), id, auth.BackupCodeHash("12345678"))
	if err != nil || ok {
		t.Fatalf("consume with no codes stored: ok=%v err=%v", ok, err)
	}

	plain, hashed, err := auth.GenerateBackupCodes()
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	if err := users.EnableTOTP(t.Context(), id, hashed); err != nil {
		t.Fatalf("enable: %v", err)
	}

	ok, err = users.ConsumeBackupCode(t.Context(), id, auth.BackupCodeHash(plain[0]))
	if err != nil || !ok {
		t.Fatalf("first consume: ok=%v err=%v", ok, err)
	}
	ok, err = users.ConsumeBackupCode(t.Context(), id, auth.BackupCodeHash(plain[0]))
	if err != nil || ok {
		t.Fatalf("second consume of the same code: ok=%v err=%v", ok, err)
	}
	ok, err = users.ConsumeBackupCode(t.Context(), uuid.New(), auth.BackupCodeHash(plain[1]))
	if err != nil || ok {
		t.Fatalf("consume for another user: ok=%v err=%v", ok, err)
	}

	user, err := users.FindByID(t.Context(), id)
	if err != nil || user == nil {
		t.Fatalf("reload: %v", err)
	}
	if len(user.BackupCodes) != len(hashed)-1 || auth.VerifyBackupCode(plain[0], user.BackupCodes) >= 0 {
		t.Fatalf("stored codes after consuming one: %d left, used code present=%v",
			len(user.BackupCodes), auth.VerifyBackupCode(plain[0], user.BackupCodes) >= 0)
	}
	for _, code := range plain[1:] {
		if auth.VerifyBackupCode(code, user.BackupCodes) < 0 {
			t.Fatal("consuming one code removed another")
		}
	}
}
