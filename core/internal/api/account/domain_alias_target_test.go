package account_test

import (
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

type domainResponse struct {
	Data struct {
		ID                  string  `json:"id"`
		DocumentRoot        string  `json:"document_root"`
		AliasTargetDomainID *string `json:"alias_target_domain_id"`
	} `json:"data"`
}

func decodeDomain(t *testing.T, rec *httptest.ResponseRecorder) domainResponse {
	t.Helper()
	var resp domainResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	return resp
}

func storedDomain(t *testing.T, a *mailTestAccount, id string) *models.Domain {
	t.Helper()
	d, err := repo.NewDomainRepo(a.db).FindByID(t.Context(), uuid.MustParse(id))
	require.NoError(t, err)
	require.NotNil(t, d)
	return d
}

func setDocumentRoot(t *testing.T, a *mailTestAccount, id string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return doJSON(t, a.router, a.token, "PATCH", "/domains/"+id+"/document-root", mustJSON(t, body))
}

// The account's first domain is an addon with an absolute root; a parked
// domain added on it records it as its target.
func TestAddParkedDomainRecordsItsTarget(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	a := setupMailTestAccount(t)
	main := storedDomain(t, a, a.domainID)

	parked := addTestDomain(t, a, map[string]any{"type": "parked", "alias_target_domain_id": a.domainID})
	stored := storedDomain(t, a, parked)
	require.Equal(t, main.ID, *stored.AliasTargetDomainID)
	require.Equal(t, main.DocumentRoot, stored.DocumentRoot)

	own := addTestDomain(t, a, map[string]any{"type": "parked", "document_root": "sites/own"})
	require.Nil(t, storedDomain(t, a, own).AliasTargetDomainID, "a parked domain with its own folder follows no site")
}

func TestSetParkedDomainTarget(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	a := setupMailTestAccount(t)
	target := addTestDomain(t, a, map[string]any{"type": "addon", "document_root": "sites/target"})
	parked := addTestDomain(t, a, map[string]any{"type": "parked", "document_root": "sites/own"})

	rec := setDocumentRoot(t, a, parked, map[string]any{"alias_target_domain_id": target})
	require.Equal(t, 200, rec.Code, rec.Body.String())
	resp := decodeDomain(t, rec)
	require.Equal(t, "sites/target", resp.Data.DocumentRoot)
	require.NotNil(t, resp.Data.AliasTargetDomainID)
	require.Equal(t, target, *resp.Data.AliasTargetDomainID)
	stored := storedDomain(t, a, parked)
	require.Equal(t, target, stored.AliasTargetDomainID.String())
	require.Equal(t, "sites/target", stored.DocumentRoot)

	// The same request again changes nothing and still answers the domain.
	rec = setDocumentRoot(t, a, parked, map[string]any{"alias_target_domain_id": target})
	require.Equal(t, 200, rec.Code, rec.Body.String())
	require.Equal(t, target, *decodeDomain(t, rec).Data.AliasTargetDomainID)

	// A plain folder on a parked domain clears its target.
	rec = setDocumentRoot(t, a, parked, map[string]any{"document_root": "sites/target"})
	require.Equal(t, 200, rec.Code, rec.Body.String())
	require.Nil(t, decodeDomain(t, rec).Data.AliasTargetDomainID)
	stored = storedDomain(t, a, parked)
	require.Nil(t, stored.AliasTargetDomainID)
	require.Equal(t, "sites/target", stored.DocumentRoot)
}

// A target is checked as when the parked domain is added.
func TestSetParkedDomainTargetRefusesOtherDomains(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	a := setupMailTestAccount(t)
	target := addTestDomain(t, a, map[string]any{"type": "addon", "document_root": "sites/target"})
	parked := addTestDomain(t, a, map[string]any{"type": "parked", "alias_target_domain_id": target})
	sibling := addTestDomain(t, a, map[string]any{"type": "parked", "document_root": "sites/sibling"})
	removed := addTestDomain(t, a, map[string]any{"type": "addon", "document_root": "sites/removed"})
	require.Equal(t, 200, doJSON(t, a.router, a.token, "DELETE", "/domains/"+removed+"?keep_files=true", "").Code)
	foreign, _ := createOtherAccount(t, a.db)

	for name, bad := range map[string]string{
		"another account's domain": foreign,
		"a parked domain":          sibling,
		"itself":                   parked,
		"a removed domain":         removed,
		"an unknown domain":        uuid.NewString(),
		"not an id":                "nope",
	} {
		rec := setDocumentRoot(t, a, parked, map[string]any{"alias_target_domain_id": bad})
		require.Equal(t, 422, rec.Code, name)
		require.Equal(t, "invalid_alias_target_domain", errorCode(t, rec), name)
	}
	rec := setDocumentRoot(t, a, target, map[string]any{"alias_target_domain_id": a.domainID})
	require.Equal(t, 422, rec.Code)
	require.Equal(t, "alias_target_requires_parked_domain", errorCode(t, rec))

	stored := storedDomain(t, a, parked)
	require.Equal(t, target, stored.AliasTargetDomainID.String(), "a refused request changes nothing")
	require.Equal(t, "sites/target", stored.DocumentRoot)
}

// Removing the target leaves the parked domain with its folder.
func TestRemoveDomainUnlinksItsParkedDomains(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	a := setupMailTestAccount(t)
	rejectDomainFileDelete(t, a)
	target := addTestDomain(t, a, map[string]any{"type": "addon", "document_root": "sites/target"})
	parked := addTestDomain(t, a, map[string]any{"type": "parked", "alias_target_domain_id": target})

	require.Equal(t, "shared", removeDomainFiles(t, a, target, ""), "the parked domain still serves the folder")
	stored := storedDomain(t, a, parked)
	require.Nil(t, stored.AliasTargetDomainID)
	require.Equal(t, "sites/target", stored.DocumentRoot)
}

// A request names either a folder or a site to show, never both.
func TestSetParkedDomainTargetRefusesAFolderToo(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	a := setupMailTestAccount(t)
	target := addTestDomain(t, a, map[string]any{"type": "addon", "document_root": "sites/target"})
	parked := addTestDomain(t, a, map[string]any{"type": "parked", "document_root": "sites/own"})

	rec := setDocumentRoot(t, a, parked, map[string]any{"document_root": "sites/target", "alias_target_domain_id": target})
	require.Equal(t, 422, rec.Code, rec.Body.String())
	require.Equal(t, "alias_target_or_document_root", errorCode(t, rec))
	stored := storedDomain(t, a, parked)
	require.Nil(t, stored.AliasTargetDomainID)
	require.Equal(t, "sites/own", stored.DocumentRoot)
}

// A removed domain has no folder to change, also when the request repeats
// the folder it had.
func TestSetDocumentRootOfARemovedDomain(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	a := setupMailTestAccount(t)
	rejectDomainFileDelete(t, a)
	for _, body := range []map[string]any{
		{"document_root": "sites/removed"},
		{"document_root": "sites/elsewhere"},
	} {
		removed := addTestDomain(t, a, map[string]any{"type": "addon", "document_root": "sites/removed"})
		require.Equal(t, 200, doJSON(t, a.router, a.token, "DELETE", "/domains/"+removed+"?keep_files=true", "").Code)
		rec := setDocumentRoot(t, a, removed, body)
		require.Equal(t, 404, rec.Code, rec.Body.String())
		require.Equal(t, "domain_not_found", errorCode(t, rec))
		require.Equal(t, "sites/removed", storedDomain(t, a, removed).DocumentRoot)
	}
}

// The audit log says which site a parked domain stopped following.
func TestClearingAParkedTargetIsAudited(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	a := setupMailTestAccount(t)
	target := addTestDomain(t, a, map[string]any{"type": "addon", "document_root": "sites/target"})
	parked := addTestDomain(t, a, map[string]any{"type": "parked", "alias_target_domain_id": target})

	rec := setDocumentRoot(t, a, parked, map[string]any{"document_root": "sites/own"})
	require.Equal(t, 200, rec.Code, rec.Body.String())
	// Audit entries are written asynchronously.
	var previous string
	require.Eventually(t, func() bool {
		return a.db.QueryRowContext(t.Context(), `SELECT coalesce(details->>'previous_alias_target_domain_id', '')
			FROM audit_logs WHERE resource_id=$1 AND action='update' AND resource_type='domain'
			  AND details->>'document_root' = 'sites/own'`, parked).Scan(&previous) == nil
	}, 5*time.Second, 20*time.Millisecond, "the change must be audited")
	require.Equal(t, target, previous)
}
