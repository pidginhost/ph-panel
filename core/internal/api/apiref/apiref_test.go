package apiref_test

import (
	"context"
	"encoding/json"
	"flag"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/api"
	"github.com/pidginhost/ph-panel/core/internal/api/apiref"
	"github.com/pidginhost/ph-panel/core/internal/ca"
	"github.com/pidginhost/ph-panel/core/internal/config"
	"github.com/pidginhost/ph-panel/core/internal/models"
)

var update = flag.Bool("update", false, "rewrite the API reference in docs/book")

const (
	moduleDir    = "../../.."
	markdownFile = "../../../../docs/book/src/api-reference.md"
	openAPIFile  = "../../../../docs/book/src/api/openapi.json"
)

type memPKIRepo map[models.PKIMaterialKind]*models.PKIMaterial

func (r memPKIRepo) Load(_ context.Context, kind models.PKIMaterialKind) (*models.PKIMaterial, error) {
	if item, ok := r[kind]; ok {
		return item, nil
	}
	return nil, ca.ErrPKIRepoNotFound
}

func (r memPKIRepo) Save(_ context.Context, item *models.PKIMaterial) error {
	r[item.Kind] = item
	return nil
}

func (r memPKIRepo) LoadOrInsert(_ context.Context, kind models.PKIMaterialKind, generate func() (*models.PKIMaterial, error)) (*models.PKIMaterial, error) {
	if item, ok := r[kind]; ok {
		return item, nil
	}
	item, err := generate()
	if err != nil {
		return nil, err
	}
	r[kind] = item
	return item, nil
}

// panelRouter builds the router with every optional route group turned on,
// the way the reference documents it.
func panelRouter(t *testing.T) *chi.Mux {
	t.Helper()
	caManager, err := ca.LoadOrGenerate(t.Context(), memPKIRepo{})
	require.NoError(t, err)
	return api.NewRouter(api.Deps{
		Config:                config.Load(),
		CA:                    caManager,
		AgentBinaryPath:       "/nonexistent/phpanel-agent",
		AgentToolBinaryPath:   "/nonexistent/phpanel-agent-tool",
		AgentCgexecBinaryPath: "/nonexistent/phpanel-cgexec",
	})
}

func operations(t *testing.T) []apiref.Operation {
	t.Helper()
	docs, err := apiref.Docs(moduleDir)
	require.NoError(t, err)
	ops, err := apiref.Walk(panelRouter(t), docs)
	require.NoError(t, err)
	return ops
}

func find(ops []apiref.Operation, method, path string) *apiref.Operation {
	for i := range ops {
		if ops[i].Method == method && ops[i].Path == path {
			return &ops[i]
		}
	}
	return nil
}

// The committed reference must match the router. Run make apiref in core/
// to regenerate it after changing a route.
func TestAPIReferenceUpToDate(t *testing.T) {
	ops := operations(t)
	markdown := apiref.Markdown(ops)
	spec, err := apiref.OpenAPI(ops)
	require.NoError(t, err)

	if *update {
		require.NoError(t, os.MkdirAll(filepath.Dir(openAPIFile), 0o750))
		require.NoError(t, os.WriteFile(markdownFile, markdown, 0o600))
		require.NoError(t, os.WriteFile(openAPIFile, spec, 0o600))
	}
	for file, want := range map[string][]byte{markdownFile: markdown, openAPIFile: spec} {
		got, err := os.ReadFile(file) // #nosec G304 -- fixed paths of the committed reference
		require.NoError(t, err, "run make apiref in core/")
		assert.Equal(t, string(want), string(got), "%s is stale: run make apiref in core/", file)
	}
}

func TestWalkListsEveryRoute(t *testing.T) {
	router := panelRouter(t)
	routes := 0
	require.NoError(t, chi.Walk(router, func(string, string, http.Handler, ...func(http.Handler) http.Handler) error {
		routes++
		return nil
	}))
	ops := operations(t)
	assert.Len(t, ops, routes)

	for _, s := range apiref.Surfaces {
		found := false
		for _, op := range ops {
			found = found || op.Surface == s
		}
		assert.True(t, found, "surface %s has no routes", s.Name)
	}
}

