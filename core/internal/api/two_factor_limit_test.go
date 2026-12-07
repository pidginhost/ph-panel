package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
)

func TestTwoFactor_ConcurrentRoutesShareLimit_Integration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db, redis := twoFactorServices(t)
	h, userID, challenge, _ := backupCodeLoginFixture(t, db, redis)
	management := NewTwoFactorHandler(h.users, h.totp, redis, h.audit)
	handlers := []http.HandlerFunc{h.HandleVerify2FA, management.HandleDisable, management.HandleRegenerateBackupCodes}
	const concurrent = 18
	start := make(chan struct{})
	responses := make(chan *httptest.ResponseRecorder, concurrent)
	var pending sync.WaitGroup
	for i := range concurrent {
		handler := handlers[i%len(handlers)]
		// An invalid format cannot become a valid code across a clock boundary.
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"challenge_token":"`+challenge+`","code":"invalid"}`))
		req = req.WithContext(context.WithValue(t.Context(), mw.CtxUserID, userID))
		pending.Go(func() {
			<-start
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			responses <- rec
		})
	}
	close(start)
	pending.Wait()
	close(responses)
	checked, limited := 0, 0
	for rec := range responses {
		switch rec.Code {
		case http.StatusUnauthorized:
			checked++
			require.Contains(t, rec.Body.String(), "invalid_2fa_code")
		case http.StatusTooManyRequests:
			limited++
			require.Contains(t, rec.Body.String(), "too_many_2fa_attempts")
			require.Equal(t, strconv.Itoa(int(twoFactorAttemptWindow.Seconds())), rec.Header().Get("Retry-After"))
		default:
			t.Fatalf("unexpected status: %d", rec.Code)
		}
	}
	require.Equal(t, twoFactorMaxAttempts, checked)
	require.Equal(t, concurrent-twoFactorMaxAttempts, limited)
}

func TestTwoFactor_LimiterFailurePreservesProof_Integration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db, redis := twoFactorServices(t)
	h, userID, challenge, codes := backupCodeLoginFixture(t, db, redis)
	management := NewTwoFactorHandler(h.users, h.totp, redis, h.audit)
	before, err := h.users.FindByID(t.Context(), userID)
	require.NoError(t, err)
	require.NotNil(t, before)
	require.NoError(t, redis.Close())
	for _, handler := range []http.HandlerFunc{h.HandleVerify2FA, management.HandleDisable, management.HandleRegenerateBackupCodes} {
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"challenge_token":"`+challenge+`","code":"`+codes[0]+`"}`))
		req = req.WithContext(context.WithValue(t.Context(), mw.CtxUserID, userID))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		require.Equal(t, http.StatusServiceUnavailable, rec.Code)
		require.Contains(t, rec.Body.String(), "2fa_check_unavailable")
		require.NotContains(t, rec.Body.String(), "access_token")
		require.NotContains(t, rec.Body.String(), "backup_codes")
	}
	after, err := h.users.FindByID(t.Context(), userID)
	require.NoError(t, err)
	require.NotNil(t, after)
	require.True(t, after.TOTPEnabled)
	require.Equal(t, before.BackupCodes, after.BackupCodes)
}
