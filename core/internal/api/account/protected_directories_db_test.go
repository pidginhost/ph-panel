package account_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

type protectedDirResponse struct {
	Data  models.ProtectedDirectory `json:"data"`
	Error string                    `json:"error"`
}

func TestProtectedDirectoriesFollowTheNodeRules(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, userID, accountID := setupAccountRouter(t)
	t.Cleanup(func() { _ = db.Close() })
	domainID := mainDomainID(t, db, accountID)
	do := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+accountToken(t, userID))
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}
	save := func(method, path, dir, realm string) (int, protectedDirResponse) {
		rec := do(method, path, fmt.Sprintf(`{"path":%q,"realm":%q,"users":[{"username":"ana","password":"s3cret-pass"}]}`, dir, realm))
		var out protectedDirResponse
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out), rec.Body.String())
		return rec.Code, out
	}
	base := "/domains/" + domainID

	status, created := save("POST", base+"/protected-directories", "/old", "Staff")
	require.Equal(t, http.StatusCreated, status)
	one := "/protected-directories/" + created.Data.ID.String()

	for _, realm := range []string{"off", "Pay $5"} {
		status, out := save("POST", base+"/protected-directories", "/other", realm)
		assert.Equal(t, http.StatusUnprocessableEntity, status, realm)
		assert.Equal(t, "invalid_protected_directory_realm", out.Error)
		status, _ = save("PUT", one, "/old", realm)
		assert.Equal(t, http.StatusUnprocessableEntity, status, realm)
	}
	status, out := save("PUT", one, "/my files", "Staff")
	assert.Equal(t, http.StatusUnprocessableEntity, status)
	assert.Equal(t, "invalid_protected_directory_path", out.Error)

	// nginx compares the decoded path, so an encoded name protects another folder.
	for _, req := range [][2]string{{"POST", base + "/protected-directories"}, {"PUT", one}} {
		status, out = save(req[0], req[1], "/my%20files", "Staff")
		assert.Equal(t, http.StatusUnprocessableEntity, status)
		assert.Equal(t, "protected_directory_path_encoded", out.Error)
	}
	status, percent := save("POST", base+"/protected-directories", "/50%", "Staff")
	assert.Equal(t, http.StatusCreated, status)
	requireStatus(t, do("DELETE", "/protected-directories/"+percent.Data.ID.String(), ""), http.StatusOK)

	redirect := func(source, target string, preserve bool) *httptest.ResponseRecorder {
		return do("POST", base+"/redirects",
			fmt.Sprintf(`{"source_path":%q,"target_url":%q,"preserve_path":%t}`, source, target, preserve))
	}
	// Refused in both orders where the node cannot serve both.
	for _, tc := range []struct {
		source   string
		preserve bool
	}{{"/old", false}, {"/old/", true}} {
		rec := redirect(tc.source, "https://example.net/new", tc.preserve)
		assert.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
		assert.Contains(t, rec.Body.String(), "redirect_overlaps_protected_directory")
	}
	requireStatus(t, redirect("/old/page", "https://example.net/new", false), http.StatusCreated)
	requireStatus(t, redirect("/old/*", "https://example.net/new", false), http.StatusCreated)
	requireStatus(t, redirect("/moved", "https://example.net/new", false), http.StatusCreated)
	for _, req := range [][2]string{{"POST", base + "/protected-directories"}, {"PUT", one}} {
		status, out = save(req[0], req[1], "/moved", "Staff")
		assert.Equal(t, http.StatusConflict, status)
		assert.Equal(t, "protected_directory_overlaps_redirect", out.Error)
	}
	status, _ = save("PUT", one, "/old", "Team")
	assert.Equal(t, http.StatusOK, status, "a folder does not conflict with itself")

	// A folder stored before these rules is not protected, and the list says so.
	// One whose real name looks encoded is protected and can still be edited.
	_, err := db.Exec(`INSERT INTO protected_directories (account_id, domain_id, path, realm) VALUES ($1, $2, '/my files', 'Staff')`, accountID, domainID)
	require.NoError(t, err)
	var encoded string
	require.NoError(t, db.QueryRow(`INSERT INTO protected_directories (account_id, domain_id, path, realm)
		VALUES ($1, $2, '/a%20b', 'Staff') RETURNING id`, accountID, domainID).Scan(&encoded))
	status, _ = save("PUT", "/protected-directories/"+encoded, "/a%20b", "Team")
	assert.Equal(t, http.StatusOK, status)
	rec := do("GET", base+"/protected-directories", "")
	requireStatus(t, rec, http.StatusOK)
	var list struct {
		Data []map[string]any `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &list))
	require.Len(t, list.Data, 3)
	notApplied := map[any]any{}
	for _, d := range list.Data {
		notApplied[d["path"]] = d["not_applied"]
	}
	assert.Equal(t, map[any]any{"/old": nil, "/my files": true, "/a%20b": nil}, notApplied)
}
