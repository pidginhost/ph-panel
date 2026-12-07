package account_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func TestGetEmailAccountReturnsOwnedMailboxWithDomain(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	a := setupMailTestAccount(t)
	id := requireCreatedID(t, doJSON(t, a.router, a.token, "POST", "/domains/"+a.domainID+"/email-accounts",
		`{"local_part":"info","password":"mailbox-pass-1","quota_mb":300}`), "mailbox")

	rec := doJSON(t, a.router, a.token, "GET", "/email-accounts/"+id, "")
	requireStatus(t, rec, http.StatusOK)
	var got struct {
		Data models.EmailAccount `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	require.Equal(t, id, got.Data.ID.String())
	require.Equal(t, "info", got.Data.LocalPart)
	require.Equal(t, a.domainName, got.Data.DomainName)
	require.Equal(t, 300, got.Data.QuotaMB)
	require.NotContains(t, rec.Body.String(), "password_hash")
}

func TestGetEmailAccountHidesMailboxesTheCallerCannotSee(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	a := setupMailTestAccount(t)

	deleted := requireCreatedID(t, doJSON(t, a.router, a.token, "POST", "/domains/"+a.domainID+"/email-accounts",
		`{"local_part":"gone","password":"mailbox-pass-1"}`), "deleted mailbox")
	requireStatus(t, doJSON(t, a.router, a.token, "DELETE", "/email-accounts/"+deleted, ""), http.StatusOK)

	removedDomain := createAddonDomain(t, a.router, a.token)
	onRemovedDomain := requireCreatedID(t, doJSON(t, a.router, a.token, "POST", "/domains/"+removedDomain+"/email-accounts",
		`{"local_part":"old","password":"mailbox-pass-2"}`), "mailbox on removed domain")
	requireStatus(t, doJSON(t, a.router, a.token, "DELETE", "/domains/"+removedDomain+"?keep_files=true", ""), http.StatusOK)

	otherDomainID, _ := createOtherAccount(t, a.db)
	foreign := &models.EmailAccount{
		AccountID: domainAccountID(t, a.db, otherDomainID), DomainID: uuid.MustParse(otherDomainID),
		LocalPart: "foreign", PasswordHash: "x", QuotaMB: 100, Status: models.EmailStatusActive,
	}
	require.NoError(t, repo.NewEmailAccountRepo(a.db).Create(t.Context(), foreign))

	for name, id := range map[string]string{
		"deleted":        deleted,
		"removed domain": onRemovedDomain,
		"other account":  foreign.ID.String(),
		"unknown":        uuid.NewString(),
	} {
		rec := doJSON(t, a.router, a.token, "GET", "/email-accounts/"+id, "")
		require.Equal(t, http.StatusNotFound, rec.Code, "%s: %s", name, rec.Body.String())
	}

	rec := doJSON(t, a.router, a.token, "GET", "/email-accounts/not-a-uuid", "")
	requireStatus(t, rec, http.StatusBadRequest)
	require.Equal(t, "invalid_email_id", errorCode(t, rec))
}
