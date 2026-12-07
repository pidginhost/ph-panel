package account_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/mailclient"
)

type mailClientSettingsBody struct {
	Data struct {
		Domain      string             `json:"domain"`
		MailRouting string             `json:"mail_routing"`
		Incoming    *mailclient.Server `json:"incoming"`
		Outgoing    *mailclient.Server `json:"outgoing"`
	} `json:"data"`
}

func TestMailClientSettingsMatchMailDiscovery(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	a := setupMailTestAccount(t)

	rec := doJSON(t, a.router, a.token, "GET", "/domains/"+a.domainID+"/mail-client-settings", "")
	requireStatus(t, rec, http.StatusOK)
	var got mailClientSettingsBody
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	want := mailclient.ForDomain(a.domainName)
	require.Equal(t, a.domainName, got.Data.Domain)
	require.Equal(t, "local", got.Data.MailRouting)
	require.Equal(t, &want.Incoming, got.Data.Incoming)
	require.Equal(t, &want.Outgoing, got.Data.Outgoing)
}

func TestMailClientSettingsForRemoteRoutingNameNoServers(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	a := setupMailTestAccount(t)
	requireStatus(t, doJSON(t, a.router, a.token, "PATCH", "/domains/"+a.domainID+"/mail-routing", `{"mail_routing":"remote"}`), http.StatusOK)

	rec := doJSON(t, a.router, a.token, "GET", "/domains/"+a.domainID+"/mail-client-settings", "")
	requireStatus(t, rec, http.StatusOK)
	var got mailClientSettingsBody
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	require.Equal(t, "remote", got.Data.MailRouting)
	require.Nil(t, got.Data.Incoming)
	require.Nil(t, got.Data.Outgoing)
}

func TestMailClientSettingsHideOtherAndRemovedDomains(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	a := setupMailTestAccount(t)
	otherDomainID, _ := createOtherAccount(t, a.db)
	removed := createAddonDomain(t, a.router, a.token)
	requireStatus(t, doJSON(t, a.router, a.token, "DELETE", "/domains/"+removed+"?keep_files=true", ""), http.StatusOK)

	for name, id := range map[string]string{"other account": otherDomainID, "removed": removed} {
		rec := doJSON(t, a.router, a.token, "GET", "/domains/"+id+"/mail-client-settings", "")
		require.Equal(t, http.StatusNotFound, rec.Code, "%s: %s", name, rec.Body.String())
	}
}
