package servicev1

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/staticsite"
)

func TestServiceTransferAtomic(t *testing.T) {
	f := newSiteFixture(t)
	f.ensure(t, "a", "same", 2)
	f.ensure(t, "b", "same", 2)
	path := "/accounts/a/sites/" + f.domain
	child := "/accounts/b/sites/sub." + f.domain
	f.call(t, "PUT", path, "{}", 200)
	f.call(t, "PUT", child, "{}", 200)
	body := `{"name":"release","expires_at":"` + time.Now().Add(time.Hour).UTC().Format(time.RFC3339) + `"}`
	tok := siteJSON(t, f.call(t, "POST", path+"/tokens", body, 201))
	dep := siteJSON(t, f.call(t, "POST", path+"/deploys", `{"size":12,"sha256":"`+strings.Repeat("a", 64)+`"}`, 201))
	id := uuid.MustParse(dep["id"].(string))
	transfer := "/accounts/a/transfer"
	f.call(t, "POST", transfer, `{"owner":"same"}`, 200)
	require.Equal(t, "domain_overlap", siteJSON(t, f.call(t, "POST", transfer, `{"owner":"next"}`, 409))["code"])
	require.Contains(t, f.call(t, "GET", path+"/tokens", "", 200).Body.String(), tok["id"])
	_, err := f.handler.deploys.Authorize(t.Context(), id, dep["ticket"].(string), true)
	require.NoError(t, err)
	f.call(t, "DELETE", child, "", 204)
	f.call(t, "POST", transfer, `{"owner":"next"}`, 200)
	require.JSONEq(t, "[]", f.call(t, "GET", path+"/tokens", "", 200).Body.String())
	_, err = f.handler.deploys.Authorize(t.Context(), id, dep["ticket"].(string), true)
	require.ErrorIs(t, err, staticsite.ErrInvalidTicket)
	domain, err := repo.NewDomainRepo(f.db).FindActiveByName(t.Context(), f.domain)
	require.NoError(t, err)
	tokenID := uuid.MustParse(tok["id"].(string))
	_, err = f.handler.sites.ActivateWithToken(t.Context(), domain, uuid.New(), &tokenID, false, nil)
	require.ErrorIs(t, err, staticsite.ErrInvalidIssuer)
	require.Equal(t, "failed", siteJSON(t, f.call(t, "GET", path+"/deploys/"+id.String(), "", 200))["state"])
	f.call(t, "DELETE", "/accounts/a", "{}", 202)
	require.Equal(t, "ref_used", siteJSON(t, f.call(t, "POST", transfer, `{"owner":"same"}`, 409))["code"])
}

func TestServiceAccountRequests(t *testing.T) {
	f := newSiteFixture(t)
	for _, b := range []string{"null", "{}{}", "[]", `{"owner":"x"}`, strings.Repeat(" ", 65537)} {
		f.call(t, "POST", "/accounts/x/activate", b, 400)
	}
	require.Equal(t, "not_found", siteJSON(t, f.call(t, "GET", "/accounts/x/unknown", "", 404))["code"])
	require.Equal(t, "account_not_found", siteJSON(t, f.call(t, "GET", "/accounts/x", "", 404))["code"])
	f.ensure(t, "x", "owner", 2)
	require.Nil(t, siteJSON(t, f.call(t, "GET", "/accounts/x", "", 200))["node"].(map[string]any)["ipv6"])
	path := "/accounts/x/sites/" + f.domain
	f.call(t, "PUT", path, "{}", 200)
	f.call(t, "PUT", "/accounts/x/sites/sub."+f.domain, "{}", 200)
	f.call(t, "PUT", "/accounts/x/limits", `{"sites":1,"disk_mb":10,"bandwidth_mb":100}`, 202)
	dep := `{"size":12,"sha256":"` + strings.Repeat("a", 64) + `"}`
	require.Equal(t, "site_limit", siteJSON(t, f.call(t, "POST", path+"/deploys", dep, 409))["code"])
	f.call(t, "PUT", "/accounts/x/limits", `{"sites":2,"disk_mb":10,"bandwidth_mb":100}`, 202)
	f.call(t, "POST", path+"/deploys", dep, 201)
}
