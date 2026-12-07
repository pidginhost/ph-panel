package middleware

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/auth"
	"github.com/pidginhost/ph-panel/core/internal/models"
)

const sessionTestSecret = "session-test-secret-long-enough"

type stubBlocklist struct {
	blocked map[string]bool
	err     error
}

// A password change invalidates tokens through the database session
// version, independently of Redis. While Redis is down a stale token is
// still refused as revoked; a current one gets 503 because its revocation
// cannot be checked.
func TestSessionAuthenticatorsCheckSessionVersion(t *testing.T) {
	user := activeUser(uuid.New())
	user.SessionVersion = 2
	for redisName, blocklist := range map[string]stubBlocklist{
		"redis_up":   {},
		"redis_down": {err: errors.New("Redis unavailable")},
	} {
		for _, version := range []int64{0, 1, 2, 3} {
			token, err := auth.GenerateAccessToken(sessionTestSecret, time.Minute, user.ID, user.Email, user.Username, user.Role, version)
			require.NoError(t, err)
			a := jwtAuth{secrets: []string{sessionTestSecret}, users: jwtUserFinder{user: user}, blocklist: blocklist}
			for name, middleware := range sessionAuthenticators(a) {
				t.Run(fmt.Sprintf("%s/%s/version_%d", name, redisName, version), func(t *testing.T) {
					called := false
					rec := serveSession(middleware, token, func(w http.ResponseWriter, r *http.Request) {
						called = true
						require.Equal(t, user.SessionVersion, SessionVersionFromCtx(r.Context()))
						w.WriteHeader(http.StatusNoContent)
					})
					switch {
					case version != user.SessionVersion:
						require.False(t, called)
						require.Equal(t, http.StatusUnauthorized, rec.Code)
					case blocklist.err != nil:
						require.False(t, called)
						require.Equal(t, http.StatusServiceUnavailable, rec.Code)
					default:
						require.True(t, called)
						require.Equal(t, http.StatusNoContent, rec.Code)
					}
				})
			}
		}
	}
}

func (b stubBlocklist) IsAccessTokenBlocked(_ context.Context, _ uuid.UUID, jti string) (bool, error) {
	if b.err != nil {
		return false, b.err
	}
	return b.blocked[jti], nil
}

// sessionAuthenticators returns every middleware that accepts a browser
// session. Each must hold the session to the same checks, so every test
// here runs against all of them.
func sessionAuthenticators(a jwtAuth) map[string]func(http.Handler) http.Handler {
	return map[string]func(http.Handler) http.Handler{
		"Authenticator":         jwtAuthenticator(a),
		"APITokenAuthenticator": apiTokenAuthenticator(nil, a),
	}
}

func issueSessionToken(t *testing.T, userID uuid.UUID) (string, *auth.Claims) {
	t.Helper()
	token, err := auth.GenerateAccessToken(sessionTestSecret, time.Minute, userID, "stale@example.test", "stale", models.RoleOwner, 0)
	if err != nil {
		t.Fatalf("generate access token: %v", err)
	}
	claims, err := auth.ValidateAccessToken(sessionTestSecret, token)
	if err != nil {
		t.Fatalf("validate access token: %v", err)
	}
	return token, claims
}

func serveSession(mw func(http.Handler) http.Handler, token string, next http.HandlerFunc) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/api/account/profile", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	mw(next).ServeHTTP(rec, req)
	return rec
}

func activeUser(id uuid.UUID) *models.User {
	return &models.User{
		ID:       id,
		Email:    "current@example.test",
		Username: "current",
		Role:     models.RoleAccount,
		Status:   models.StatusActive,
	}
}

func TestSessionAuthenticatorsRefuseRevokedToken(t *testing.T) {
	userID := uuid.New()
	token, claims := issueSessionToken(t, userID)
	a := jwtAuth{
		secrets:   []string{sessionTestSecret},
		users:     jwtUserFinder{user: activeUser(userID)},
		blocklist: stubBlocklist{blocked: map[string]bool{claims.ID: true}},
	}

	for name, mw := range sessionAuthenticators(a) {
		t.Run(name, func(t *testing.T) {
			rec := serveSession(mw, token, func(http.ResponseWriter, *http.Request) {
				t.Fatal("revoked token reached the handler")
			})
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want %d", rec.Code, http.StatusUnauthorized)
			}
			if !strings.Contains(rec.Body.String(), "token revoked") {
				t.Fatalf("body = %q, want token revoked", rec.Body.String())
			}
		})
	}
}

