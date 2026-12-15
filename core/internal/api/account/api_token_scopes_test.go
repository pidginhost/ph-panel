package account_test

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/api/account"
	"github.com/pidginhost/ph-panel/core/internal/auth"
	"github.com/pidginhost/ph-panel/core/internal/config"
	"github.com/pidginhost/ph-panel/core/internal/dbident"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// tokenAccountRouter wires the account routes behind the same
// authenticator production mounts on /api/account, so real phpt_
// tokens and JWTs both authenticate.
func tokenAccountRouter(t *testing.T, db *sql.DB) *chi.Mux {
	t.Helper()
	r := chi.NewRouter()
	r.Use(mw.APITokenAuthenticator(repo.NewAPITokenRepo(db), repo.NewUserRepo(db), []string{testSecret}, nil))
	r.Use(mw.RequireRole(models.RoleAccount))
	r.Use(mw.AccountScope(db))
	account.NewHandler(db, config.Load(), service.NewAuditLogger(db), service.NewEventDispatcher(), nil).Routes(r)
	return r
}

func mintAPIToken(t *testing.T, db *sql.DB, userID uuid.UUID, scopes ...string) string {
	t.Helper()
	raw, hash, err := auth.GenerateAPIToken()
	if err != nil {
		t.Fatalf("generate api token: %v", err)
	}
	tok := &models.APIToken{UserID: userID, Name: "scope-test", TokenHash: hash, Scopes: pq.StringArray(scopes)}
	if err := repo.NewAPITokenRepo(db).Create(t.Context(), tok); err != nil {
		t.Fatalf("create api token: %v", err)
	}
	return raw
}

func bearerRequest(router http.Handler, credential, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+credential)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

// End to end against Postgres: real tokens go through the production
// authenticator and the account routes' scope gate.
func TestAPITokenScopesEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, userID, _ := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck
	router := tokenAccountRouter(t, db)

	dnsRead := mintAPIToken(t, db, userID, "dns:read")
	dbWrite := mintAPIToken(t, db, userID, "db:write")
	full := mintAPIToken(t, db, userID, "*")
	jwt := accountToken(t, userID)

	suffix := uuid.NewString()[:8]
	owner, err := repo.NewUserRepo(db).FindByID(t.Context(), userID)
	if err != nil || owner == nil {
		t.Fatalf("load account user: %v", err)
	}
	// New database and user names must carry the account prefix, so the
	// only thing a refused request can be refused for is its scope.
	dbPrefix := dbident.Prefix(owner.Username)
	createDB := func(prefix string) string {
		return `{"name":"` + dbPrefix + prefix + suffix + `","engine":"mariadb","username":"` + dbPrefix + "u" + prefix + suffix + `"}`
	}
	createToken := `{"name":"minted","scopes":["*"]}`

	t.Run("dns read token is refused outside dns", func(t *testing.T) {
		for _, tc := range []struct{ method, path, body string }{
			{http.MethodPost, "/domains", `{"name":"x-` + suffix + `.test.local"}`},
			{http.MethodPost, "/api-tokens", createToken},
			{http.MethodPost, "/databases", createDB("denied_")},
			{http.MethodPost, "/database-users", `{"engine":"mariadb","username":"` + dbPrefix + "u_" + suffix + `"}`},
			{http.MethodPost, "/backups/" + uuid.NewString() + "/restore", `{}`},
		} {
			rec := bearerRequest(router, dnsRead, tc.method, tc.path, tc.body)
			if rec.Code != http.StatusForbidden {
				t.Errorf("%s %s: got %d, want 403: %s", tc.method, tc.path, rec.Code, rec.Body.String())
			}
		}
	})

	t.Run("db write token creates a database", func(t *testing.T) {
		rec := bearerRequest(router, dbWrite, http.MethodPost, "/databases", createDB("allowed_"))
		if rec.Code != http.StatusCreated {
			t.Fatalf("got %d, want 201: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("full access token cannot mint a token", func(t *testing.T) {
		rec := bearerRequest(router, full, http.MethodPost, "/api-tokens", createToken)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("got %d, want 403: %s", rec.Code, rec.Body.String())
		}
		rec = bearerRequest(router, full, http.MethodGet, "/usage", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("usage: got %d, want 200: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("browser session still mints tokens", func(t *testing.T) {
		rec := bearerRequest(router, jwt, http.MethodPost, "/api-tokens", createToken)
		if rec.Code != http.StatusCreated {
			t.Fatalf("got %d, want 201: %s", rec.Code, rec.Body.String())
		}
	})
}

func TestAPITokenDomainScopesCreatedThroughAPI(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, userID, accountID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck
	useFleetNameservers(t, "ns1.fleet.test")
	router := tokenAccountRouter(t, db)
	jwt := accountToken(t, userID)
	domains, err := repo.NewDomainRepo(db).ListByAccount(t.Context(), accountID)
	require.NoError(t, err)
	require.NotEmpty(t, domains)
	domainID := domains[0].ID.String()

	other := &models.Domain{
		AccountID: accountID,
		Name:      uuid.NewString() + ".test.local",
		Type:      models.DomainTypeAddon,
		Status:    models.DomainStatusActive,
	}
	require.NoError(t, repo.NewDomainRepo(db).Create(t.Context(), other))
	for _, spelling := range []string{domainID, strings.ToUpper(domainID), strings.ReplaceAll(domainID, "-", "")} {
		t.Run(spelling, func(t *testing.T) {
			payload, err := json.Marshal(map[string]any{
				"name": "domain scope", "scopes": []string{"dns:domain:" + spelling},
			})
			require.NoError(t, err)
			rec := bearerRequest(router, jwt, http.MethodPost, "/api-tokens", string(payload))
			require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
			var created struct {
				Data struct {
					Token string `json:"token"`
				} `json:"data"`
			}
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &created))
			require.NotEmpty(t, created.Data.Token)
			token := created.Data.Token

			rec = bearerRequest(router, token, http.MethodGet, "/dns/zones", "")
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			var zones struct {
				Data []struct {
					ID string `json:"id"`
				} `json:"data"`
			}
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &zones))
			require.Len(t, zones.Data, 1)
			assert.Equal(t, domainID, zones.Data[0].ID)

			path := "/domains/" + domainID + "/dns/records"
			rec = bearerRequest(router, token, http.MethodPost, path,
				`{"type":"TXT","name":"scope-test","content":"proof"}`)
			require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
			rec = bearerRequest(router, token, http.MethodGet, path, "")
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			assert.Contains(t, rec.Body.String(), `"content":"proof"`)

			for _, method := range []string{http.MethodGet, http.MethodPost} {
				rec = bearerRequest(router, token, method, "/domains/"+other.ID.String()+"/dns/records", "{}")
				assert.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
			}
		})
	}
}

