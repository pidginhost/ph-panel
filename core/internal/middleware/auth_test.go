package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/auth"
	"github.com/pidginhost/ph-panel/core/internal/models"
)

const testSecret = "test-secret-key"

func TestAuthenticator_ValidToken(t *testing.T) {
	userID := uuid.New()
	token, _ := auth.GenerateAccessToken(testSecret, 15*time.Minute, userID, "test@x.com", "testuser", "owner", 0)
	// Authenticator always re-reads the user; a nil repository fails closed.
	users := jwtUserFinder{user: &models.User{ID: userID, Role: "owner", Status: models.StatusActive}}

	handler := jwtAuthenticator(jwtAuth{secrets: []string{testSecret}, users: users})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotID := UserIDFromCtx(r.Context())
		gotRole := RoleFromCtx(r.Context())
		if gotID != userID {
			t.Errorf("user_id = %v, want %v", gotID, userID)
		}
		if gotRole != "owner" {
			t.Errorf("role = %v, want owner", gotRole)
		}
		w.WriteHeader(200)
	}))

	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != 200 {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestAuthenticator_MissingToken(t *testing.T) {
	handler := Authenticator([]string{testSecret}, nil, nil)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("should not reach handler")
	}))

	req := httptest.NewRequest("GET", "/", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != 401 {
		t.Fatalf("expected 401, got %d", rec.Code)
	}
}

func TestAuthenticator_ExpiredToken(t *testing.T) {
	userID := uuid.New()
	token, _ := auth.GenerateAccessToken(testSecret, -1*time.Second, userID, "x@x.com", "x", "owner", 0)

	handler := Authenticator([]string{testSecret}, nil, nil)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("should not reach handler")
	}))

	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != 401 {
		t.Fatalf("expected 401, got %d", rec.Code)
	}
}

func TestAuthenticator_InvalidToken(t *testing.T) {
	handler := Authenticator([]string{testSecret}, nil, nil)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("should not reach handler")
	}))

	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Authorization", "Bearer garbage.token.here")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != 401 {
		t.Fatalf("expected 401, got %d", rec.Code)
	}
}

func TestAuthenticator_WrongSecret(t *testing.T) {
	userID := uuid.New()
	token, _ := auth.GenerateAccessToken("other-secret", 15*time.Minute, userID, "x@x.com", "x", "owner", 0)

	handler := Authenticator([]string{testSecret}, nil, nil)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("should not reach handler")
	}))

	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != 401 {
		t.Fatalf("expected 401, got %d", rec.Code)
	}
}
