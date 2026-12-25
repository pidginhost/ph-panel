package middleware

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/auth"
	"github.com/pidginhost/ph-panel/core/internal/models"
)

type jwtUserFinder struct {
	user *models.User
	err  error
}

func (f jwtUserFinder) FindByID(context.Context, uuid.UUID) (*models.User, error) {
	return f.user, f.err
}

func (f jwtUserFinder) ResolveActor(context.Context, *auth.Actor, uuid.UUID) (*models.User, error) {
	return nil, f.err
}

func TestAPITokenAuthenticatorRejectsJWTForUnauthorizedUser(t *testing.T) {
	secret := "test-secret-that-is-long-enough"
	userID := uuid.New()
	token, err := auth.GenerateAccessToken(secret, time.Minute, userID, "stale@example.test", "stale", models.RoleAccount, 0)
	if err != nil {
		t.Fatalf("generate access token: %v", err)
	}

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
		t.Run(tt.name, func(t *testing.T) {
			handler := apiTokenAuthenticator(nil, jwtAuth{secrets: []string{secret}, users: tt.finder})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNoContent)
			}))
			req := httptest.NewRequest(http.MethodGet, "/api/account/profile", nil)
			req.Header.Set("Authorization", "Bearer "+token)
			rec := httptest.NewRecorder()

			handler.ServeHTTP(rec, req)

			if rec.Code != tt.want {
				t.Fatalf("status = %d, want %d", rec.Code, tt.want)
			}
		})
	}
}

func TestAPITokenAuthenticatorUsesCurrentJWTUserIdentity(t *testing.T) {
	secret := "test-secret-that-is-long-enough"
	userID := uuid.New()
	token, err := auth.GenerateAccessToken(secret, time.Minute, userID, "stale@example.test", "stale", models.RoleOwner, 0)
	if err != nil {
		t.Fatalf("generate access token: %v", err)
	}
	current := &models.User{
		ID:       userID,
		Email:    "current@example.test",
		Username: "current",
		Role:     models.RoleAccount,
		Status:   models.StatusActive,
	}

	handler := apiTokenAuthenticator(nil, jwtAuth{secrets: []string{secret}, users: jwtUserFinder{user: current}})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := RoleFromCtx(r.Context()); got != models.RoleAccount {
			t.Errorf("context role = %q, want current DB role %q", got, models.RoleAccount)
		}
		if got := EmailFromCtx(r.Context()); got != current.Email {
			t.Errorf("context email = %q, want %q", got, current.Email)
		}
		if got := UsernameFromCtx(r.Context()); got != current.Username {
			t.Errorf("context username = %q, want %q", got, current.Username)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	req := httptest.NewRequest(http.MethodGet, "/api/account/profile", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusNoContent)
	}
}
