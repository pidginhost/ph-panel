package api

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/auth"
	"github.com/pidginhost/ph-panel/core/internal/config"
	"github.com/pidginhost/ph-panel/core/internal/crypto"
	"github.com/pidginhost/ph-panel/core/internal/redis_store"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

func backupCodeLoginFixture(t *testing.T, db *sql.DB, redis *redis_store.Store) (*AuthHandler, uuid.UUID, string, []string) {
	t.Helper()
	userID, username := seedUser(t, db, "owner")
	keyring, err := crypto.NewKeyring(twoFactorTestKey, "")
	require.NoError(t, err)
	secrets := repo.NewTOTPSecretRepo(db, keyring)
	require.NoError(t, secrets.Set(t.Context(), userID, "JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP"))
	// Fixed, distinct codes make lost updates observable without random collisions.
	codes := []string{"12345678", "87654321", "11223344"}
	hashes := make([]string, len(codes))
	for i, code := range codes {
		hashes[i] = fmt.Sprintf("%x", sha256.Sum256([]byte(code)))
	}
	users := repo.NewUserRepo(db)
	require.NoError(t, users.EnableTOTP(t.Context(), userID, hashes))
	audit := service.NewAuditLogger(db)
	t.Cleanup(audit.Flush)
	h := NewAuthHandler(users, secrets, repo.NewAccountRepo(db), redis, config.Load(), audit)
	challenge := login(t, http.HandlerFunc(h.HandleLogin), username)
	require.True(t, challenge.Requires2FA)
	require.NotEmpty(t, challenge.ChallengeToken)
	return h, userID, challenge.ChallengeToken, codes
}

func requireBackupLoginTokens(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var response struct {
		Data tokenResponse `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &response))
	require.NotEmpty(t, response.Data.AccessToken)
	require.NotEmpty(t, response.Data.RefreshToken)
}

func TestTwoFactor_BackupCodeWriteFailure_Integration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	db, redis := twoFactorServices(t)
	h, userID, challenge, codes := backupCodeLoginFixture(t, db, redis)
	tx, err := db.BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true})
	require.NoError(t, err)
	defer func() { require.NoError(t, tx.Rollback()) }()
	h.users = repo.NewUserRepo(tx)
	body := map[string]string{"challenge_token": challenge, "code": codes[0]}

	// Reads succeed, but PostgreSQL refuses the consume. No auth token or
	// tracked session may be issued when the code could not be removed.
	rec := doJSON(t, http.HandlerFunc(h.HandleVerify2FA), http.MethodPost, "/api/auth/verify-2fa", "", body)
	require.Equal(t, http.StatusInternalServerError, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), "internal_error")
	require.NotContains(t, rec.Body.String(), "access_token")
	require.NotContains(t, rec.Body.String(), "refresh_token")
	sessions, err := redis.ListSessions(t.Context(), userID)
	require.NoError(t, err)
	require.Empty(t, sessions)

	h.users = repo.NewUserRepo(db)
	user, err := h.users.FindByID(t.Context(), userID)
	require.NoError(t, err)
	require.NotNil(t, user)
	require.Len(t, user.BackupCodes, len(codes))
	require.GreaterOrEqual(t, auth.VerifyBackupCode(codes[0], user.BackupCodes), 0)

	// Restoring writes lets the same challenge and code succeed exactly once.
	rec = doJSON(t, http.HandlerFunc(h.HandleVerify2FA), http.MethodPost, "/api/auth/verify-2fa", "", body)
	requireBackupLoginTokens(t, rec)
	rec = doJSON(t, http.HandlerFunc(h.HandleVerify2FA), http.MethodPost, "/api/auth/verify-2fa", "", body)
	require.Equal(t, http.StatusUnauthorized, rec.Code, rec.Body.String())
}

type backupCodeWriteBarrier struct {
	repo.DBTX
	ready   chan struct{}
	release chan struct{}
}

func (db *backupCodeWriteBarrier) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	if strings.Contains(query, "backup_codes") {
		db.ready <- struct{}{}
		select {
		case <-db.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return db.DBTX.ExecContext(ctx, query, args...)
}

func TestTwoFactor_DistinctBackupCodesConcurrent_Integration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	db, redis := twoFactorServices(t)
	h, userID, challenge, codes := backupCodeLoginFixture(t, db, redis)
	user, err := h.users.FindByID(t.Context(), userID)
	require.NoError(t, err)
	require.NotNil(t, user)
	secondChallenge, err := auth.GenerateTwoFactorToken(h.config.JWTSecret, userID, user.SessionVersion)
	require.NoError(t, err)
	challenges := []string{challenge, secondChallenge}
	barrier := &backupCodeWriteBarrier{DBTX: db, ready: make(chan struct{}, 2), release: make(chan struct{})}
	h.users = repo.NewUserRepo(barrier)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	var requests sync.WaitGroup
	t.Cleanup(func() {
		cancel()
		requests.Wait()
	})
	responses := make(chan *httptest.ResponseRecorder, 2)
	for i, code := range codes[:2] {
		req := httptest.NewRequest(http.MethodPost, "/api/auth/verify-2fa",
			strings.NewReader(fmt.Sprintf(`{"challenge_token":%q,"code":%q}`, challenges[i], code))).WithContext(ctx)
		requests.Add(1)
		go func() {
			defer requests.Done()
			rec := httptest.NewRecorder()
			h.HandleVerify2FA(rec, req)
			responses <- rec
		}()
	}
	// Both handlers must read the original code list before either write.
	// A read/modify/write implementation would restore one consumed code.
	for range 2 {
		select {
		case <-barrier.ready:
		case <-ctx.Done():
			t.Fatal("both requests did not reach the backup-code write")
		}
	}
	close(barrier.release)
	for range 2 {
		select {
		case rec := <-responses:
			requireBackupLoginTokens(t, rec)
		case <-ctx.Done():
			t.Fatal("backup-code requests did not complete")
		}
	}
	user, err = repo.NewUserRepo(db).FindByID(t.Context(), userID)
	require.NoError(t, err)
	require.NotNil(t, user)
	require.Len(t, user.BackupCodes, 1, "both consumed codes must remain removed")
	require.GreaterOrEqual(t, auth.VerifyBackupCode(codes[2], user.BackupCodes), 0, "the unused code must survive")

	h.users = repo.NewUserRepo(db)
	for _, code := range codes[:2] {
		rec := doJSON(t, http.HandlerFunc(h.HandleVerify2FA), http.MethodPost, "/api/auth/verify-2fa", "",
			map[string]string{"challenge_token": challenge, "code": code})
		require.Equal(t, http.StatusUnauthorized, rec.Code, rec.Body.String())
	}
}
