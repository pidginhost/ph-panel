package account_test

import (
	"context"
	"net/http"
	"strconv"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/api/account"
	"github.com/pidginhost/ph-panel/core/internal/config"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// recordTXT answers TXT lookups from a fixed map.
type recordTXT struct {
	mu      sync.Mutex
	records map[string][]string
}

func (r *recordTXT) LookupTXT(_ context.Context, name string) ([]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.records[name], nil
}

// newOwnershipEnv is newNameserverEnv with ownership verification on and
// the account's main domain not yet verified.
func newOwnershipEnv(t *testing.T) (*nameserverEnv, *recordTXT) {
	t.Helper()
	env := newNameserverEnv(t)
	txt := &recordTXT{records: map[string][]string{}}
	delegation := service.NewDelegationService(env.db, env.checker, nil).
		WithOwnership(service.NewDomainNamePolicy(env.db, nil), txt, service.NewEventDispatcher())
	t.Cleanup(delegation.Close)
	r := chi.NewRouter()
	r.Use(mw.APITokenAuthenticator(repo.NewAPITokenRepo(env.db), repo.NewUserRepo(env.db), []string{testSecret}, nil))
	r.Use(mw.RequireRole(models.RoleAccount))
	r.Use(mw.AccountScope(env.db))
	account.NewHandler(env.db, config.Load(), service.NewAuditLogger(env.db), service.NewEventDispatcher(), nil).
		WithDelegation(delegation).
		Routes(r)
	env.router = r
	_, err := env.db.Exec(`UPDATE domains SET ownership_verified_at = NULL, ownership_verified_via = NULL WHERE id = $1`, env.domainID)
	require.NoError(t, err)
	return env, txt
}

func TestAccountOwnershipTXTCheck(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	useFleetNameservers(t)
	env, txt := newOwnershipEnv(t)
	path := "/domains/" + env.domainID + "/ownership"

	code, _, body, raw := env.do(t, http.MethodGet, path)
	require.Equal(t, http.StatusOK, code, raw)
	view := body["data"].(map[string]any)
	require.Equal(t, false, view["verified"])
	require.Equal(t, "", view["via"])
	name, value := view["txt_name"].(string), view["txt_value"].(string)
	require.Equal(t, "_phpanel-verify."+view["name"].(string), name)
	require.Regexp(t, `^phpanel-verify=[0-9a-f]{32}$`, value)

	code, _, body, raw = env.do(t, http.MethodPost, path+"/check")
	require.Equal(t, http.StatusOK, code, raw)
	require.Equal(t, false, body["data"].(map[string]any)["verified"])

	txt.mu.Lock()
	txt.records[name] = []string{value}
	txt.mu.Unlock()
	code, header, body, raw := env.do(t, http.MethodPost, path+"/check")
	require.Equal(t, http.StatusTooManyRequests, code, raw)
	retry, err := strconv.Atoi(header.Get("Retry-After"))
	require.NoError(t, err)
	require.Positive(t, retry)
	require.Equal(t, false, body["data"].(map[string]any)["verified"])

	_, err = env.db.Exec(`UPDATE domain_delegation_checks SET manual_checked_at = NULL WHERE domain_id = $1`, env.domainID)
	require.NoError(t, err)
	code, _, body, raw = env.do(t, http.MethodPost, path+"/check")
	require.Equal(t, http.StatusOK, code, raw)
	view = body["data"].(map[string]any)
	require.Equal(t, true, view["verified"])
	require.Equal(t, models.OwnershipViaTXT, view["via"])
	require.NotNil(t, view["verified_at"])
}

func TestAccountOwnershipForeignDomainIsNotFound(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	useFleetNameservers(t)
	env, _ := newOwnershipEnv(t)
	other, _ := newOwnershipEnv(t)
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		path := "/domains/" + other.domainID + "/ownership"
		if method == http.MethodPost {
			path += "/check"
		}
		code, _, _, raw := env.do(t, method, path)
		require.Equal(t, http.StatusNotFound, code, raw)
		require.JSONEq(t, `{"error":"domain_not_found"}`, raw)
		require.NotContains(t, raw, "phpanel-verify")
	}
	code, _, _, raw := env.do(t, http.MethodGet, "/domains/not-a-uuid/ownership")
	require.Equal(t, http.StatusBadRequest, code, raw)
}
