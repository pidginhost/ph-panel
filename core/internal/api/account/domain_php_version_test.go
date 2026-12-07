package account_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func TestDomainPHPVersionEndpoints(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r, db, userID, acctID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck
	token := accountToken(t, userID)

	domain := &models.Domain{
		AccountID:    acctID,
		Name:         "php-" + uuid.New().String()[:8] + ".test.local",
		Type:         models.DomainTypeMain,
		DocumentRoot: "public_html",
		Status:       models.DomainStatusActive,
	}
	if err := repo.NewDomainRepo(db).Create(t.Context(), domain); err != nil {
		t.Fatalf("create domain: %v", err)
	}
	defer db.Exec("DELETE FROM domains WHERE id=$1", domain.ID) //nolint:errcheck
	scopedVersion := "8.2-" + uuid.NewString()[:8]
	scopedLabel := "legacy-" + uuid.NewString()[:8]
	var scopedRuntimeID uuid.UUID
	if err := db.QueryRow(`INSERT INTO runtimes (name, version, socket_type, health_check, scope)
		VALUES ('php', $1, 'unix', '{"type":"socket_connect","timeout":"5s"}'::jsonb, ARRAY[$2]::text[])
		RETURNING id`, scopedVersion, scopedLabel).Scan(&scopedRuntimeID); err != nil {
		t.Fatalf("create scoped runtime: %v", err)
	}
	defer db.Exec("DELETE FROM runtimes WHERE id=$1", scopedRuntimeID) //nolint:errcheck
	base := "/domains/" + domain.ID.String() + "/php-version"

	do := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}

	type phpVersionResp struct {
		PHPVersion     string   `json:"php_version"`
		RuntimeName    string   `json:"runtime_name"`
		DefaultVersion string   `json:"default_version"`
		Choices        []string `json:"choices"`
	}

	t.Run("get returns inherit default", func(t *testing.T) {
		rec := do("GET", base, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET = %d, body %s", rec.Code, rec.Body.String())
		}
		var resp phpVersionResp
		decodeData(t, rec.Body.Bytes(), &resp)
		if resp.PHPVersion != "" || resp.RuntimeName != "php" || resp.DefaultVersion != "8.5" {
			t.Fatalf("unexpected response: %+v", resp)
		}
		if len(resp.Choices) == 0 {
			t.Fatalf("expected php choices, got none")
		}
		for _, choice := range resp.Choices {
			if choice == scopedVersion {
				t.Fatalf("choices include %q, which is scoped away from the account node", scopedVersion)
			}
		}
	})

	t.Run("set override and read back", func(t *testing.T) {
		if rec := do("PUT", base, `{"php_version":"8.3"}`); rec.Code != http.StatusOK {
			t.Fatalf("PUT = %d, body %s", rec.Code, rec.Body.String())
		}
		rec := do("GET", base, "")
		var resp phpVersionResp
		decodeData(t, rec.Body.Bytes(), &resp)
		if resp.PHPVersion != "8.3" {
			t.Fatalf("php_version = %q, want 8.3", resp.PHPVersion)
		}
		fresh, err := repo.NewDomainRepo(db).FindByID(t.Context(), domain.ID)
		if err != nil || fresh == nil {
			t.Fatalf("reload domain: %v", err)
		}
		if fresh.PHPVersion != "8.3" {
			t.Fatalf("stored php_version = %q, want 8.3", fresh.PHPVersion)
		}
	})

	t.Run("clear override reverts to inherit", func(t *testing.T) {
		if rec := do("PUT", base, `{"php_version":""}`); rec.Code != http.StatusOK {
			t.Fatalf("PUT clear = %d, body %s", rec.Code, rec.Body.String())
		}
		rec := do("GET", base, "")
		var resp phpVersionResp
		decodeData(t, rec.Body.Bytes(), &resp)
		if resp.PHPVersion != "" {
			t.Fatalf("php_version = %q, want empty", resp.PHPVersion)
		}
	})

	t.Run("unknown version rejected", func(t *testing.T) {
		if rec := do("PUT", base, `{"php_version":"7.0"}`); rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("PUT 7.0 = %d, want 422", rec.Code)
		}
	})

	t.Run("injection-shaped version rejected", func(t *testing.T) {
		if rec := do("PUT", base, `{"php_version":"8.4;rm -rf /"}`); rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("PUT injection = %d, want 422", rec.Code)
		}
	})

	t.Run("unknown domain is 404", func(t *testing.T) {
		if rec := do("GET", "/domains/"+uuid.NewString()+"/php-version", ""); rec.Code != http.StatusNotFound {
			t.Fatalf("GET unknown = %d, want 404", rec.Code)
		}
	})

	t.Run("non-php runtime rejects new override but permits clearing", func(t *testing.T) {
		if rec := do("PUT", base, `{"php_version":"8.3"}`); rec.Code != http.StatusOK {
			t.Fatalf("seed override = %d, body %s", rec.Code, rec.Body.String())
		}
		if _, err := db.Exec(`UPDATE accounts SET runtime_name='python', runtime_version='3.12' WHERE id=$1`, acctID); err != nil {
			t.Fatalf("switch runtime: %v", err)
		}
		defer db.Exec(`UPDATE accounts SET runtime_name='php', runtime_version='8.4' WHERE id=$1`, acctID) //nolint:errcheck
		if rec := do("PUT", base, `{"php_version":"8.4"}`); rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("PUT on python account = %d, want 422", rec.Code)
		}
		if rec := do("PUT", base, `{"php_version":""}`); rec.Code != http.StatusOK {
			t.Fatalf("clear on python account = %d, body %s", rec.Code, rec.Body.String())
		}
		fresh, err := repo.NewDomainRepo(db).FindByID(t.Context(), domain.ID)
		if err != nil || fresh == nil {
			t.Fatalf("reload cleared domain: %v", err)
		}
		if fresh.PHPVersion != "" {
			t.Fatalf("stored php_version = %q, want empty", fresh.PHPVersion)
		}
	})

	t.Run("node without PHP returns an empty array and refuses overrides", func(t *testing.T) {
		var nodeID uuid.UUID
		require.NoError(t, db.QueryRow(`INSERT INTO nodes (name, hostname, ip_address)
			VALUES ($1, 'runtime-empty.test.local', '127.0.0.1') RETURNING id`,
			"runtime-empty-"+uuid.NewString()).Scan(&nodeID))
		account, err := repo.NewAccountRepo(db).FindByID(t.Context(), acctID)
		require.NoError(t, err)
		t.Cleanup(func() {
			_, err := db.Exec(`UPDATE accounts SET node_id=$2 WHERE id=$1`, acctID, account.NodeID)
			require.NoError(t, err)
			_, err = db.Exec(`DELETE FROM nodes WHERE id=$1`, nodeID)
			require.NoError(t, err)
		})
		require.NoError(t, repo.NewNodeHealthRepo(db).Upsert(t.Context(), &models.NodeHealth{
			NodeID: nodeID, Capabilities: []string{"runtime-static-1"},
		}))
		_, err = db.Exec(`UPDATE accounts SET node_id=$2 WHERE id=$1`, acctID, nodeID)
		require.NoError(t, err)
		rec := do("GET", base, "")
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var resp phpVersionResp
		decodeData(t, rec.Body.Bytes(), &resp)
		require.Equal(t, []string{}, resp.Choices, "the frontend requires an array, not null")
		rec = do("PUT", base, `{"php_version":"8.5"}`)
		require.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
		require.Contains(t, rec.Body.String(), "runtime_not_available_on_node")
		rec = do("PUT", base, `{"php_version":""}`)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	})
}
