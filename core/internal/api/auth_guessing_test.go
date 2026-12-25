package api

import (
	"bytes"
	"context"
	"encoding/json"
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
	"github.com/pidginhost/ph-panel/core/internal/impersonation"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// guessingRouter serves the real router without the coarse per-IP limiter,
// so only the login failure limit can refuse a guess.
func guessingRouter(t *testing.T, deps Deps) http.Handler {
	t.Helper()
	cfg := config.Load()
	cfg.JWTSecret = uuid.NewString()
	cfg.JWTSecretPrevious = ""
	cfg.IPRateLimitPerMinute = 0
	cfg.AdminPublicURL = "https://admin.example"
	cfg.AccountPublicURL = "https://account.example"
	hooks := NewShutdownHooks()
	deps.Config, deps.OnShutdown = cfg, hooks
	router := NewRouter(deps)
	t.Cleanup(hooks.Run)
	return router
}

func postJSON(t *testing.T, router http.Handler, path, ip, bearer string, body any) *httptest.ResponseRecorder {
	t.Helper()
	payload, err := json.Marshal(body)
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = ip + ":4000"
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

// Neither parallel requests nor a login to the guesser's own account may
// buy more guesses at someone else's password than the failure limit.
func TestAuthLogin_GuessLimitHolds_Integration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db, redis := skipIfNoServices(t)
	t.Cleanup(func() {
		require.NoError(t, redis.Close())
		require.NoError(t, db.Close())
	})
	router := guessingRouter(t, Deps{DB: db, Redis: redis})
	_, victim := seedUser(t, db, models.RoleOwner)
	_, own := seedUser(t, db, models.RoleReseller)

	guess := func(ip, username, password string) int {
		return postJSON(t, router, "/api/auth/login", ip, "", loginRequest{Username: username, Password: password}).Code
	}
	reset := func(ip string) {
		clean := func() {
			require.NoError(t, redis.ResetLoginFailures(context.Background(), ip, victim))
			require.NoError(t, redis.ResetLoginFailures(context.Background(), ip, own))
		}
		clean()
		t.Cleanup(clean)
	}

	t.Run("own login between guesses", func(t *testing.T) {
		const ip = "198.51.100.81"
		reset(ip)
		checked := 0
		for range 4 * loginMaxFailures {
			if guess(ip, victim, "wrong-password") == http.StatusUnauthorized {
				checked++
			}
			guess(ip, own, "testpass123")
		}
		require.Equal(t, loginMaxFailures, checked)
	})

	t.Run("exact username and shared address", func(t *testing.T) {
		const ip = "198.51.100.87"
		for _, name := range []string{strings.ToUpper(own), " " + own, own + " ", strings.Repeat("x", 10000), "bad\x00name"} {
			t.Cleanup(func() { require.NoError(t, redis.ResetLoginFailures(context.Background(), ip, name)) })
			require.Equal(t, http.StatusUnauthorized, guess(ip, name, uuid.NewString()))
		}
		require.Equal(t, http.StatusTooManyRequests, guess(ip, victim, uuid.NewString()))
		require.Equal(t, http.StatusRequestEntityTooLarge, guess(ip, strings.Repeat("x", 1<<20), uuid.NewString()))
	})

	t.Run("parallel guesses", func(t *testing.T) {
		const ip = "198.51.100.82"
		reset(ip)
		var wg sync.WaitGroup
		codes := make([]int, 40)
		for i := range codes {
			wg.Go(func() { codes[i] = guess(ip, victim, "wrong-password") })
		}
		wg.Wait()
		checked := 0
		for _, code := range codes {
			if code == http.StatusUnauthorized {
				checked++
			}
		}
		require.Equal(t, loginMaxFailures, checked)
	})
}

// An unknown username must cost the same password check as a known one, or
// the answer time tells which usernames exist.
func TestAuthLogin_UnknownUserCostsAPasswordCheck_Integration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db, redis := skipIfNoServices(t)
	t.Cleanup(func() {
		require.NoError(t, redis.Close())
		require.NoError(t, db.Close())
	})
	router := guessingRouter(t, Deps{DB: db, Redis: redis})
	_, known := seedUser(t, db, models.RoleOwner)
	const ip = "198.51.100.83"
	fastest := func(username string) time.Duration {
		best := time.Hour
		for range 3 {
			start := time.Now()
			rec := postJSON(t, router, "/api/auth/login", ip, "", loginRequest{Username: username, Password: "wrong-password"})
			best = min(best, time.Since(start))
			require.Equal(t, http.StatusUnauthorized, rec.Code)
			require.NoError(t, redis.ResetLoginFailures(t.Context(), ip, username))
		}
		return best
	}
	knownTime, unknownTime := fastest(known), fastest("nobody-"+uuid.NewString()[:8])
	require.Greater(t, unknownTime, knownTime/3, "known user %s, unknown user %s", knownTime, unknownTime)
}