func TestSessionAuthenticatorsSetSessionContext(t *testing.T) {
	userID := uuid.New()
	token, claims := issueSessionToken(t, userID)
	current := activeUser(userID)
	a := jwtAuth{
		secrets:   []string{sessionTestSecret},
		users:     jwtUserFinder{user: current},
		blocklist: stubBlocklist{},
	}

	for name, mw := range sessionAuthenticators(a) {
		t.Run(name, func(t *testing.T) {
			rec := serveSession(mw, token, func(w http.ResponseWriter, r *http.Request) {
				ctx := r.Context()
				if got := UserIDFromCtx(ctx); got != userID {
					t.Errorf("user id = %v, want %v", got, userID)
				}
				if got := JTIFromCtx(ctx); got == "" || got != claims.ID {
					t.Errorf("jti = %q, want %q", got, claims.ID)
				}
				exp, _ := ctx.Value(CtxExpiresAt).(*jwt.NumericDate)
				if exp == nil || !exp.Equal(claims.ExpiresAt.Time) {
					t.Errorf("expires at = %v, want %v", exp, claims.ExpiresAt)
				}
				if got := AuthMethodFromCtx(ctx); got != AuthMethodJWT {
					t.Errorf("auth method = %q, want %q", got, AuthMethodJWT)
				}
				if got := RoleFromCtx(ctx); got != current.Role {
					t.Errorf("role = %q, want current DB role %q", got, current.Role)
				}
				if got := EmailFromCtx(ctx); got != current.Email {
					t.Errorf("email = %q, want current DB email %q", got, current.Email)
				}
				if got := UsernameFromCtx(ctx); got != current.Username {
					t.Errorf("username = %q, want current DB username %q", got, current.Username)
				}
				w.WriteHeader(http.StatusNoContent)
			})
			if rec.Code != http.StatusNoContent {
				t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusNoContent, rec.Body.String())
			}
		})
	}
}

// A failed revocation check must not revive a session that has ended.
func TestSessionAuthenticatorsRefuseTokenWhenBlocklistUnavailable(t *testing.T) {
	userID := uuid.New()
	token, _ := issueSessionToken(t, userID)
	a := jwtAuth{
		secrets:   []string{sessionTestSecret},
		users:     jwtUserFinder{user: activeUser(userID)},
		blocklist: stubBlocklist{err: errors.New("redis: connection refused")},
	}

	for name, mw := range sessionAuthenticators(a) {
		t.Run(name, func(t *testing.T) {
			rec := serveSession(mw, token, func(http.ResponseWriter, *http.Request) {
				t.Fatal("unchecked token reached the handler")
			})
			if rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusServiceUnavailable, rec.Body.String())
			}
		})
	}
}

func TestSessionAuthenticatorsRefuseUnauthorizedUser(t *testing.T) {
	userID := uuid.New()
	token, _ := issueSessionToken(t, userID)

	tests := []struct {
		name   string
		finder userFinder
		want   int
	}{
		{name: "missing repository", finder: nil, want: http.StatusServiceUnavailable},
		{name: "lookup failure", finder: jwtUserFinder{err: errors.New("database unavailable")}, want: http.StatusServiceUnavailable},
		{name: "deleted user", finder: jwtUserFinder{}, want: http.StatusUnauthorized},
		{name: "suspended user", finder: jwtUserFinder{user: &models.User{ID: userID, Status: models.StatusSuspended}}, want: http.StatusUnauthorized},
	}
	for _, tt := range tests {
		a := jwtAuth{secrets: []string{sessionTestSecret}, users: tt.finder, blocklist: stubBlocklist{}}
		for name, mw := range sessionAuthenticators(a) {
			t.Run(tt.name+"/"+name, func(t *testing.T) {
				rec := serveSession(mw, token, func(http.ResponseWriter, *http.Request) {
					t.Fatal("unauthorized user reached the handler")
				})
				if rec.Code != tt.want {
					t.Fatalf("status = %d, want %d", rec.Code, tt.want)
				}
			})
		}
	}
}