// A one-site token names a live domain of the caller's account. The
// answer is the same for another account's domain and for an id that
// names no domain, so it does not tell whether the domain exists.
func TestAPITokenSiteDomainScopeMustNameOwnDomain(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, userID, accountID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck
	_, otherDB, _, otherAccountID := setupAccountRouter(t)
	defer otherDB.Close() //nolint:errcheck
	router := tokenAccountRouter(t, db)
	jwt := accountToken(t, userID)
	domains := repo.NewDomainRepo(db)

	own, err := domains.ListByAccount(t.Context(), accountID)
	require.NoError(t, err)
	require.NotEmpty(t, own)
	foreign, err := domains.ListByAccount(t.Context(), otherAccountID)
	require.NoError(t, err)
	require.NotEmpty(t, foreign)
	removed := &models.Domain{
		AccountID: accountID,
		Name:      uuid.NewString() + ".test.local",
		Type:      models.DomainTypeAddon,
		Status:    models.DomainStatusActive,
	}
	require.NoError(t, domains.Create(t.Context(), removed))
	require.NoError(t, domains.Delete(t.Context(), removed.ID))

	create := func(scopes ...string) *httptest.ResponseRecorder {
		payload, err := json.Marshal(map[string]any{"name": "site deploy", "scopes": scopes})
		require.NoError(t, err)
		return bearerRequest(router, jwt, http.MethodPost, "/api-tokens", string(payload))
	}

	for name, id := range map[string]string{
		"other account":  foreign[0].ID.String(),
		"no domain":      uuid.NewString(),
		"deleted domain": removed.ID.String(),
	} {
		t.Run(name, func(t *testing.T) {
			scope := "sites:domain:" + id
			rec := create("sites:read", scope)
			assert.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
			assert.JSONEq(t, `{"error":"invalid_scope: `+scope+`"}`, rec.Body.String())
		})
	}

	t.Run("malformed scopes keep their 400", func(t *testing.T) {
		rec := create("sites:domain:not-a-uuid")
		assert.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	})

	t.Run("own domain, stored in canonical form", func(t *testing.T) {
		domainID := own[0].ID.String()
		rec := create("sites:domain:" + strings.ToUpper(domainID))
		require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
		var created struct {
			Data struct {
				Token  string   `json:"token"`
				Scopes []string `json:"scopes"`
			} `json:"data"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &created))
		assert.Equal(t, []string{"sites:domain:" + domainID}, created.Data.Scopes)

		// Outside the static site routes the token reaches nothing, its
		// own domain's other routes included.
		for _, path := range []string{"/domains", "/domains/" + domainID, "/domains/" + domainID + "/dns/records", "/dns/zones", "/usage"} {
			rec = bearerRequest(router, created.Data.Token, http.MethodGet, path, "")
			assert.Equal(t, http.StatusForbidden, rec.Code, "%s: %s", path, rec.Body.String())
		}
	})
}