func TestWalkLabelsCallersAndScopes(t *testing.T) {
	ops := operations(t)
	tests := []struct {
		method, path, surface string
		scopes                []string
	}{
		{http.MethodPost, "/api/auth/login", "Public", nil},
		{http.MethodGet, "/api/auth/me/", "Signed-in user", nil},
		{http.MethodGet, "/api/whitelabel/effective", "Signed-in user", nil},
		{http.MethodPut, "/api/whitelabel/", "Whitelabel settings", nil},
		{http.MethodGet, "/api/admin/plans", "Owner", nil},
		{http.MethodGet, "/api/install/agent.sh", "Agent install", nil},
		{http.MethodGet, "/api/downloads/agent/linux-amd64", "Public", nil},
		{http.MethodPost, "/api/account/agent-files/write", "Account", []string{"*", "files:write"}},
		{http.MethodPost, "/api/account/api-tokens", "Account", nil},
		{http.MethodPost, "/api/account/domains/{domainID}/static-site/deploys", "Account", []string{"*", "sites:deploy", "sites:domain:{domainID}"}},
		{http.MethodPut, "/api/static-deploys/{id}/archive", "Static site deploy", nil},
	}
	for _, tt := range tests {
		op := find(ops, tt.method, tt.path)
		require.NotNil(t, op, "%s %s", tt.method, tt.path)
		assert.Equal(t, tt.surface, op.Surface.Name, "%s %s", tt.method, tt.path)
		assert.Equal(t, tt.scopes, op.Scopes, "%s %s", tt.method, tt.path)
	}

	login := find(ops, http.MethodPost, "/api/auth/login")
	assert.Equal(t, "Authenticates a user with email and password.", login.Summary)
	plans := find(ops, http.MethodGet, "/api/admin/plans")
	assert.Equal(t, "Returns a paginated list of plans.", plans.Summary)
}

func TestWalkRefusesUnclaimedRoutes(t *testing.T) {
	router := chi.NewRouter()
	router.Get("/api/health", func(http.ResponseWriter, *http.Request) {})
	router.Get("/api/new-surface/items", func(http.ResponseWriter, *http.Request) {})
	_, err := apiref.Walk(router, nil)
	require.ErrorContains(t, err, "GET /api/new-surface/items")
}

func TestOpenAPIDocument(t *testing.T) {
	ops := operations(t)
	spec, err := apiref.OpenAPI(ops)
	require.NoError(t, err)

	var doc struct {
		OpenAPI string `json:"openapi"`
		Paths   map[string]map[string]struct {
			Parameters []struct {
				Name string `json:"name"`
				In   string `json:"in"`
			} `json:"parameters"`
			Security []map[string][]string `json:"security"`
			Scopes   []string              `json:"x-token-scopes"`
		} `json:"paths"`
	}
	require.NoError(t, json.Unmarshal(spec, &doc))
	assert.Equal(t, "3.1.0", doc.OpenAPI)

	count := 0
	for path, item := range doc.Paths {
		for method, op := range item {
			count++
			var declared []string
			for _, p := range op.Parameters {
				assert.Equal(t, "path", p.In)
				declared = append(declared, p.Name)
			}
			assert.NotContains(t, path, ":", "chi regexp left in %s", path)
			for _, name := range pathParamNames(path) {
				assert.Contains(t, declared, name, "%s %s", method, path)
			}
		}
	}
	assert.Len(t, ops, count)

	write := doc.Paths["/api/account/agent-files/write"]["post"]
	assert.Equal(t, []map[string][]string{{"BearerJWT": {}}, {"APIToken": {"*", "files:write"}}}, write.Security)
	tokens := doc.Paths["/api/account/api-tokens"]["post"]
	assert.Equal(t, []map[string][]string{{"BearerJWT": {}}}, tokens.Security)
	assert.Empty(t, tokens.Scopes)
	assert.Empty(t, doc.Paths["/api/health"]["get"].Security)
}

var pathParam = regexp.MustCompile(`\{([^}]+)\}`)

func pathParamNames(path string) []string {
	var names []string
	for _, m := range pathParam.FindAllStringSubmatch(path, -1) {
		names = append(names, m[1])
	}
	return names
}
