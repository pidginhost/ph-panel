package admin

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// invalidTenantUsernames are names the agent refuses to create: system
// accounts, the distro-reserved prefixes, and names outside its charset.
var invalidTenantUsernames = []string{"root", "www-data", "mysql", "systemd-resolve", "_apt", "Bad Name", "1abc"}

// A zero Handler has no database, account service or audit logger, so the
// 422 proves the username is refused before anything is looked up or written.
func TestCreateAccountRejectsInvalidTenantUsername(t *testing.T) {
	h := &Handler{}
	for _, name := range invalidTenantUsernames {
		body, err := json.Marshal(map[string]string{
			"username": name, "email": "x@example.test", "password": "testpass123",
		})
		require.NoError(t, err)
		req := httptest.NewRequest(http.MethodPost, "/accounts", bytes.NewReader(body))
		rec := httptest.NewRecorder()
		h.CreateAccount(rec, req)
		require.Equal(t, http.StatusUnprocessableEntity, rec.Code, "username %q: %s", name, rec.Body.String())
		require.True(t, strings.Contains(rec.Body.String(), "username"), "username %q: %s", name, rec.Body.String())
	}
}