// A tenant session an operator opened ends with the operator's own access.
func TestImpersonatedSessionEndsWithItsActor_Integration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db, redis := skipIfNoServices(t)
	t.Cleanup(func() {
		require.NoError(t, redis.Close())
		require.NoError(t, db.Close())
	})
	router := guessingRouter(t, Deps{DB: db, Redis: redis})
	const ip = "198.51.100.84"

	users := repo.NewUserRepo(db)
	mutate := func(query string) func(*testing.T, uuid.UUID) {
		return func(t *testing.T, id uuid.UUID) {
			_, err := db.Exec(query, id)
			require.NoError(t, err)
		}
	}
	restore := func(t *testing.T, id uuid.UUID) {
		user, err := users.UpdateReseller(t.Context(), id, repo.ResellerChange{Status: models.StatusActive})
		require.NoError(t, err)
		require.NotNil(t, user)
		require.Equal(t, models.StatusActive, user.Status)
	}
	for name, change := range map[string]func(*testing.T, uuid.UUID){
		"suspended":        mutate(`UPDATE users SET status='suspended' WHERE id=$1`),
		"deleted":          mutate(`UPDATE users SET status='deleted' WHERE id=$1`),
		"password changed": mutate(`UPDATE users SET session_version=session_version+1 WHERE id=$1`),
		"demoted":          mutate(`UPDATE users SET role='account' WHERE id=$1`),
		"lost the account": mutate(`UPDATE accounts SET reseller_id=user_id WHERE reseller_id=$1`),
		"reactivated after suspension": func(t *testing.T, id uuid.UUID) {
			_, err := users.UpdateReseller(t.Context(), id, repo.ResellerChange{Status: models.StatusSuspended})
			require.NoError(t, err)
			restore(t, id)
		},
		"restored after deletion": func(t *testing.T, id uuid.UUID) {
			actor, err := users.FindByID(t.Context(), id)
			require.NoError(t, err)
			require.NotNil(t, actor)
			actor.Status = models.StatusDeleted
			require.NoError(t, users.Update(t.Context(), actor))
			restore(t, id)
		},
	} {
		t.Run(name, func(t *testing.T) {
			actorID, _ := seedUser(t, db, models.RoleReseller)
			tenantID, _ := seedUser(t, db, models.RoleAccount)
			seedAccount(t, db, tenantID, actorID)
			t.Cleanup(func() { require.NoError(t, redis.RevokeAllSessions(context.Background(), tenantID)) })

			code, err := impersonation.Create(t.Context(), redis, auth.Actor{UserID: actorID}, tenantID, impersonation.DefaultTTL)
			require.NoError(t, err)
			rec := postJSON(t, router, "/api/auth/impersonation-handoff", ip, "", map[string]string{"code": code})
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			tokens := func(rec *httptest.ResponseRecorder) tokenResponse {
				var resp struct {
					Data tokenResponse `json:"data"`
				}
				require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
				return resp.Data
			}
			refresh := func(token string) *httptest.ResponseRecorder {
				return postJSON(t, router, "/api/auth/refresh", ip, "", refreshRequest{RefreshToken: token})
			}
			me := func(access string) int {
				req := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
				req.Header.Set("Authorization", "Bearer "+access)
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, req)
				return rec.Code
			}
			// The actor must survive a rotation.
			rec = refresh(tokens(rec).RefreshToken)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			session := tokens(rec)
			require.Equal(t, http.StatusOK, me(session.AccessToken))

			change(t, actorID)
			require.Equal(t, http.StatusUnauthorized, me(session.AccessToken))
			require.Equal(t, http.StatusUnauthorized, refresh(session.RefreshToken).Code)
		})
	}
}

func TestLoginRejectsOversizeBodyAfterObject(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader("{}"+strings.Repeat(" ", 1<<17)))
	rec := httptest.NewRecorder()
	new(AuthHandler).HandleLogin(rec, req)
	require.Equal(t, http.StatusRequestEntityTooLarge, rec.Code)
}
