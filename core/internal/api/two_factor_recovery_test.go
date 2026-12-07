package api

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/auth"
	"github.com/pidginhost/ph-panel/core/internal/crypto"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

func TestTwoFactor_BackupRecoveryWithoutDecryption_Integration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	for name, encryptionKey := range map[string]string{"missing_key": "", "wrong_key": strings.Repeat("ab", 32)} {
		t.Run(name, func(t *testing.T) {
			db, redis := twoFactorServices(t)
			userID, username, secret := enrolTOTPUser(t, db)
			plain, hashed, err := auth.GenerateBackupCodes()
			require.NoError(t, err)
			require.NoError(t, repo.NewUserRepo(db).SetBackupCodes(t.Context(), userID, hashed))
			router := twoFactorRouter(t, db, redis, encryptionKey)

			rec := verifySecondFactor(t, router, username, plain[0])
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.NotContains(t, rec.Body.String(), secret)
			access := accessToken(t, rec)
			rec = verifySecondFactor(t, router, username, plain[0])
			require.Equal(t, http.StatusUnauthorized, rec.Code, "a recovery code must remain single-use without the key")

			rec = doJSON(t, router, http.MethodPost, "/api/auth/2fa/disable", access, map[string]string{"code": plain[1]})
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			user, err := repo.NewUserRepo(db).FindByID(t.Context(), userID)
			require.NoError(t, err)
			require.False(t, user.TOTPEnabled)
			require.Empty(t, user.BackupCodes)
			legacy, sealed := storedTOTPColumns(t, db, userID)
			require.False(t, legacy.Valid)
			require.Empty(t, sealed)
		})
	}
}

// afterUserReadDB lets another request consume a backup code after this
// request has read its user snapshot, before it verifies the second factor.
type afterUserReadDB struct {
	repo.DBTX
	afterRead func()
	once      sync.Once
}

func (db *afterUserReadDB) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	row := db.DBTX.QueryRowContext(ctx, query, args...)
	if strings.Contains(query, "session_version") {
		db.once.Do(db.afterRead)
	}
	return row
}

func TestTwoFactor_DisableRejectsConsumedBackupSnapshot_Integration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	db, redis := twoFactorServices(t)
	userID, _, _ := enrolTOTPUser(t, db)
	plain, hashed, err := auth.GenerateBackupCodes()
	require.NoError(t, err)
	users := repo.NewUserRepo(db)
	require.NoError(t, users.SetBackupCodes(t.Context(), userID, hashed))
	interleaved := &afterUserReadDB{DBTX: db, afterRead: func() {
		consumed, err := users.ConsumeBackupCode(t.Context(), userID, auth.BackupCodeHash(plain[0]))
		require.NoError(t, err)
		require.True(t, consumed)
	}}
	keyring, err := crypto.NewKeyring(twoFactorTestKey, "")
	require.NoError(t, err)
	audit := service.NewAuditLogger(db)
	t.Cleanup(audit.Flush)
	h := NewTwoFactorHandler(repo.NewUserRepo(interleaved), repo.NewTOTPSecretRepo(db, keyring), redis, audit)
	req := httptest.NewRequest(http.MethodPost, "/api/auth/2fa/disable", strings.NewReader(`{"code":"`+plain[0]+`"}`))
	req = req.WithContext(context.WithValue(req.Context(), mw.CtxUserID, userID))
	rec := httptest.NewRecorder()
	h.HandleDisable(rec, req)
	require.Equal(t, http.StatusUnauthorized, rec.Code, rec.Body.String())
	user, err := users.FindByID(t.Context(), userID)
	require.NoError(t, err)
	require.True(t, user.TOTPEnabled, "a backup code consumed by another request must not disable 2FA")
}

type afterTOTPWriteDB struct {
	repo.DBTX
	afterWrite func()
	once       sync.Once
}

func (db *afterTOTPWriteDB) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	result, err := db.DBTX.ExecContext(ctx, query, args...)
	if err == nil && strings.Contains(query, "totp_last_step") {
		db.once.Do(db.afterWrite)
	}
	return result, err
}

// Interleave another enrolment immediately after the code is consumed. A
// management operation must never apply its already-verified code to that
// replacement secret or its backup codes.
func TestTwoFactor_ManagementBindsVerifiedSecret_Integration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	for _, action := range []string{"enable", "disable", "backup-codes"} {
		t.Run(action, func(t *testing.T) {
			db, redis := twoFactorServices(t)
			userID, _, secret := enrolTOTPUser(t, db)
			users := repo.NewUserRepo(db)
			keyring, err := crypto.NewKeyring(twoFactorTestKey, "")
			require.NoError(t, err)
			secrets := repo.NewTOTPSecretRepo(db, keyring)
			if action == "enable" {
				require.NoError(t, users.DisableTOTP(t.Context(), userID))
				require.NoError(t, secrets.Set(t.Context(), userID, secret))
			}
			const replacement = "KRSXG5DSNFXGOIDB"
			_, replacementHashes, err := auth.GenerateBackupCodes()
			require.NoError(t, err)
			interleavedWrite := false
			interleaved := &afterTOTPWriteDB{DBTX: db, afterWrite: func() {
				interleavedWrite = true
				if action == "enable" {
					// A setup racing the enable is refused once enable commits.
					setErr := secrets.Set(t.Context(), userID, replacement)
					if setErr != nil {
						require.ErrorIs(t, setErr, repo.ErrTOTPAlreadyEnabled)
						user, err := users.FindByID(t.Context(), userID)
						require.NoError(t, err)
						require.True(t, user.TOTPEnabled)
					}
					return
				}
				require.NoError(t, users.DisableTOTP(t.Context(), userID))
				require.NoError(t, secrets.Set(t.Context(), userID, replacement))
				require.NoError(t, users.EnableTOTP(t.Context(), userID, replacementHashes))
			}}
			audit := service.NewAuditLogger(db)
			t.Cleanup(audit.Flush)
			h := NewTwoFactorHandler(users, repo.NewTOTPSecretRepo(interleaved, keyring), redis, audit)
			req := httptest.NewRequest(http.MethodPost, "/api/auth/2fa/"+action, strings.NewReader(`{"code":"`+stepCode(t, secret, 0)+`"}`))
			req = req.WithContext(context.WithValue(req.Context(), mw.CtxUserID, userID))
			rec := httptest.NewRecorder()
			switch action {
			case "enable":
				h.HandleEnable(rec, req)
			case "disable":
				h.HandleDisable(rec, req)
			case "backup-codes":
				h.HandleRegenerateBackupCodes(rec, req)
			}
			require.True(t, interleavedWrite, "the test must exercise the concurrent enrolment")
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			user, err := users.FindByID(t.Context(), userID)
			require.NoError(t, err)
			require.True(t, user.TOTPEnabled)
			_, sealed := storedTOTPColumns(t, db, userID)
			plaintext, err := keyring.Decrypt(sealed)
			require.NoError(t, err)
			if action == "enable" {
				require.Equal(t, secret, string(plaintext), "enable must commit the secret whose code was verified")
			} else {
				require.Equal(t, replacement, string(plaintext))
				require.Equal(t, replacementHashes, []string(user.BackupCodes), "a stale operation must not overwrite the new enrolment")
			}
		})
	}
}
