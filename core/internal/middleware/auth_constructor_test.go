package middleware

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/auth"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// Production callers hold a *UserRepo, so an absent backend arrives as a
// typed nil. Both public constructors must reject it without panicking.
func TestSessionAuthenticatorsWithNilUserRepo(t *testing.T) {
	token, _ := issueSessionToken(t, uuid.New())
	var users *repo.UserRepo
	for name, mw := range map[string]func(http.Handler) http.Handler{
		"Authenticator":         Authenticator([]string{sessionTestSecret}, users, nil),
		"APITokenAuthenticator": APITokenAuthenticator(nil, users, []string{sessionTestSecret}, nil),
	} {
		t.Run(name, func(t *testing.T) {
			called := false
			require.NotPanics(t, func() {
				rec := serveSession(mw, token, func(http.ResponseWriter, *http.Request) {
					called = true
				})
				assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
				assert.Contains(t, rec.Body.String(), "auth backend unavailable")
			})
			assert.False(t, called, "missing user backend must not authorize a request")
		})
	}
}

func TestAPITokenAuthenticatorWithMissingBackend(t *testing.T) {
	token, _, err := auth.GenerateAPIToken()
	require.NoError(t, err)
	for _, tt := range []struct {
		name   string
		tokens *repo.APITokenRepo
		users  *repo.UserRepo
	}{
		{name: "both repositories missing"},
		{name: "token repository missing", users: repo.NewUserRepo(nil)},
		{name: "user repository missing", tokens: repo.NewAPITokenRepo(nil)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			mw := APITokenAuthenticator(tt.tokens, tt.users, []string{sessionTestSecret}, nil)
			called := false
			require.NotPanics(t, func() {
				rec := serveSession(mw, token, func(http.ResponseWriter, *http.Request) {
					called = true
				})
				assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
				assert.Contains(t, rec.Body.String(), "auth backend unavailable")
			})
			assert.False(t, called, "missing backend must not authorize an API token")
		})
	}
}
