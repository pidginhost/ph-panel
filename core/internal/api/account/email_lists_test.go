package account_test

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"sort"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func domainNameByID(t *testing.T, db *sql.DB, id string) string {
	t.Helper()
	var name string
	require.NoError(t, db.QueryRowContext(t.Context(), `SELECT name FROM domains WHERE id=$1`, id).Scan(&name))
	return name
}

func domainAccountID(t *testing.T, db *sql.DB, id string) uuid.UUID {
	t.Helper()
	var accountID uuid.UUID
	require.NoError(t, db.QueryRowContext(t.Context(), `SELECT account_id FROM domains WHERE id=$1`, id).Scan(&accountID))
	return accountID
}

func TestListAccountEmailAccountsSpansLiveDomainsOfCaller(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	a := setupMailTestAccount(t)
	addonID := createAddonDomain(t, a.router, a.token)
	addonName := domainNameByID(t, a.db, addonID)
	removedID := createAddonDomain(t, a.router, a.token)

	requireCreatedID(t, doJSON(t, a.router, a.token, "POST", "/domains/"+a.domainID+"/email-accounts",
		`{"local_part":"info","password":"mailbox-pass-1"}`), "main mailbox")
	requireCreatedID(t, doJSON(t, a.router, a.token, "POST", "/domains/"+addonID+"/email-accounts",
		`{"local_part":"sales","password":"mailbox-pass-2"}`), "addon mailbox")
	gone := requireCreatedID(t, doJSON(t, a.router, a.token, "POST", "/domains/"+a.domainID+"/email-accounts",
		`{"local_part":"gone","password":"mailbox-pass-3"}`), "deleted mailbox")
	requireStatus(t, doJSON(t, a.router, a.token, "DELETE", "/email-accounts/"+gone, ""), http.StatusOK)
	requireCreatedID(t, doJSON(t, a.router, a.token, "POST", "/domains/"+removedID+"/email-accounts",
		`{"local_part":"old","password":"mailbox-pass-4"}`), "mailbox on removed domain")
	requireStatus(t, doJSON(t, a.router, a.token, "DELETE", "/domains/"+removedID+"?keep_files=true", ""), http.StatusOK)

	otherDomainID, _ := createOtherAccount(t, a.db)
	require.NoError(t, repo.NewEmailAccountRepo(a.db).Create(t.Context(), &models.EmailAccount{
		AccountID: domainAccountID(t, a.db, otherDomainID), DomainID: uuid.MustParse(otherDomainID),
		LocalPart: "foreign", PasswordHash: "x", QuotaMB: 100, Status: models.EmailStatusActive,
	}))

	rec := doJSON(t, a.router, a.token, "GET", "/email-accounts", "")
	requireStatus(t, rec, http.StatusOK)
	var got struct {
		Data []models.EmailAccount `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	addresses := make([]string, 0, len(got.Data))
	for _, mailbox := range got.Data {
		require.Equal(t, a.accountID, mailbox.AccountID)
		addresses = append(addresses, mailbox.LocalPart+"@"+mailbox.DomainName)
	}
	sort.Strings(addresses)
	want := []string{"info@" + a.domainName, "sales@" + addonName}
	sort.Strings(want)
	require.Equal(t, want, addresses)
	require.NotContains(t, rec.Body.String(), "password_hash")
}

func TestListAccountEmailForwardersSpansLiveDomainsOfCaller(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	a := setupMailTestAccount(t)
	addonID := createAddonDomain(t, a.router, a.token)
	addonName := domainNameByID(t, a.db, addonID)
	removedID := createAddonDomain(t, a.router, a.token)

	requireCreatedID(t, doJSON(t, a.router, a.token, "POST", "/domains/"+a.domainID+"/email-forwarders",
		`{"source":"info","destination":"one@example.com"}`), "main forwarder")
	requireCreatedID(t, doJSON(t, a.router, a.token, "POST", "/domains/"+addonID+"/email-forwarders",
		`{"source":"sales","destination":"two@example.com"}`), "addon forwarder")
	requireCreatedID(t, doJSON(t, a.router, a.token, "POST", "/domains/"+removedID+"/email-forwarders",
		`{"source":"old","destination":"three@example.com"}`), "forwarder on removed domain")
	requireStatus(t, doJSON(t, a.router, a.token, "DELETE", "/domains/"+removedID+"?keep_files=true", ""), http.StatusOK)

	otherDomainID, otherDomainName := createOtherAccount(t, a.db)
	require.NoError(t, repo.NewEmailForwarderRepo(a.db).Create(t.Context(), &models.EmailForwarder{
		AccountID: domainAccountID(t, a.db, otherDomainID), DomainID: uuid.MustParse(otherDomainID),
		Source: "foreign@" + otherDomainName, Destination: "four@example.com",
	}))

	rec := doJSON(t, a.router, a.token, "GET", "/email-forwarders", "")
	requireStatus(t, rec, http.StatusOK)
	var got struct {
		Data []models.EmailForwarder `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	sources := make([]string, 0, len(got.Data))
	for _, fwd := range got.Data {
		require.Equal(t, a.accountID, fwd.AccountID)
		sources = append(sources, fwd.Source)
	}
	sort.Strings(sources)
	want := []string{"info@" + a.domainName, "sales@" + addonName}
	sort.Strings(want)
	require.Equal(t, want, sources)
}

func TestAccountMailListsAreEmptyArraysWhenNothingExists(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	a := setupMailTestAccount(t)
	for _, path := range []string{"/email-accounts", "/email-forwarders"} {
		rec := doJSON(t, a.router, a.token, "GET", path, "")
		requireStatus(t, rec, http.StatusOK)
		require.JSONEq(t, `{"data":[]}`, rec.Body.String(), path)
	}
}
