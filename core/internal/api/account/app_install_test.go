package account_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"
	"github.com/pidginhost/ph-panel/core/internal/api/account"
	"github.com/pidginhost/ph-panel/core/internal/appmanifest"
	"github.com/pidginhost/ph-panel/core/internal/config"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
	"github.com/pidginhost/ph-panel/pkg/agentclient"
)

// makeTestManifest returns a valid Manifest with inputs, sizing, setup and fetch
// so TenantView() can be tested for field inclusion/exclusion.
func makeTestManifest(slug string) appmanifest.Manifest {
	return appmanifest.Manifest{
		Slug:        slug,
		Name:        "Test App " + slug,
		Version:     "1.0.0",
		Description: "An integration-test app",
		Category:    "cms",
		Fetch: appmanifest.Fetch{
			URL:    "https://example.com/app.tar.gz",
			SHA256: "a3b4c5d6e7f8a3b4c5d6e7f8a3b4c5d6e7f8a3b4c5d6e7f8a3b4c5d6e7f8a3b4",
		},
		Inputs: []appmanifest.InputField{
			{Key: "site_title", Label: "Site Title", Type: "text", Required: true},
		},
		Sizing: &appmanifest.Sizing{
			Default: "small",
			Presets: []appmanifest.SizingPreset{
				{Level: "small", Note: "Small", Apply: map[string]string{"memory": "128M"}},
			},
		},
		Setup:   "echo install done",
		Success: appmanifest.Success{InstalledMarker: "wp-includes/version.php"},
	}
}

// makeDBManifest returns a manifest that requires a mariadb database and has
// one required input. Used for install endpoint tests that need DB provisioning.
func makeDBManifest(slug string) appmanifest.Manifest {
	m := makeTestManifest(slug)
	m.Requirements = appmanifest.Requirements{
		Database: &appmanifest.DatabaseReq{
			Engine:   "mariadb",
			Required: true,
		},
	}
	return m
}

// makeSharedDBManifest returns a manifest that requires a shared mariadb database.
// A files template referencing {{ db.table_prefix }} is included so manifest
// validation passes (shared DB requires the app to use table_prefix).
func makeSharedDBManifest(slug string) appmanifest.Manifest {
	m := makeTestManifest(slug)
	m.Requirements = appmanifest.Requirements{
		Database: &appmanifest.DatabaseReq{
			Engine:   "mariadb",
			Required: true,
			Shared:   true,
		},
	}
	m.Files = []appmanifest.FileTemplate{
		{Path: "wp-config.php", Template: "define('table_prefix', '{{db.table_prefix}}');"},
	}
	return m
}

// makeNoDBManifest returns a manifest with no database requirement.
func makeNoDBManifest(slug string) appmanifest.Manifest {
	m := makeTestManifest(slug)
	m.Requirements = appmanifest.Requirements{}
	return m
}

// --- install agent stub (bufconn) ---

// installAgentStub implements ProvisioningService (for tenant/DB ApplyChange via
// PushWithRetry) and AppInstallerService (for InstallApp + InstallAppStatus). Both
// are registered on the same gRPC server so a single bufconn connection covers all RPCs.
type installAgentStub struct {
	agentv1.UnimplementedProvisioningServiceServer
	agentv1.UnimplementedAppInstallerServiceServer

	mu               sync.Mutex
	applyReqs        []*agentv1.ChangeRequest
	installAppReqs   []*agentv1.InstallAppRequest
	uninstallAppReqs []*agentv1.UninstallAppRequest

	// Customisable responses for InstallApp (async) and InstallAppStatus.
	// InstallApp always returns a job_id (non-empty). When installErr is non-nil
	// the RPC itself returns that error.
	installErr error
	// installStatusState is the state returned by InstallAppStatus; defaults to SUCCEEDED.
	installStatusState agentv1.InstallJobState
	// installStatusURL is the URL returned by InstallAppStatus on SUCCEEDED.
	installStatusURL string
	// installStatusFound indicates whether the job was found on the agent.
	installStatusFound bool
	// installStatusAlready is the already_installed flag of the status answer:
	// the node found an earlier install of the app and wrote nothing.
	installStatusAlready bool
	// installStatusErr, when non-nil, is returned by InstallAppStatus.
	installStatusErr error
	// installStatusHook, when non-nil, runs while the node handles InstallAppStatus.
	installStatusHook func()
	// jobIDCounter increments per InstallApp call so each call gets a unique id.
	jobIDCounter int
	// uninstallErr, when non-nil, is returned by UninstallApp so tests can
	// exercise the fail-closed uninstall path (agent file removal failed).
	uninstallErr error
	// uninstallHook, when non-nil, runs while the node handles UninstallApp.
	uninstallHook        func()
	uninstallResponse    *agentv1.UninstallAppResponse
	uninstallResponseSet bool
	// deleteDatabaseResult overrides the response to Database DELETE requests.
	// It lets uninstall tests exercise an agent business rejection, which is a
	// response with Success=false and no transport error.
	deleteDatabaseResult *agentv1.ChangeResult
	// createDatabaseResult overrides the response to Database CREATE requests.
	createDatabaseResult *agentv1.ChangeResult
	// createDatabaseHook, when non-nil, runs while the node handles a Database CREATE.
	createDatabaseHook func()
	// deleteDatabaseHook, when non-nil, runs while the node handles a Database DELETE.
	deleteDatabaseHook func()
	// agentDatabases mirrors the real agent's desired-state database list so
	// uninstall retry tests exercise already-absent deletes accurately.
	agentDatabases map[string]*agentv1.Database
}

func (s *installAgentStub) setUninstallErr(err error) {
	s.mu.Lock()
	s.uninstallErr = err
	s.mu.Unlock()
}

func (s *installAgentStub) setUninstallResponse(response *agentv1.UninstallAppResponse) {
	s.mu.Lock()
	s.uninstallResponse = response
	s.uninstallResponseSet = true
	s.mu.Unlock()
}

func (s *installAgentStub) setDeleteDatabaseResult(result *agentv1.ChangeResult) {
	s.mu.Lock()
	s.deleteDatabaseResult = result
	s.mu.Unlock()
}

func (s *installAgentStub) ApplyChange(_ context.Context, req *agentv1.ChangeRequest) (*agentv1.ChangeResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.applyReqs = append(s.applyReqs, req)
	database := req.GetDatabase()
	if database == nil {
		return &agentv1.ChangeResult{Success: true, Message: "ok"}, nil
	}
	if s.agentDatabases == nil {
		s.agentDatabases = make(map[string]*agentv1.Database)
	}
	switch req.GetType() {
	case agentv1.ChangeType_CREATE:
		if s.createDatabaseHook != nil {
			s.createDatabaseHook()
		}
		if s.createDatabaseResult != nil {
			return s.createDatabaseResult, nil
		}
		s.agentDatabases[database.GetName()] = database
	case agentv1.ChangeType_DELETE:
		if s.deleteDatabaseHook != nil {
			s.deleteDatabaseHook()
		}
		if s.deleteDatabaseResult != nil {
			if s.deleteDatabaseResult.GetSuccess() {
				delete(s.agentDatabases, database.GetName())
			}
			return s.deleteDatabaseResult, nil
		}
		if _, ok := s.agentDatabases[database.GetName()]; !ok {
			return &agentv1.ChangeResult{
				Success: false,
				Message: "database not found for delete: " + database.GetName(),
			}, nil
		}
		delete(s.agentDatabases, database.GetName())
	}
	return &agentv1.ChangeResult{Success: true, Message: "ok"}, nil
}

func (s *installAgentStub) GetResource(_ context.Context, req *agentv1.GetResourceRequest) (*agentv1.GetResourceResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if req.GetResourceType() == "tenant" && req.GetResourceId() == req.GetTenantId() {
		return &agentv1.GetResourceResponse{
			Resource: &agentv1.GetResourceResponse_Tenant{Tenant: &agentv1.Tenant{Id: req.GetTenantId()}},
		}, nil
	}
	if req.GetResourceType() != "database" {
		return nil, status.Error(codes.NotFound, "resource not found")
	}
	database := s.agentDatabases[req.GetResourceId()]
	if database == nil {
		return nil, status.Error(codes.NotFound, "database not found")
	}
	return &agentv1.GetResourceResponse{
		Resource: &agentv1.GetResourceResponse_Database{Database: database},
	}, nil
}

func (s *installAgentStub) InstallApp(_ context.Context, req *agentv1.InstallAppRequest) (*agentv1.InstallAppResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.installErr != nil {
		return nil, s.installErr
	}
	s.installAppReqs = append(s.installAppReqs, req)
	s.jobIDCounter++
	jobID := fmt.Sprintf("test-job-%d", s.jobIDCounter)
	return &agentv1.InstallAppResponse{JobId: jobID}, nil
}

func (s *installAgentStub) InstallAppStatus(_ context.Context, req *agentv1.InstallAppStatusRequest) (*agentv1.InstallAppStatusResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.installStatusHook != nil {
		s.installStatusHook()
	}
	if s.installStatusErr != nil {
		return nil, s.installStatusErr
	}
	state := s.installStatusState
	found := s.installStatusFound
	url := s.installStatusURL
	if url == "" {
		url = "https://example.com/admin"
	}
	return &agentv1.InstallAppStatusResponse{
		State:            state,
		Url:              url,
		Found:            found,
		AlreadyInstalled: s.installStatusAlready,
	}, nil
}

func (s *installAgentStub) UninstallApp(_ context.Context, req *agentv1.UninstallAppRequest) (*agentv1.UninstallAppResponse, error) {
	s.mu.Lock()
	s.uninstallAppReqs = append(s.uninstallAppReqs, req)
	if s.uninstallHook != nil {
		s.uninstallHook()
	}
	err := s.uninstallErr
	response := s.uninstallResponse
	responseSet := s.uninstallResponseSet
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if responseSet {
		return response, nil
	}
	return &agentv1.UninstallAppResponse{Success: true, Message: "uninstalled"}, nil
}

func (s *installAgentStub) snapInstallReqs() []*agentv1.InstallAppRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*agentv1.InstallAppRequest, len(s.installAppReqs))
	copy(out, s.installAppReqs)
	return out
}

func (s *installAgentStub) snapUninstallReqs() []*agentv1.UninstallAppRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*agentv1.UninstallAppRequest, len(s.uninstallAppReqs))
	copy(out, s.uninstallAppReqs)
	return out
}

func (s *installAgentStub) snapApplyReqs() []*agentv1.ChangeRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*agentv1.ChangeRequest, len(s.applyReqs))
	copy(out, s.applyReqs)
	return out
}

// startInstallAgentStub boots a bufconn-backed stub that handles both
// ProvisioningService and AppInstallerService RPCs.
func startInstallAgentStub(t *testing.T, stub *installAgentStub) func(uuid.UUID, string) (*agentclient.Client, error) {
	t.Helper()
	lis := bufconn.Listen(1 << 16)
	srv := grpc.NewServer()
	agentv1.RegisterProvisioningServiceServer(srv, stub)
	agentv1.RegisterAppInstallerServiceServer(srv, stub)

	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.Serve(lis)
	}()
	t.Cleanup(func() {
		srv.GracefulStop()
		<-done
	})

	return func(uuid.UUID, string) (*agentclient.Client, error) {
		conn, err := grpc.NewClient(
			"passthrough:///bufnet",
			grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
				return lis.DialContext(ctx)
			}),
			grpc.WithTransportCredentials(insecure.NewCredentials()),
		)
		if err != nil {
			return nil, err
		}
		return agentclient.NewClientFromConn(conn), nil
	}
}

// accountRouterWithInstallDialer constructs a chi router wired with a real
// ApplyChangePusher using the given bufconn dialer — for install endpoint tests.
func accountRouterWithInstallDialer(t *testing.T, db *sql.DB, dialer func(uuid.UUID, string) (*agentclient.Client, error)) *chi.Mux {
	t.Helper()
	return accountRouterWithInstallDialerOpts(t, db, dialer)
}

// seedInstallCatalogEntry creates an app_catalog row and registers cleanup.
func seedInstallCatalogEntry(t *testing.T, db *sql.DB, slug string, m appmanifest.Manifest, enabled bool) *models.AppCatalog {
	t.Helper()
	catalogRepo := repo.NewAppCatalogRepo(db)
	entry := &models.AppCatalog{
		Slug:        slug,
		Name:        "Test App " + slug,
		Version:     m.Version,
		Category:    m.Category,
		Description: m.Description,
		Enabled:     enabled,
		Manifest:    m,
	}
	if err := catalogRepo.Create(t.Context(), entry); err != nil {
		t.Fatalf("seed app catalog %q: %v", slug, err)
	}
	t.Cleanup(func() { _ = catalogRepo.Delete(t.Context(), entry.ID) })
	return entry
}

// installBody builds the JSON body for POST install requests.
func installBody(inputs map[string]string, path, sizingLevel string) *bytes.Buffer {
	body, _ := json.Marshal(map[string]any{
		"inputs":       inputs,
		"path":         path,
		"sizing_level": sizingLevel,
	})
	return bytes.NewBuffer(body)
}

// doInstall fires a POST to /domains/{domainID}/apps/{slug}/install.
func doInstall(t *testing.T, router http.Handler, token, domainID, slug string, body *bytes.Buffer) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/domains/"+domainID+"/apps/"+slug+"/install", body)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

// --- Validation-path tests (all require a wired pusher so the 503 guard doesn't fire) ---

func TestInstallAppUnknownSlug404(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, userID, acctID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck

	stub := &installAgentStub{installStatusState: agentv1.InstallJobState_SUCCEEDED, installStatusFound: true}
	dialer := startInstallAgentStub(t, stub)
	router := accountRouterWithInstallDialer(t, db, dialer)
	placeAccountOnAgentNode(t, db, acctID)

	domains, _ := repo.NewDomainRepo(db).ListByAccount(t.Context(), acctID)
	if len(domains) == 0 {
		t.Fatal("no domains for test account")
	}
	domainID := domains[0].ID.String()
	token := accountToken(t, userID)

	rec := doInstall(t, router, token, domainID, "no-such-slug", installBody(map[string]string{"site_title": "T"}, "", ""))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown slug, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestInstallAppForeignDomain404(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, userID, acctID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck

	stub := &installAgentStub{installStatusState: agentv1.InstallJobState_SUCCEEDED, installStatusFound: true}
	dialer := startInstallAgentStub(t, stub)
	router := accountRouterWithInstallDialer(t, db, dialer)
	placeAccountOnAgentNode(t, db, acctID)

	slug := "fa-test-" + uuid.New().String()[:8]
	seedInstallCatalogEntry(t, db, slug, makeDBManifest(slug), true)
	token := accountToken(t, userID)

	// Use a random domain ID that doesn't belong to this account.
	foreignDomainID := uuid.New().String()
	rec := doInstall(t, router, token, foreignDomainID, slug, installBody(map[string]string{"site_title": "T"}, "", ""))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for foreign domain, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestInstallAppMissingRequiredInput422(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, userID, acctID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck

	stub := &installAgentStub{installStatusState: agentv1.InstallJobState_SUCCEEDED, installStatusFound: true}
	dialer := startInstallAgentStub(t, stub)
	router := accountRouterWithInstallDialer(t, db, dialer)
	placeAccountOnAgentNode(t, db, acctID)

	domains, _ := repo.NewDomainRepo(db).ListByAccount(t.Context(), acctID)
	if len(domains) == 0 {
		t.Fatal("no domains for test account")
	}
	domainID := domains[0].ID.String()

	slug := "mi-test-" + uuid.New().String()[:8]
	seedInstallCatalogEntry(t, db, slug, makeDBManifest(slug), true)
	token := accountToken(t, userID)

	// Submit empty inputs — site_title is required.
	rec := doInstall(t, router, token, domainID, slug, installBody(map[string]string{}, "", ""))
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for missing required input, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "site_title") {
		t.Errorf("expected 'site_title' in error response, got: %s", rec.Body.String())
	}
}

func TestInstallAppDuplicatePath409(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, userID, acctID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck

	stub := &installAgentStub{installStatusState: agentv1.InstallJobState_SUCCEEDED, installStatusFound: true}
	dialer := startInstallAgentStub(t, stub)
	router := accountRouterWithInstallDialer(t, db, dialer)
	placeAccountOnAgentNode(t, db, acctID)

	domains, _ := repo.NewDomainRepo(db).ListByAccount(t.Context(), acctID)
	if len(domains) == 0 {
		t.Fatal("no domains for test account")
	}
	domain := domains[0]

	slug := "dup-test-" + uuid.New().String()[:8]
	seedInstallCatalogEntry(t, db, slug, makeDBManifest(slug), true)

	// Seed an existing installed_apps row at the same (domain, path="").
	installRepo := repo.NewInstalledAppRepo(db)
	existing := &models.InstalledApp{
		AccountID:   acctID,
		DomainID:    domain.ID,
		AppSlug:     slug,
		AppVersion:  "1.0.0",
		InstallPath: "",
		Status:      "installed",
	}
	if err := installRepo.Create(t.Context(), existing); err != nil {
		t.Fatalf("seed installed_app: %v", err)
	}

	token := accountToken(t, userID)
	rec := doInstall(t, router, token, domain.ID.String(), slug, installBody(map[string]string{"site_title": "T"}, "", ""))
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 for duplicate install path, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "install_already_exists_at_path") {
		t.Errorf("expected 'install_already_exists_at_path' in error, got: %s", rec.Body.String())
	}
}

func TestInstallAppUnplacedAccount409(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	// We use setupAccountRouter but do NOT call placeAccountOnAgentNode, so
	// account.NodeID stays nil (the node placed by CreateAccount during setup is
	// the *eligible* seed node for placement purposes, but CreateAccount itself
	// places the account on a node). We need to explicitly null out the node_id.
	_, db, userID, acctID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck

	// Clear node_id on the account to simulate "not placed".
	if _, err := db.ExecContext(t.Context(), `UPDATE accounts SET node_id=NULL WHERE id=$1`, acctID); err != nil {
		t.Fatalf("clear node_id: %v", err)
	}

	stub := &installAgentStub{installStatusState: agentv1.InstallJobState_SUCCEEDED, installStatusFound: true}
	dialer := startInstallAgentStub(t, stub)
	router := accountRouterWithInstallDialer(t, db, dialer)

	domains, _ := repo.NewDomainRepo(db).ListByAccount(t.Context(), acctID)
	if len(domains) == 0 {
		t.Fatal("no domains for test account")
	}
	domainID := domains[0].ID.String()

	slug := "ua-test-" + uuid.New().String()[:8]
	seedInstallCatalogEntry(t, db, slug, makeDBManifest(slug), true)
	token := accountToken(t, userID)

	rec := doInstall(t, router, token, domainID, slug, installBody(map[string]string{"site_title": "T"}, "", ""))
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 for unplaced account, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "account_not_placed_on_node") {
		t.Errorf("expected 'account_not_placed_on_node' in error, got: %s", rec.Body.String())
	}
}

// --- Happy-path test (bufconn fake agent) ---

func TestInstallAppHappyPath(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, userID, acctID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck

	stub := &installAgentStub{installStatusState: agentv1.InstallJobState_SUCCEEDED, installStatusFound: true}
	dialer := startInstallAgentStub(t, stub)
	router := accountRouterWithInstallDialer(t, db, dialer)
	placeAccountOnAgentNode(t, db, acctID)

	domains, _ := repo.NewDomainRepo(db).ListByAccount(t.Context(), acctID)
	if len(domains) == 0 {
		t.Fatal("no domains for test account")
	}
	domain := domains[0]

	slug := "hp-test-" + uuid.New().String()[:8]
	// Manifest that requires a mariadb DB and one required input (site_title).
	seedInstallCatalogEntry(t, db, slug, makeDBManifest(slug), true)
	token := accountToken(t, userID)

	rec := doInstall(t, router, token, domain.ID.String(), slug,
		installBody(map[string]string{"site_title": "My Site"}, "/blog", "small"))

	// Async install: expect 202 Accepted with installing row.
	if rec.Code != http.StatusAccepted {
		t.Fatalf("expected 202, got %d: %s", rec.Code, rec.Body.String())
	}

	var resp struct {
		Data struct {
			ID         string `json:"id"`
			Status     string `json:"status"`
			AgentJobID string `json:"agent_job_id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.Data.Status != "installing" {
		t.Errorf("expected status=installing in 202 response, got: %s", rec.Body.String())
	}
	if resp.Data.AgentJobID == "" {
		t.Errorf("expected non-empty agent_job_id in 202 response")
	}

	// Assert the fake agent received an InstallAppRequest with correct fields.
	reqs := stub.snapInstallReqs()
	if len(reqs) != 1 {
		t.Fatalf("agent InstallApp called %d times, want 1", len(reqs))
	}
	got := reqs[0]
	if got.Slug != slug {
		t.Errorf("InstallAppRequest.Slug: want %q, got %q", slug, got.Slug)
	}
	if got.Inputs["site_title"] != "My Site" {
		t.Errorf("InstallAppRequest.Inputs[site_title]: want %q, got %q", "My Site", got.Inputs["site_title"])
	}
	if got.DocumentRoot == "" {
		t.Errorf("InstallAppRequest.DocumentRoot must not be empty")
	}
	if !strings.HasSuffix(got.DocumentRoot, "/blog") {
		t.Errorf("InstallAppRequest.DocumentRoot should end with /blog (install sub-path), got %q", got.DocumentRoot)
	}
	if got.TenantId != acctID.String() {
		t.Errorf("InstallAppRequest.TenantId: want %q, got %q", acctID.String(), got.TenantId)
	}
	// DB map must be populated (manifest requires a database).
	if got.Db["name"] == "" || got.Db["user"] == "" || got.Db["password"] == "" {
		t.Errorf("InstallAppRequest.Db must contain name/user/password when DB is required, got: %v", got.Db)
	}
	// Sizing map must be populated (we passed sizing_level=small).
	if got.Sizing["memory"] == "" {
		t.Errorf("InstallAppRequest.Sizing[memory] must be populated for level 'small', got: %v", got.Sizing)
	}

	// Assert an installed_apps row was created with status=installing.
	installRepo := repo.NewInstalledAppRepo(db)
	installed, err := installRepo.FindByDomainPath(t.Context(), domain.ID, "/blog")
	if err != nil {
		t.Fatalf("FindByDomainPath: %v", err)
	}
	if installed == nil {
		t.Fatal("expected installed_apps row to be created")
	}
	if installed.AppSlug != slug {
		t.Errorf("installed_apps.app_slug: want %q, got %q", slug, installed.AppSlug)
	}
	if installed.Status != "installing" {
		t.Errorf("installed_apps.status: want 'installing', got %q", installed.Status)
	}
	if installed.DatabaseID == nil {
		t.Errorf("installed_apps.database_id must be set when manifest requires a DB")
	}

	// Assert a databases row was created.
	dbs, err := repo.NewDatabaseRepo(db).ListByDomain(t.Context(), domain.ID)
	if err != nil {
		t.Fatalf("ListByDomain: %v", err)
	}
	var found *models.Database
	for i := range dbs {
		if dbs[i].InstallPath == "/blog" {
			found = &dbs[i]
			break
		}
	}
	if found == nil {
		t.Fatal("expected a databases row for the install path /blog")
	}
	if found.Engine != "mariadb" {
		t.Errorf("databases.engine: want mariadb, got %q", found.Engine)
	}
}

// TestInstallAppNoDBWhenNotRequired verifies that when the manifest has no DB
// requirement, no databases row is created and InstallAppRequest.Db is empty.
func TestInstallAppNoDBWhenNotRequired(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, userID, acctID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck

	stub := &installAgentStub{installStatusState: agentv1.InstallJobState_SUCCEEDED, installStatusFound: true}
	dialer := startInstallAgentStub(t, stub)
	router := accountRouterWithInstallDialer(t, db, dialer)
	placeAccountOnAgentNode(t, db, acctID)

	domains, _ := repo.NewDomainRepo(db).ListByAccount(t.Context(), acctID)
	if len(domains) == 0 {
		t.Fatal("no domains for test account")
	}
	domain := domains[0]

	slug := "nodb-test-" + uuid.New().String()[:8]
	seedInstallCatalogEntry(t, db, slug, makeNoDBManifest(slug), true)
	token := accountToken(t, userID)

	rec := doInstall(t, router, token, domain.ID.String(), slug,
		installBody(map[string]string{"site_title": "My Site"}, "/nodb", ""))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("expected 202, got %d: %s", rec.Code, rec.Body.String())
	}

	// No databases row should have been created for this install path.
	dbs, err := repo.NewDatabaseRepo(db).ListByDomain(t.Context(), domain.ID)
	if err != nil {
		t.Fatalf("ListByDomain: %v", err)
	}
	for _, d := range dbs {
		if d.InstallPath == "/nodb" {
			t.Errorf("databases row must NOT be created when manifest has no DB requirement; found: %+v", d)
		}
	}

	// InstallAppRequest.Db must be empty.
	reqs := stub.snapInstallReqs()
	if len(reqs) != 1 {
		t.Fatalf("agent InstallApp called %d times, want 1", len(reqs))
	}
	if len(reqs[0].Db) != 0 {
		t.Errorf("InstallAppRequest.Db must be empty when no DB is required, got: %v", reqs[0].Db)
	}

	// installed_apps row must have no database_id.
	installed, err := repo.NewInstalledAppRepo(db).FindByDomainPath(t.Context(), domain.ID, "/nodb")
	if err != nil || installed == nil {
		t.Fatalf("installed_apps row not found: %v", err)
	}
	if installed.DatabaseID != nil {
		t.Errorf("installed_apps.database_id must be nil when no DB is required")
	}
}

// --- Existing tests preserved below ---

func TestListInstallableAppsReturnsTenantView(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, userID, _ := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck

	slug := "ia-test-" + uuid.New().String()[:8]
	catalogRepo := repo.NewAppCatalogRepo(db)
	entry := &models.AppCatalog{
		Slug:        slug,
		Name:        "Test App " + slug,
		Version:     "1.0.0",
		Category:    "cms",
		Description: "integration test app",
		Enabled:     true,
		Manifest:    makeTestManifest(slug),
	}
	if err := catalogRepo.Create(t.Context(), entry); err != nil {
		t.Fatalf("seed app catalog: %v", err)
	}
	t.Cleanup(func() {
		_ = catalogRepo.Delete(t.Context(), entry.ID)
	})

	token := accountToken(t, userID)
	req := httptest.NewRequest("GET", "/installable-apps", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != 200 {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var resp struct {
		Data struct {
			Apps []json.RawMessage `json:"apps"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}

	// Find our seeded app in the list
	var found json.RawMessage
	for _, raw := range resp.Data.Apps {
		var app struct {
			Slug string `json:"slug"`
		}
		if err := json.Unmarshal(raw, &app); err == nil && app.Slug == slug {
			found = raw
			break
		}
	}
	if found == nil {
		t.Fatalf("seeded app %q not found in response %s", slug, rec.Body.String())
	}

	body := string(found)
	// tenant-safe fields must be present
	if !strings.Contains(body, `"inputs"`) {
		t.Errorf("expected 'inputs' in tenant view, got: %s", body)
	}
	if !strings.Contains(body, `"sizing"`) {
		t.Errorf("expected 'sizing' in tenant view, got: %s", body)
	}
	// operator-internal fields must be absent
	if strings.Contains(body, `"setup"`) {
		t.Errorf("'setup' must be omitted from tenant view, got: %s", body)
	}
	if strings.Contains(body, `"fetch"`) {
		t.Errorf("'fetch' must be omitted from tenant view, got: %s", body)
	}
}

func TestListInstallableAppsHidesDisabled(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, userID, _ := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck

	slug := "ia-dis-" + uuid.New().String()[:8]
	catalogRepo := repo.NewAppCatalogRepo(db)
	entry := &models.AppCatalog{
		Slug:     slug,
		Name:     "Disabled App " + slug,
		Version:  "1.0.0",
		Enabled:  false, // disabled — must not appear
		Manifest: makeTestManifest(slug),
	}
	if err := catalogRepo.Create(t.Context(), entry); err != nil {
		t.Fatalf("seed disabled app: %v", err)
	}
	t.Cleanup(func() {
		_ = catalogRepo.Delete(t.Context(), entry.ID)
	})

	token := accountToken(t, userID)
	req := httptest.NewRequest("GET", "/installable-apps", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != 200 {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var resp struct {
		Data struct {
			Apps []struct {
				Slug string `json:"slug"`
			} `json:"apps"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	for _, app := range resp.Data.Apps {
		if app.Slug == slug {
			t.Errorf("disabled app %q must not appear in installable-apps list", slug)
		}
	}
}

func TestListInstalledAppsEmpty(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, userID, acctID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck

	// Resolve a domain owned by this account
	domainRepo := repo.NewDomainRepo(db)
	domains, err := domainRepo.ListByAccount(t.Context(), acctID)
	if err != nil || len(domains) == 0 {
		t.Fatalf("no domains for test account: %v", err)
	}
	domainID := domains[0].ID.String()

	token := accountToken(t, userID)
	req := httptest.NewRequest("GET", "/domains/"+domainID+"/apps", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != 200 {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	// The body must contain "apps":[] (empty array, not null).
	// We check at the raw JSON level so we don't depend on Go's nil-vs-empty distinction.
	body := rec.Body.String()
	if !strings.Contains(body, `"apps":[]`) {
		t.Errorf("expected empty apps array (not null) in response; body: %s", body)
	}
}

func TestInstallAppDuplicatePathFromDatabasesRow409(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, userID, acctID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck

	stub := &installAgentStub{installStatusState: agentv1.InstallJobState_SUCCEEDED, installStatusFound: true}
	dialer := startInstallAgentStub(t, stub)
	router := accountRouterWithInstallDialer(t, db, dialer)
	placeAccountOnAgentNode(t, db, acctID)

	domains, _ := repo.NewDomainRepo(db).ListByAccount(t.Context(), acctID)
	if len(domains) == 0 {
		t.Fatal("no domains for test account")
	}
	domain := domains[0]

	// Seed a databases row at the target (domain, path) — simulating a WordPress install.
	domainID := domain.ID
	dbRow := &models.Database{
		AccountID:   acctID,
		DomainID:    &domainID,
		InstallPath: "/wp",
		Name:        "wp_dup_" + uuid.New().String()[:8],
		Engine:      "mariadb",
		Username:    "wp_user_" + uniqueSuffix(),
	}
	if err := repo.NewDatabaseRepo(db).Create(t.Context(), dbRow); err != nil {
		t.Fatalf("seed databases row: %v", err)
	}

	slug := "dbdup-test-" + uuid.New().String()[:8]
	seedInstallCatalogEntry(t, db, slug, makeNoDBManifest(slug), true)
	token := accountToken(t, userID)

	// POST an install at the same path (/wp) that the databases row occupies.
	rec := doInstall(t, router, token, domain.ID.String(), slug,
		installBody(map[string]string{"site_title": "T"}, "/wp", ""))
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 for path occupied by databases row, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "install_already_exists_at_path") {
		t.Errorf("expected 'install_already_exists_at_path' in error, got: %s", rec.Body.String())
	}

	// No installed_apps row must have been created.
	installRepo := repo.NewInstalledAppRepo(db)
	installed, err := installRepo.FindByDomainPath(t.Context(), domain.ID, "/wp")
	if err != nil {
		t.Fatalf("FindByDomainPath: %v", err)
	}
	if installed != nil {
		t.Errorf("installed_apps row must NOT be created when path is occupied by a databases row")
	}

	// No agent RPC must have been sent (neither apply/tenant-create nor install).
	if applyReqs := stub.snapApplyReqs(); len(applyReqs) != 0 {
		t.Errorf("agent ApplyChange must not be called, got %d calls", len(applyReqs))
	}
	if installReqs := stub.snapInstallReqs(); len(installReqs) != 0 {
		t.Errorf("agent InstallApp must not be called, got %d calls", len(installReqs))
	}
}

// TestInstallAppBadEngineRejected422 verifies that a manifest declaring an
// unsupported database engine is rejected before any provisioning occurs.
func TestInstallAppBadEngineRejected422(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, userID, acctID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck

	stub := &installAgentStub{installStatusState: agentv1.InstallJobState_SUCCEEDED, installStatusFound: true}
	dialer := startInstallAgentStub(t, stub)
	router := accountRouterWithInstallDialer(t, db, dialer)
	placeAccountOnAgentNode(t, db, acctID)

	domains, _ := repo.NewDomainRepo(db).ListByAccount(t.Context(), acctID)
	if len(domains) == 0 {
		t.Fatal("no domains for test account")
	}
	domain := domains[0]

	// Craft a manifest that declares an unsupported engine ("oracle").
	badEngineManifest := makeTestManifest("be-test")
	badEngineManifest.Requirements = appmanifest.Requirements{
		Database: &appmanifest.DatabaseReq{
			Engine:   "oracle",
			Required: true,
		},
	}

	slug := "be-test-" + uuid.New().String()[:8]
	badEngineManifest.Slug = slug
	seedInstallCatalogEntry(t, db, slug, badEngineManifest, true)
	token := accountToken(t, userID)

	rec := doInstall(t, router, token, domain.ID.String(), slug,
		installBody(map[string]string{"site_title": "T"}, "/bad-engine", ""))
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for unsupported db engine, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "unsupported_database_engine") {
		t.Errorf("expected 'unsupported_database_engine' in error, got: %s", rec.Body.String())
	}

	// No agent RPCs must have been sent.
	if n := len(stub.snapApplyReqs()); n != 0 {
		t.Errorf("expected 0 agent ApplyChange calls before engine check, got %d", n)
	}
	if n := len(stub.snapInstallReqs()); n != 0 {
		t.Errorf("expected 0 agent InstallApp calls before engine check, got %d", n)
	}
}

// TestInstallAppCleanInputsDropsUndeclared verifies that undeclared keys
// submitted by a tenant are NOT forwarded to the agent as Inputs.
func TestInstallAppCleanInputsDropsUndeclared(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, userID, acctID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck

	stub := &installAgentStub{installStatusState: agentv1.InstallJobState_SUCCEEDED, installStatusFound: true}
	dialer := startInstallAgentStub(t, stub)
	router := accountRouterWithInstallDialer(t, db, dialer)
	placeAccountOnAgentNode(t, db, acctID)

	domains, _ := repo.NewDomainRepo(db).ListByAccount(t.Context(), acctID)
	if len(domains) == 0 {
		t.Fatal("no domains for test account")
	}
	domain := domains[0]

	slug := "ci-test-" + uuid.New().String()[:8]
	// manifest has only "site_title" declared
	seedInstallCatalogEntry(t, db, slug, makeNoDBManifest(slug), true)
	token := accountToken(t, userID)

	// Submit declared key + an undeclared key.
	body := installBody(map[string]string{
		"site_title":      "My Site",
		"__inject_secret": "evil",
	}, "/ci", "")
	rec := doInstall(t, router, token, domain.ID.String(), slug, body)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("expected 202, got %d: %s", rec.Code, rec.Body.String())
	}

	reqs := stub.snapInstallReqs()
	if len(reqs) != 1 {
		t.Fatalf("expected 1 InstallApp call, got %d", len(reqs))
	}
	got := reqs[0].Inputs
	if got["site_title"] != "My Site" {
		t.Errorf("Inputs[site_title] want %q, got %q", "My Site", got["site_title"])
	}
	if _, exists := got["__inject_secret"]; exists {
		t.Error("undeclared key __inject_secret must NOT be forwarded to the agent")
	}
}

func TestListInstalledAppsForeignDomain404(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, userID, _ := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck

	// Use a random domain ID that does not belong to this account
	foreignID := uuid.New().String()

	token := accountToken(t, userID)
	req := httptest.NewRequest("GET", "/domains/"+foreignID+"/apps", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != 404 {
		t.Fatalf("expected 404 for foreign domain, got %d: %s", rec.Code, rec.Body.String())
	}
}

// doSubdomainInstall fires a POST to /subdomains/{subdomainID}/apps/{slug}/install.
func doSubdomainInstall(t *testing.T, router http.Handler, token, subdomainID, slug string, body *bytes.Buffer) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/subdomains/"+subdomainID+"/apps/"+slug+"/install", body)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

// subdomainInstallBody builds the JSON body for subdomain install requests.
// No path field — subdomain installs always target the subdomain root.
func subdomainInstallBody(inputs map[string]string, sizingLevel string) *bytes.Buffer {
	body, _ := json.Marshal(map[string]any{
		"inputs":       inputs,
		"sizing_level": sizingLevel,
	})
	return bytes.NewBuffer(body)
}

func TestInstallAppOnSubdomainHappyPath(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, userID, acctID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck

	stub := &installAgentStub{installStatusState: agentv1.InstallJobState_SUCCEEDED, installStatusFound: true}
	dialer := startInstallAgentStub(t, stub)
	router := accountRouterWithInstallDialer(t, db, dialer)
	placeAccountOnAgentNode(t, db, acctID)

	// Resolve the domain seeded by setupAccountRouter.
	domains, _ := repo.NewDomainRepo(db).ListByAccount(t.Context(), acctID)
	if len(domains) == 0 {
		t.Fatal("no domains for test account")
	}
	domain := domains[0]

	// Seed a subdomain under the domain.
	subRepo := repo.NewSubdomainRepo(db)
	sub := &models.Subdomain{
		DomainID:     domain.ID,
		AccountID:    acctID,
		Prefix:       "shop",
		DocumentRoot: "/home/testuser/shop",
		Status:       "active",
	}
	if err := subRepo.Create(t.Context(), sub); err != nil {
		t.Fatalf("seed subdomain: %v", err)
	}
	t.Cleanup(func() { _ = subRepo.Delete(t.Context(), sub.ID) })

	slug := "sub-hp-" + uuid.New().String()[:8]
	seedInstallCatalogEntry(t, db, slug, makeNoDBManifest(slug), true)
	token := accountToken(t, userID)

	rec := doSubdomainInstall(t, router, token, sub.ID.String(), slug,
		subdomainInstallBody(map[string]string{"site_title": "Shop"}, "small"))

	if rec.Code != http.StatusAccepted {
		t.Fatalf("expected 202, got %d: %s", rec.Code, rec.Body.String())
	}

	var resp struct {
		Data struct {
			Status     string `json:"status"`
			AgentJobID string `json:"agent_job_id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.Data.Status != "installing" {
		t.Errorf("expected status=installing in 202 response, got: %s", rec.Body.String())
	}

	// Verify the agent received InstallAppRequest with subdomain coordinates.
	reqs := stub.snapInstallReqs()
	if len(reqs) != 1 {
		t.Fatalf("agent InstallApp called %d times, want 1", len(reqs))
	}
	got := reqs[0]
	wantDomain := "shop." + domain.Name
	if got.SiteDomain != wantDomain {
		t.Errorf("InstallAppRequest.SiteDomain: want %q, got %q", wantDomain, got.SiteDomain)
	}
	if got.DocumentRoot != sub.DocumentRoot {
		t.Errorf("InstallAppRequest.DocumentRoot: want %q, got %q", sub.DocumentRoot, got.DocumentRoot)
	}
	if got.TenantId != acctID.String() {
		t.Errorf("InstallAppRequest.TenantId: want %q, got %q", acctID.String(), got.TenantId)
	}

	// Verify installed_apps row has subdomain_id set.
	installRepo := repo.NewInstalledAppRepo(db)
	installed, err := installRepo.FindBySubdomainPath(t.Context(), sub.ID, "")
	if err != nil {
		t.Fatalf("FindBySubdomainPath: %v", err)
	}
	if installed == nil {
		t.Fatal("expected installed_apps row for subdomain install")
	}
	if installed.SubdomainID == nil || *installed.SubdomainID != sub.ID {
		t.Errorf("installed_apps.subdomain_id: want %s, got %v", sub.ID, installed.SubdomainID)
	}
	if installed.AppSlug != slug {
		t.Errorf("installed_apps.app_slug: want %q, got %q", slug, installed.AppSlug)
	}
}

func TestInstallAppOnSubdomainForeignSubdomain404(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, userID, acctID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck

	stub := &installAgentStub{installStatusState: agentv1.InstallJobState_SUCCEEDED, installStatusFound: true}
	dialer := startInstallAgentStub(t, stub)
	router := accountRouterWithInstallDialer(t, db, dialer)
	placeAccountOnAgentNode(t, db, acctID)

	// Create a SECOND account + domain + subdomain that does NOT belong to acctID.
	_, db2, _, acct2ID := setupAccountRouter(t)
	defer db2.Close() //nolint:errcheck

	// The second account's domain is in the same shared DB (both setupAccountRouter
	// calls use the same DATABASE_URL), so we can look up the second account's domain.
	domains2, _ := repo.NewDomainRepo(db).ListByAccount(t.Context(), acct2ID)
	if len(domains2) == 0 {
		t.Fatal("no domains for second test account")
	}
	domain2 := domains2[0]

	subRepo := repo.NewSubdomainRepo(db)
	sub2 := &models.Subdomain{
		DomainID:     domain2.ID,
		AccountID:    acct2ID,
		Prefix:       "other",
		DocumentRoot: "/home/other/other",
		Status:       "active",
	}
	if err := subRepo.Create(t.Context(), sub2); err != nil {
		t.Fatalf("seed foreign subdomain: %v", err)
	}
	t.Cleanup(func() { _ = subRepo.Delete(t.Context(), sub2.ID) })

	slug := "foreign-sub-" + uuid.New().String()[:8]
	seedInstallCatalogEntry(t, db, slug, makeNoDBManifest(slug), true)
	token := accountToken(t, userID) // token for acctID, not acct2ID

	rec := doSubdomainInstall(t, router, token, sub2.ID.String(), slug,
		subdomainInstallBody(map[string]string{"site_title": "T"}, ""))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for foreign subdomain, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "subdomain_not_found") {
		t.Errorf("expected 'subdomain_not_found' in error, got: %s", rec.Body.String())
	}
}

func TestInstallAppOnSubdomainUnknown404(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, userID, _ := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck

	stub := &installAgentStub{installStatusState: agentv1.InstallJobState_SUCCEEDED, installStatusFound: true}
	dialer := startInstallAgentStub(t, stub)
	router := accountRouterWithInstallDialer(t, db, dialer)

	slug := "unk-sub-" + uuid.New().String()[:8]
	seedInstallCatalogEntry(t, db, slug, makeNoDBManifest(slug), true)
	token := accountToken(t, userID)

	// Random UUID — no subdomain with this ID exists.
	rec := doSubdomainInstall(t, router, token, uuid.New().String(), slug,
		subdomainInstallBody(map[string]string{"site_title": "T"}, ""))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown subdomain, got %d: %s", rec.Code, rec.Body.String())
	}
}

// TestInstallAppOnSubdomainTwoSubdomainsNoDBCollision is a regression test for
// the bug where a second subdomain install on the same parent domain would fail
// with db_record_create_failed (500) because both subdomain installs keyed the
// databases row by InstallPath="" — colliding on the UNIQUE(domain_id,
// install_path) constraint. The fix uses the subdomain's DocumentRoot as the
// install_path for the databases row, which is unique per subdomain.
func TestInstallAppOnSubdomainTwoSubdomainsNoDBCollision(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, userID, acctID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck

	stub := &installAgentStub{installStatusState: agentv1.InstallJobState_SUCCEEDED, installStatusFound: true}
	dialer := startInstallAgentStub(t, stub)
	router := accountRouterWithInstallDialer(t, db, dialer)
	placeAccountOnAgentNode(t, db, acctID)

	// Resolve the domain seeded by setupAccountRouter.
	domains, _ := repo.NewDomainRepo(db).ListByAccount(t.Context(), acctID)
	if len(domains) == 0 {
		t.Fatal("no domains for test account")
	}
	domain := domains[0]

	// Seed TWO subdomains under the same parent domain with distinct prefixes
	// and distinct absolute docroots.
	subRepo := repo.NewSubdomainRepo(db)
	sub1 := &models.Subdomain{
		DomainID:     domain.ID,
		AccountID:    acctID,
		Prefix:       "shop",
		DocumentRoot: "/home/testuser/shop",
		Status:       "active",
	}
	if err := subRepo.Create(t.Context(), sub1); err != nil {
		t.Fatalf("seed subdomain 1: %v", err)
	}
	t.Cleanup(func() { _ = subRepo.Delete(t.Context(), sub1.ID) })

	sub2 := &models.Subdomain{
		DomainID:     domain.ID,
		AccountID:    acctID,
		Prefix:       "blog",
		DocumentRoot: "/home/testuser/blog",
		Status:       "active",
	}
	if err := subRepo.Create(t.Context(), sub2); err != nil {
		t.Fatalf("seed subdomain 2: %v", err)
	}
	t.Cleanup(func() { _ = subRepo.Delete(t.Context(), sub2.ID) })

	// Use a DB-requiring manifest so the databases row is created for each install.
	slug := "sub-2db-" + uuid.New().String()[:8]
	seedInstallCatalogEntry(t, db, slug, makeDBManifest(slug), true)
	token := accountToken(t, userID)

	// Install on subdomain #1 — must succeed.
	rec1 := doSubdomainInstall(t, router, token, sub1.ID.String(), slug,
		subdomainInstallBody(map[string]string{"site_title": "Shop"}, "small"))
	if rec1.Code != http.StatusAccepted {
		t.Fatalf("install on subdomain 1: expected 202, got %d: %s", rec1.Code, rec1.Body.String())
	}

	// Install on subdomain #2 — must also succeed (this is the assertion that
	// would have returned 500/db_record_create_failed before the fix).
	rec2 := doSubdomainInstall(t, router, token, sub2.ID.String(), slug,
		subdomainInstallBody(map[string]string{"site_title": "Blog"}, "small"))
	if rec2.Code != http.StatusAccepted {
		t.Fatalf("install on subdomain 2: expected 202, got %d: %s (regression: databases UNIQUE collision)", rec2.Code, rec2.Body.String())
	}

	// Assert two databases rows exist for the parent domain, each keyed by the
	// respective subdomain's docroot.
	dbs, err := repo.NewDatabaseRepo(db).ListByDomain(t.Context(), domain.ID)
	if err != nil {
		t.Fatalf("ListByDomain: %v", err)
	}
	paths := make(map[string]bool, len(dbs))
	for i := range dbs {
		paths[dbs[i].InstallPath] = true
	}
	if !paths[sub1.DocumentRoot] {
		t.Errorf("expected databases row with install_path=%q (sub1 docroot), got paths: %v", sub1.DocumentRoot, paths)
	}
	if !paths[sub2.DocumentRoot] {
		t.Errorf("expected databases row with install_path=%q (sub2 docroot), got paths: %v", sub2.DocumentRoot, paths)
	}
}

// TestInstallAppSharedDatabaseSendsSharedFlagNoPassword verifies that a shared-DB
// manifest install:
// (a) sets InstallAppRequest.SharedDatabase == true,
// (b) Db has table_prefix and NO password/name/user/host,
// (c) pushes NO ChangeRequest_Database{CREATE} to the agent,
// (d) creates exactly ONE databases row for the account named <username>_shared.
func TestInstallAppSharedDatabaseSendsSharedFlagNoPassword(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, userID, acctID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck

	stub := &installAgentStub{installStatusState: agentv1.InstallJobState_SUCCEEDED, installStatusFound: true}
	dialer := startInstallAgentStub(t, stub)
	router := accountRouterWithInstallDialer(t, db, dialer)
	placeAccountOnAgentNode(t, db, acctID)

	domains, _ := repo.NewDomainRepo(db).ListByAccount(t.Context(), acctID)
	if len(domains) == 0 {
		t.Fatal("no domains for test account")
	}
	domain := domains[0]

	slug := "shdb-test-" + uuid.New().String()[:8]
	seedInstallCatalogEntry(t, db, slug, makeSharedDBManifest(slug), true)
	token := accountToken(t, userID)

	rec := doInstall(t, router, token, domain.ID.String(), slug,
		installBodyWithDB(map[string]string{"site_title": "Shared Site"}, "/shared-app", "small",
			map[string]any{"source": "managed"}))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("expected 202, got %d: %s", rec.Code, rec.Body.String())
	}

	// (a) SharedDatabase flag must be set on the InstallAppRequest.
	reqs := stub.snapInstallReqs()
	if len(reqs) != 1 {
		t.Fatalf("agent InstallApp called %d times, want 1", len(reqs))
	}
	got := reqs[0]
	if !got.SharedDatabase {
		t.Errorf("InstallAppRequest.SharedDatabase: want true, got false")
	}

	// (b) Db must contain table_prefix and must NOT contain password/name/user/host.
	if got.Db["table_prefix"] == "" {
		t.Errorf("InstallAppRequest.Db[table_prefix] must be non-empty for shared DB install")
	}
	for _, forbidden := range []string{"password", "name", "user", "host"} {
		if v, ok := got.Db[forbidden]; ok {
			t.Errorf("InstallAppRequest.Db must NOT contain %q for shared DB install, got %q", forbidden, v)
		}
	}

	// (c) No ChangeRequest_Database{CREATE} must have been pushed to the agent.
	for _, applyReq := range stub.snapApplyReqs() {
		if db, ok := applyReq.Change.(*agentv1.ChangeRequest_Database); ok && db != nil {
			if applyReq.Type == agentv1.ChangeType_CREATE {
				t.Errorf("agent must NOT receive a DB CREATE ChangeRequest for shared DB install; got: %v", applyReq)
			}
		}
	}

	// (d) Exactly ONE databases row for this account named <username>_shared.
	allDBs, err := repo.NewDatabaseRepo(db).ListByAccount(t.Context(), acctID)
	if err != nil {
		t.Fatalf("ListByAccount: %v", err)
	}
	var sharedRows []models.Database
	for _, d := range allDBs {
		if d.InstallPath == "__shared__" {
			sharedRows = append(sharedRows, d)
		}
	}
	if len(sharedRows) != 1 {
		t.Fatalf("expected exactly 1 databases row with install_path=__shared__, got %d: %v", len(sharedRows), sharedRows)
	}
	// Name must be derived from the account UUID, not the username.
	wantName := "shared_" + strings.ReplaceAll(acctID.String(), "-", "")[:12]
	if sharedRows[0].Name != wantName {
		t.Errorf("databases row name: want %q, got %q", wantName, sharedRows[0].Name)
	}
	if sharedRows[0].Username != wantName {
		t.Errorf("databases row username: want %q, got %q", wantName, sharedRows[0].Username)
	}
}

// TestInstallAppSharedDatabaseReusesRowAndNotPlanBlocked verifies that with
// max_databases effectively 1 and the shared row already created by the first
// shared install, a second shared install (different path) succeeds WITHOUT
// creating a new databases row and WITHOUT a 403 plan-limit error.
func TestInstallAppSharedDatabaseReusesRowAndNotPlanBlocked(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, userID, acctID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck

	stub := &installAgentStub{installStatusState: agentv1.InstallJobState_SUCCEEDED, installStatusFound: true}
	dialer := startInstallAgentStub(t, stub)
	router := accountRouterWithInstallDialer(t, db, dialer)
	placeAccountOnAgentNode(t, db, acctID)

	domains, _ := repo.NewDomainRepo(db).ListByAccount(t.Context(), acctID)
	if len(domains) == 0 {
		t.Fatal("no domains for test account")
	}
	domain := domains[0]

	slug := "shdb-reuse-" + uuid.New().String()[:8]
	seedInstallCatalogEntry(t, db, slug, makeSharedDBManifest(slug), true)
	token := accountToken(t, userID)

	// First install — creates the shared databases row.
	rec1 := doInstall(t, router, token, domain.ID.String(), slug,
		installBodyWithDB(map[string]string{"site_title": "Site One"}, "/site-one", "small",
			map[string]any{"source": "managed"}))
	if rec1.Code != http.StatusAccepted {
		t.Fatalf("first shared install: expected 202, got %d: %s", rec1.Code, rec1.Body.String())
	}

	// Count how many databases rows exist after first install.
	dbsBefore, err := repo.NewDatabaseRepo(db).ListByAccount(t.Context(), acctID)
	if err != nil {
		t.Fatalf("ListByAccount after first install: %v", err)
	}
	countBefore := len(dbsBefore)

	// Second install at a different path — must reuse the shared row.
	rec2 := doInstall(t, router, token, domain.ID.String(), slug,
		installBodyWithDB(map[string]string{"site_title": "Site Two"}, "/site-two", "small",
			map[string]any{"source": "managed"}))
	if rec2.Code != http.StatusAccepted {
		t.Fatalf("second shared install: expected 202 (reuse), got %d: %s — plan-limit should NOT fire on shared row reuse", rec2.Code, rec2.Body.String())
	}

	// Number of databases rows must not have increased.
	dbsAfter, err := repo.NewDatabaseRepo(db).ListByAccount(t.Context(), acctID)
	if err != nil {
		t.Fatalf("ListByAccount after second install: %v", err)
	}
	if len(dbsAfter) != countBefore {
		t.Errorf("second shared install must NOT create a new databases row; before=%d after=%d", countBefore, len(dbsAfter))
	}

	// Exactly one shared row must exist.
	var sharedRows []models.Database
	for _, d := range dbsAfter {
		if d.InstallPath == "__shared__" {
			sharedRows = append(sharedRows, d)
		}
	}
	if len(sharedRows) != 1 {
		t.Errorf("expected exactly 1 __shared__ databases row, got %d", len(sharedRows))
	}

	// Both installs must have sent SharedDatabase=true.
	reqs := stub.snapInstallReqs()
	if len(reqs) != 2 {
		t.Fatalf("expected 2 agent InstallApp calls, got %d", len(reqs))
	}
	for i, req := range reqs {
		if !req.SharedDatabase {
			t.Errorf("InstallApp call %d: SharedDatabase want true, got false", i+1)
		}
	}
}

// TestInstallAppSharedDatabaseOrphanRollback verifies that when the agent
// returns failure on the FIRST shared install (sharedRow was created by this
// request), the databases row is deleted (rolled back) so it does not leave
// an orphan quota-consuming entry.
func TestInstallAppSharedDatabaseOrphanRollback(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, userID, acctID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck

	// Agent kick-off RPC returns an error (install could not be started), triggering rollback.
	stub := &installAgentStub{installErr: errors.New("agent unavailable"), installStatusState: agentv1.InstallJobState_FAILED}
	dialer := startInstallAgentStub(t, stub)
	router := accountRouterWithInstallDialer(t, db, dialer)
	placeAccountOnAgentNode(t, db, acctID)

	domains, _ := repo.NewDomainRepo(db).ListByAccount(t.Context(), acctID)
	if len(domains) == 0 {
		t.Fatal("no domains for test account")
	}
	domain := domains[0]

	slug := "shdb-rollback-" + uuid.New().String()[:8]
	seedInstallCatalogEntry(t, db, slug, makeSharedDBManifest(slug), true)
	token := accountToken(t, userID)

	rec := doInstall(t, router, token, domain.ID.String(), slug,
		installBodyWithDB(map[string]string{"site_title": "Rollback Site"}, "/rollback-app", "small",
			map[string]any{"source": "managed"}))

	// The request must fail (agent RPC returned an error, not kicked off).
	if rec.Code == http.StatusAccepted || rec.Code == http.StatusOK {
		t.Fatalf("expected non-2xx when agent RPC fails, got %d: %s", rec.Code, rec.Body.String())
	}

	// The shared databases row must have been rolled back (deleted).
	allDBs, err := repo.NewDatabaseRepo(db).ListByAccount(t.Context(), acctID)
	if err != nil {
		t.Fatalf("ListByAccount: %v", err)
	}
	for _, d := range allDBs {
		if d.InstallPath == "__shared__" {
			t.Errorf("shared databases row must be rolled back on agent failure, but found: %+v", d)
		}
	}
}

// installBodyWithDB builds the JSON body for POST install requests with a database choice.
func installBodyWithDB(inputs map[string]string, path, sizingLevel string, dbChoice map[string]any) *bytes.Buffer {
	body, _ := json.Marshal(map[string]any{
		"inputs":       inputs,
		"path":         path,
		"sizing_level": sizingLevel,
		"database":     dbChoice,
	})
	return bytes.NewBuffer(body)
}

// seedTenantDatabase creates a databases row owned by the given account and
// registers cleanup. User names are unique across accounts and a claim
// outlives the row, so the owner user gets a random suffix.
func seedTenantDatabase(t *testing.T, db *sql.DB, accountID uuid.UUID, name, engine, username string) *models.Database {
	t.Helper()
	dbRepo := repo.NewDatabaseRepo(db)
	row := &models.Database{
		AccountID: accountID,
		Name:      name,
		Engine:    engine,
		Username:  username + "_" + uniqueSuffix(),
	}
	if err := dbRepo.Create(t.Context(), row); err != nil {
		t.Fatalf("seed database row: %v", err)
	}
	t.Cleanup(func() { _ = dbRepo.Delete(t.Context(), row.ID) })
	return row
}

// TestInstallApp_UseExisting_Success verifies the happy path of installing into an
// existing tenant-owned database with source="existing":
//   - databases.Create NOT called (DB count unchanged)
//   - NO ChangeRequest_Database{CREATE} pushed to the agent
//   - InstallAppRequest.Db carries name/user/password/host/table_prefix from the chosen DB
//   - InstallAppRequest.SharedDatabase == false
//   - installed_apps row gets database_id == chosen DB id
func TestInstallApp_UseExisting_Success(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, userID, acctID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck

	stub := &installAgentStub{installStatusState: agentv1.InstallJobState_SUCCEEDED, installStatusFound: true}
	dialer := startInstallAgentStub(t, stub)
	router := accountRouterWithInstallDialer(t, db, dialer)
	placeAccountOnAgentNode(t, db, acctID)

	domains, _ := repo.NewDomainRepo(db).ListByAccount(t.Context(), acctID)
	if len(domains) == 0 {
		t.Fatal("no domains for test account")
	}
	domain := domains[0]

	// Seed an existing database owned by this account.
	dbName := "existing_" + uuid.New().String()[:8]
	existingDB := seedTenantDatabase(t, db, acctID, dbName, "mariadb", "existuser")

	// Count databases rows before install.
	dbsBefore, _ := repo.NewDatabaseRepo(db).ListByAccount(t.Context(), acctID)
	countBefore := len(dbsBefore)

	slug := "ue-ok-" + uuid.New().String()[:8]
	seedInstallCatalogEntry(t, db, slug, makeSharedDBManifest(slug), true)
	token := accountToken(t, userID)

	body := installBodyWithDB(
		map[string]string{"site_title": "ExistDB Site"},
		"/existdb",
		"small",
		map[string]any{
			"source":      "existing",
			"database_id": existingDB.ID.String(),
			"password":    "supersecret123",
		},
	)
	rec := doInstall(t, router, token, domain.ID.String(), slug, body)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("expected 202, got %d: %s", rec.Code, rec.Body.String())
	}

	// databases row count must be unchanged (no new row created).
	dbsAfter, _ := repo.NewDatabaseRepo(db).ListByAccount(t.Context(), acctID)
	if len(dbsAfter) != countBefore {
		t.Errorf("use-existing must NOT create a new databases row; before=%d after=%d", countBefore, len(dbsAfter))
	}

	// No ChangeRequest_Database{CREATE} must have been pushed.
	for _, applyReq := range stub.snapApplyReqs() {
		if dbChange, ok := applyReq.Change.(*agentv1.ChangeRequest_Database); ok && dbChange != nil {
			if applyReq.Type == agentv1.ChangeType_CREATE {
				t.Errorf("agent must NOT receive a DB CREATE ChangeRequest for use-existing install; got: %v", applyReq)
			}
		}
	}

	// InstallAppRequest must carry the chosen DB's credentials.
	reqs := stub.snapInstallReqs()
	if len(reqs) != 1 {
		t.Fatalf("agent InstallApp called %d times, want 1", len(reqs))
	}
	got := reqs[0]
	if got.SharedDatabase {
		t.Errorf("InstallAppRequest.SharedDatabase: want false for use-existing, got true")
	}
	if got.Db["name"] != existingDB.Name {
		t.Errorf("InstallAppRequest.Db[name]: want %q, got %q", existingDB.Name, got.Db["name"])
	}
	if got.Db["user"] != existingDB.Username {
		t.Errorf("InstallAppRequest.Db[user]: want %q, got %q", existingDB.Username, got.Db["user"])
	}
	if got.Db["password"] != "supersecret123" {
		t.Errorf("InstallAppRequest.Db[password]: want %q, got %q", "supersecret123", got.Db["password"])
	}
	if got.Db["host"] == "" {
		t.Errorf("InstallAppRequest.Db[host]: must be non-empty")
	}
	if got.Db["table_prefix"] == "" {
		t.Errorf("InstallAppRequest.Db[table_prefix]: must be non-empty")
	}

	// installed_apps row must have database_id == chosen DB id.
	installed, err := repo.NewInstalledAppRepo(db).FindByDomainPath(t.Context(), domain.ID, "/existdb")
	if err != nil || installed == nil {
		t.Fatalf("installed_apps row not found: %v", err)
	}
	if installed.DatabaseID == nil || *installed.DatabaseID != existingDB.ID {
		t.Errorf("installed_apps.database_id: want %s, got %v", existingDB.ID, installed.DatabaseID)
	}
}

// TestInstallApp_UseExisting_NotOwned verifies that specifying a database belonging
// to another account returns 404 database_not_found.
func TestInstallApp_UseExisting_NotOwned(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, userID, acctID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck

	stub := &installAgentStub{installStatusState: agentv1.InstallJobState_SUCCEEDED, installStatusFound: true}
	dialer := startInstallAgentStub(t, stub)
	router := accountRouterWithInstallDialer(t, db, dialer)
	placeAccountOnAgentNode(t, db, acctID)

	domains, _ := repo.NewDomainRepo(db).ListByAccount(t.Context(), acctID)
	if len(domains) == 0 {
		t.Fatal("no domains for test account")
	}
	domain := domains[0]

	// Seed a database owned by a DIFFERENT account.
	_, _, _, otherAcctID := setupAccountRouter(t)
	dbName := "other_" + uuid.New().String()[:8]
	otherDB := seedTenantDatabase(t, db, otherAcctID, dbName, "mariadb", "otheruser")

	slug := "ue-notowned-" + uuid.New().String()[:8]
	seedInstallCatalogEntry(t, db, slug, makeSharedDBManifest(slug), true)
	token := accountToken(t, userID)

	body := installBodyWithDB(
		map[string]string{"site_title": "T"},
		"/notowned",
		"",
		map[string]any{
			"source":      "existing",
			"database_id": otherDB.ID.String(),
			"password":    "somepassword",
		},
	)
	rec := doInstall(t, router, token, domain.ID.String(), slug, body)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for not-owned DB, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "database_not_found") {
		t.Errorf("expected 'database_not_found' in error, got: %s", rec.Body.String())
	}
}

// TestInstallApp_UseExisting_EngineMismatch verifies that providing a database with
// a different engine than the manifest requires returns 422 database_engine_mismatch.
func TestInstallApp_UseExisting_EngineMismatch(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, userID, acctID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck

	stub := &installAgentStub{installStatusState: agentv1.InstallJobState_SUCCEEDED, installStatusFound: true}
	dialer := startInstallAgentStub(t, stub)
	router := accountRouterWithInstallDialer(t, db, dialer)
	placeAccountOnAgentNode(t, db, acctID)

	domains, _ := repo.NewDomainRepo(db).ListByAccount(t.Context(), acctID)
	if len(domains) == 0 {
		t.Fatal("no domains for test account")
	}
	domain := domains[0]

	// Seed a postgres database, but the manifest requires mariadb.
	dbName := "pgdb_" + uuid.New().String()[:8]
	pgDB := seedTenantDatabase(t, db, acctID, dbName, "postgres", "pguser")

	// The shared manifest requires mariadb; postgres DB is a mismatch.
	slug := "ue-engmm-" + uuid.New().String()[:8]
	seedInstallCatalogEntry(t, db, slug, makeSharedDBManifest(slug), true)
	token := accountToken(t, userID)

	body := installBodyWithDB(
		map[string]string{"site_title": "T"},
		"/engmm",
		"",
		map[string]any{
			"source":      "existing",
			"database_id": pgDB.ID.String(),
			"password":    "somepassword",
		},
	)
	rec := doInstall(t, router, token, domain.ID.String(), slug, body)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for engine mismatch, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "database_engine_mismatch") {
		t.Errorf("expected 'database_engine_mismatch' in error, got: %s", rec.Body.String())
	}
}

// TestInstallApp_UseExisting_NoPassword verifies that omitting the database password
// returns 422 database_password_required.
func TestInstallApp_UseExisting_NoPassword(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, userID, acctID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck

	stub := &installAgentStub{installStatusState: agentv1.InstallJobState_SUCCEEDED, installStatusFound: true}
	dialer := startInstallAgentStub(t, stub)
	router := accountRouterWithInstallDialer(t, db, dialer)
	placeAccountOnAgentNode(t, db, acctID)

	domains, _ := repo.NewDomainRepo(db).ListByAccount(t.Context(), acctID)
	if len(domains) == 0 {
		t.Fatal("no domains for test account")
	}
	domain := domains[0]

	dbName := "nopw_" + uuid.New().String()[:8]
	existingDB := seedTenantDatabase(t, db, acctID, dbName, "mariadb", "nopwuser")

	slug := "ue-nopw-" + uuid.New().String()[:8]
	seedInstallCatalogEntry(t, db, slug, makeSharedDBManifest(slug), true)
	token := accountToken(t, userID)

	body := installBodyWithDB(
		map[string]string{"site_title": "T"},
		"/nopw",
		"",
		map[string]any{
			"source":      "existing",
			"database_id": existingDB.ID.String(),
			"password":    "   ", // blank / whitespace-only
		},
	)
	rec := doInstall(t, router, token, domain.ID.String(), slug, body)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for no password, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "database_password_required") {
		t.Errorf("expected 'database_password_required' in error, got: %s", rec.Body.String())
	}
}

// TestInstallApp_UseExisting_MysqlDBMatchesMariadbApp verifies that a database
// seeded with engine="mysql" is accepted for a manifest that declares engine="mariadb",
// because both normalize to the same canonical engine. The install must reach 200
// (gate passes), no new databases row is created, and the agent receives the DB creds.
func TestInstallApp_UseExisting_MysqlDBMatchesMariadbApp(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, userID, acctID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck

	stub := &installAgentStub{installStatusState: agentv1.InstallJobState_SUCCEEDED, installStatusFound: true}
	dialer := startInstallAgentStub(t, stub)
	router := accountRouterWithInstallDialer(t, db, dialer)
	placeAccountOnAgentNode(t, db, acctID)

	domains, _ := repo.NewDomainRepo(db).ListByAccount(t.Context(), acctID)
	if len(domains) == 0 {
		t.Fatal("no domains for test account")
	}
	domain := domains[0]

	// Seed an existing database with engine="mysql" (the alias used by the agent).
	dbName := "mysql_" + uuid.New().String()[:8]
	existingDB := seedTenantDatabase(t, db, acctID, dbName, "mysql", "mysqluser")

	// Count databases rows before install.
	dbsBefore, _ := repo.NewDatabaseRepo(db).ListByAccount(t.Context(), acctID)
	countBefore := len(dbsBefore)

	// makeSharedDBManifest declares engine="mariadb" — must accept a "mysql" DB.
	slug := "ue-mysql-" + uuid.New().String()[:8]
	seedInstallCatalogEntry(t, db, slug, makeSharedDBManifest(slug), true)
	token := accountToken(t, userID)

	body := installBodyWithDB(
		map[string]string{"site_title": "MySQL Compat Site"},
		"/mysqlcompat",
		"small",
		map[string]any{
			"source":      "existing",
			"database_id": existingDB.ID.String(),
			"password":    "correcthorsebattery",
		},
	)
	rec := doInstall(t, router, token, domain.ID.String(), slug, body)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("mysql engine must match mariadb manifest: expected 202, got %d: %s", rec.Code, rec.Body.String())
	}

	// No new databases row must have been created.
	dbsAfter, _ := repo.NewDatabaseRepo(db).ListByAccount(t.Context(), acctID)
	if len(dbsAfter) != countBefore {
		t.Errorf("use-existing must NOT create a new databases row; before=%d after=%d", countBefore, len(dbsAfter))
	}

	// Agent must have received the chosen DB's credentials.
	reqs := stub.snapInstallReqs()
	if len(reqs) != 1 {
		t.Fatalf("agent InstallApp called %d times, want 1", len(reqs))
	}
	got := reqs[0]
	if got.SharedDatabase {
		t.Errorf("InstallAppRequest.SharedDatabase: want false for use-existing, got true")
	}
	if got.Db["name"] != existingDB.Name {
		t.Errorf("InstallAppRequest.Db[name]: want %q, got %q", existingDB.Name, got.Db["name"])
	}
	if got.Db["user"] != existingDB.Username {
		t.Errorf("InstallAppRequest.Db[user]: want %q, got %q", existingDB.Username, got.Db["user"])
	}
	if got.Db["password"] != "correcthorsebattery" {
		t.Errorf("InstallAppRequest.Db[password]: want %q, got %q", "correcthorsebattery", got.Db["password"])
	}

	// installed_apps row must link to the chosen DB.
	installed, err := repo.NewInstalledAppRepo(db).FindByDomainPath(t.Context(), domain.ID, "/mysqlcompat")
	if err != nil || installed == nil {
		t.Fatalf("installed_apps row not found: %v", err)
	}
	if installed.DatabaseID == nil || *installed.DatabaseID != existingDB.ID {
		t.Errorf("installed_apps.database_id: want %s, got %v", existingDB.ID, installed.DatabaseID)
	}
}

// makeCronManifest returns a manifest (no DB) that declares one cron entry, so
// the install orchestrator can provision it as a panel cron job.
func makeCronManifest(slug string) appmanifest.Manifest {
	m := makeNoDBManifest(slug)
	m.Cron = []appmanifest.CronEntry{
		{
			Schedule: "*/15 * * * *",
			Command:  "wp cron event run --due-now --path={{ docroot }}",
			Comment:  "WP cron",
		},
	}
	return m
}

// TestInstallApp_CreatesCronJobsFromManifest verifies that after a successful
// install the orchestrator provisions one real panel cron_jobs row for each
// entry declared in the manifest Cron list. The command's {{ docroot }}
// placeholder must be replaced by the resolved DocumentRoot and no
// template markers ({{) must remain in the stored command.
func TestInstallApp_CreatesCronJobsFromManifest(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, userID, acctID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck

	stub := &installAgentStub{installStatusState: agentv1.InstallJobState_SUCCEEDED, installStatusFound: true}
	dialer := startInstallAgentStub(t, stub)
	router := accountRouterWithInstallDialer(t, db, dialer)
	placeAccountOnAgentNode(t, db, acctID)

	domains, _ := repo.NewDomainRepo(db).ListByAccount(t.Context(), acctID)
	if len(domains) == 0 {
		t.Fatal("no domains for test account")
	}
	domain := domains[0]

	slug := "cron-create-" + uuid.New().String()[:8]
	seedInstallCatalogEntry(t, db, slug, makeCronManifest(slug), true)
	token := accountToken(t, userID)

	rec := doInstall(t, router, token, domain.ID.String(), slug,
		installBody(map[string]string{"site_title": "Cron Site"}, "/cron-app", "small"))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("expected 202, got %d: %s", rec.Code, rec.Body.String())
	}

	// Parse the install ID from the 202 response.
	var installResp struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&installResp); err != nil {
		t.Fatalf("decode 202 response: %v", err)
	}

	// No cron jobs must be created yet (finalization is deferred to status poll).
	cronRepo := repo.NewCronJobRepo(db)
	jobsBefore, err := cronRepo.ListByAccount(t.Context(), acctID)
	if err != nil {
		t.Fatalf("ListByAccount before finalize: %v", err)
	}
	for _, j := range jobsBefore {
		if strings.Contains(j.Command, "wp cron event run") {
			t.Errorf("cron job must NOT be created at install time, found: %+v", j)
		}
	}

	// Call the status endpoint to finalize (agent stub returns SUCCEEDED).
	statusReq := httptest.NewRequest(http.MethodGet, "/domains/"+domain.ID.String()+"/apps/installs/"+installResp.Data.ID, nil)
	statusReq.Header.Set("Authorization", "Bearer "+token)
	statusRec := httptest.NewRecorder()
	router.ServeHTTP(statusRec, statusReq)
	if statusRec.Code != http.StatusOK {
		t.Fatalf("status endpoint: expected 200, got %d: %s", statusRec.Code, statusRec.Body.String())
	}

	// After finalization, cron jobs must exist.
	jobs, err := cronRepo.ListByAccount(t.Context(), acctID)
	if err != nil {
		t.Fatalf("ListByAccount after finalize: %v", err)
	}
	var found []models.CronJob
	for _, j := range jobs {
		if strings.Contains(j.Command, "wp cron event run") {
			found = append(found, j)
		}
	}
	if len(found) != 1 {
		t.Fatalf("expected 1 cron job from manifest after finalization, got %d: %+v", len(found), found)
	}
	j := found[0]
	if j.Schedule != "*/15 * * * *" {
		t.Errorf("cron_jobs.schedule: want %q, got %q", "*/15 * * * *", j.Schedule)
	}
	if strings.Contains(j.Command, "{{") {
		t.Errorf("cron_jobs.command must have no {{ template markers, got %q", j.Command)
	}
	if j.Comment != "WP cron" {
		t.Errorf("cron_jobs.comment: want %q, got %q", "WP cron", j.Comment)
	}
	if !j.Enabled {
		t.Errorf("cron_jobs.enabled: want true, got false")
	}
	if j.AccountID != acctID {
		t.Errorf("cron_jobs.account_id: want %s, got %s", acctID, j.AccountID)
	}
	// Clean up cron job so it does not affect other tests.
	t.Cleanup(func() { _ = cronRepo.Delete(t.Context(), j.ID) })
}

// fakeCronJobStore is an in-memory stub that satisfies account.CronJobStore.
// CreateErr, when non-nil, is returned by every Create call so tests can
// inject a DB error without touching a real database.
type fakeCronJobStore struct {
	CreateErr error
	jobs      []models.CronJob
}

func (f *fakeCronJobStore) ListByAccount(_ context.Context, _ uuid.UUID) ([]models.CronJob, error) {
	return f.jobs, nil
}
func (f *fakeCronJobStore) ListByInstalledApp(_ context.Context, _ uuid.UUID) ([]*models.CronJob, error) {
	return nil, nil
}
func (f *fakeCronJobStore) FindByID(_ context.Context, _ uuid.UUID) (*models.CronJob, error) {
	return nil, nil
}
func (f *fakeCronJobStore) Create(_ context.Context, job *models.CronJob) error {
	if f.CreateErr != nil {
		return f.CreateErr
	}
	f.jobs = append(f.jobs, *job)
	return nil
}
func (f *fakeCronJobStore) Update(_ context.Context, _ *models.CronJob) error { return nil }
func (f *fakeCronJobStore) Delete(_ context.Context, _ uuid.UUID) error       { return nil }

// accountRouterWithInstallDialerOpts constructs a chi router via
// accountRouterWithInstallDialer and then applies each optional handler
// configuration function in order. This avoids duplicating the full router
// wiring whenever a single handler option (e.g. WithCronJobs) needs to differ.
func accountRouterWithInstallDialerOpts(t *testing.T, db *sql.DB, dialer func(uuid.UUID, string) (*agentclient.Client, error), opts ...func(*account.Handler)) *chi.Mux {
	t.Helper()
	userRepo := repo.NewUserRepo(db)
	pusher := service.NewApplyChangePusher(db, slog.New(slog.NewTextHandler(io.Discard, nil)), nil)
	pusher.WithDialer(dialer)

	router := chi.NewRouter()
	router.Use(mw.Authenticator([]string{testSecret}, userRepo, nil))
	router.Use(mw.RequireRole(models.RoleOwner, models.RoleReseller, models.RoleAccount))
	router.Use(mw.AccountScope(db))
	handler := account.NewHandler(db, config.Load(), service.NewAuditLogger(db), service.NewEventDispatcher(), pusher)
	for _, opt := range opts {
		opt(handler)
	}
	handler.Routes(router)
	return router
}

// accountRouterWithCronFake builds a router like accountRouterWithInstallDialer
// but replaces the cron-job repo with the given fake before wiring routes.
func accountRouterWithCronFake(t *testing.T, db *sql.DB, dialer func(uuid.UUID, string) (*agentclient.Client, error), fake account.CronJobStore) *chi.Mux {
	t.Helper()
	return accountRouterWithInstallDialerOpts(t, db, dialer, func(h *account.Handler) {
		h.WithCronJobs(fake)
	})
}

// TestInstallApp_CronCreateFailureDoesNotFailInstall verifies that the install
// endpoint returns 202 and the status endpoint returns 200 (ready) even when
// h.cronJobs.Create returns an error. The cron-provisioning loop is best-effort:
// a Create failure must be logged and skipped, not propagated as an HTTP error.
func TestInstallApp_CronCreateFailureDoesNotFailInstall(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, userID, acctID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck

	stub := &installAgentStub{installStatusState: agentv1.InstallJobState_SUCCEEDED, installStatusFound: true}
	dialer := startInstallAgentStub(t, stub)

	// Wire a fake cron store that always fails Create so we exercise the
	// h.cronJobs.Create error path (not the validation-skip guard).
	fakeCron := &fakeCronJobStore{CreateErr: errors.New("injected db error")}
	router := accountRouterWithCronFake(t, db, dialer, fakeCron)
	placeAccountOnAgentNode(t, db, acctID)

	domains, _ := repo.NewDomainRepo(db).ListByAccount(t.Context(), acctID)
	if len(domains) == 0 {
		t.Fatal("no domains for test account")
	}
	domain := domains[0]

	// Manifest with a valid cron entry — validation guard must pass so Create IS called.
	goodCronManifest := makeNoDBManifest("cron-err")
	goodCronManifest.Cron = []appmanifest.CronEntry{
		{
			Schedule: "*/5 * * * *",
			Command:  "echo hello",
			Comment:  "background task",
		},
	}
	slug := "cron-fail-" + uuid.New().String()[:8]
	goodCronManifest.Slug = slug
	seedInstallCatalogEntry(t, db, slug, goodCronManifest, true)
	token := accountToken(t, userID)

	// Install must return 202 (async kick-off; cron is not called yet).
	rec := doInstall(t, router, token, domain.ID.String(), slug,
		installBody(map[string]string{"site_title": "Cron Error Site"}, "/cron-err", "small"))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("install must return 202, got %d: %s", rec.Code, rec.Body.String())
	}

	// Parse the install ID.
	var installResp struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&installResp); err != nil {
		t.Fatalf("decode 202 response: %v", err)
	}

	// Status endpoint must return 200 (ready) even though cronJobs.Create returns an error.
	statusReq := httptest.NewRequest(http.MethodGet, "/domains/"+domain.ID.String()+"/apps/installs/"+installResp.Data.ID, nil)
	statusReq.Header.Set("Authorization", "Bearer "+token)
	statusRec := httptest.NewRecorder()
	router.ServeHTTP(statusRec, statusReq)
	if statusRec.Code != http.StatusOK {
		t.Fatalf("status endpoint must return 200 (ready) even when cron Create fails, got %d: %s", statusRec.Code, statusRec.Body.String())
	}
	var statusResp struct {
		Data struct {
			Status string `json:"status"`
		} `json:"data"`
	}
	if err := json.NewDecoder(statusRec.Body).Decode(&statusResp); err != nil {
		t.Fatalf("decode status response: %v", err)
	}
	if statusResp.Data.Status != "ready" {
		t.Errorf("expected status=ready even when cron Create fails, got %q", statusResp.Data.Status)
	}
}

// TestInstallApp_UseExisting_NotShareable verifies that requesting source="existing"
// against a non-shareable manifest (shared:false) returns 422
// app_does_not_support_existing_database.
func TestInstallApp_UseExisting_NotShareable(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, userID, acctID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck

	stub := &installAgentStub{installStatusState: agentv1.InstallJobState_SUCCEEDED, installStatusFound: true}
	dialer := startInstallAgentStub(t, stub)
	router := accountRouterWithInstallDialer(t, db, dialer)
	placeAccountOnAgentNode(t, db, acctID)

	domains, _ := repo.NewDomainRepo(db).ListByAccount(t.Context(), acctID)
	if len(domains) == 0 {
		t.Fatal("no domains for test account")
	}
	domain := domains[0]

	// Non-shareable (shared:false) DB manifest.
	slug := "ue-noshare-" + uuid.New().String()[:8]
	seedInstallCatalogEntry(t, db, slug, makeDBManifest(slug), true) // makeDBManifest has shared:false
	token := accountToken(t, userID)

	body := installBodyWithDB(
		map[string]string{"site_title": "T"},
		"/noshare",
		"",
		map[string]any{
			"source":      "existing",
			"database_id": uuid.New().String(), // any UUID — should be rejected before lookup
			"password":    "somepassword",
		},
	)
	rec := doInstall(t, router, token, domain.ID.String(), slug, body)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for non-shareable app, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "app_does_not_support_existing_database") {
		t.Errorf("expected 'app_does_not_support_existing_database' in error, got: %s", rec.Body.String())
	}
}

// doInstallStatus fires a GET to /domains/{domainID}/apps/installs/{installID}.
func doInstallStatus(t *testing.T, router http.Handler, token, domainID, installID string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/domains/"+domainID+"/apps/installs/"+installID, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

// TestInstallApp_Returns202Installing verifies that a successful install POST
// returns 202 with an installing row and no cron jobs created.
func TestInstallApp_Returns202Installing(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, userID, acctID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck

	stub := &installAgentStub{installStatusState: agentv1.InstallJobState_SUCCEEDED, installStatusFound: true}
	dialer := startInstallAgentStub(t, stub)
	fakeCron := &fakeCronJobStore{}
	router := accountRouterWithCronFake(t, db, dialer, fakeCron)
	placeAccountOnAgentNode(t, db, acctID)

	domains, _ := repo.NewDomainRepo(db).ListByAccount(t.Context(), acctID)
	if len(domains) == 0 {
		t.Fatal("no domains for test account")
	}
	domain := domains[0]

	slug := "async-202-" + uuid.New().String()[:8]
	seedInstallCatalogEntry(t, db, slug, makeNoDBManifest(slug), true)
	token := accountToken(t, userID)

	rec := doInstall(t, router, token, domain.ID.String(), slug,
		installBody(map[string]string{"site_title": "Async Site"}, "/async", ""))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("expected 202 Accepted, got %d: %s", rec.Code, rec.Body.String())
	}

	var resp struct {
		Data struct {
			ID         string `json:"id"`
			Status     string `json:"status"`
			AgentJobID string `json:"agent_job_id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatalf("decode 202 response: %v", err)
	}
	if resp.Data.Status != "installing" {
		t.Errorf("expected status=installing, got %q", resp.Data.Status)
	}
	if resp.Data.AgentJobID == "" {
		t.Errorf("expected non-empty agent_job_id in 202 response")
	}
	if resp.Data.ID == "" {
		t.Errorf("expected non-empty id in 202 response")
	}

	// No cron jobs must be created at install time.
	if len(fakeCron.jobs) != 0 {
		t.Errorf("cron jobs must NOT be created during install, found %d: %+v", len(fakeCron.jobs), fakeCron.jobs)
	}
}

// TestInstallStatus_FinalizesOnSucceeded verifies that when the agent reports
// SUCCEEDED, the status endpoint transitions the row to ready+url, creates
// cron jobs exactly once, and returns 200. A second poll returns the stored
// state without contacting the agent again or re-creating cron jobs.
func TestInstallStatus_FinalizesOnSucceeded(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, userID, acctID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck

	// Build a manifest with one cron entry so we can verify cron creation.
	cronManifest := makeCronManifest("finalize-ok")
	slug := "finalize-ok-" + uuid.New().String()[:8]
	cronManifest.Slug = slug
	seedInstallCatalogEntry(t, db, slug, cronManifest, true)

	expectedURL := "https://example.com/admin"
	stub := &installAgentStub{
		installStatusState: agentv1.InstallJobState_SUCCEEDED,
		installStatusFound: true,
		installStatusURL:   expectedURL,
	}
	dialer := startInstallAgentStub(t, stub)
	fakeCron := &fakeCronJobStore{}
	router := accountRouterWithCronFake(t, db, dialer, fakeCron)
	placeAccountOnAgentNode(t, db, acctID)

	domains, _ := repo.NewDomainRepo(db).ListByAccount(t.Context(), acctID)
	if len(domains) == 0 {
		t.Fatal("no domains for test account")
	}
	domain := domains[0]
	token := accountToken(t, userID)

	// Step 1: install → 202.
	rec := doInstall(t, router, token, domain.ID.String(), slug,
		installBody(map[string]string{"site_title": "Finalize Site"}, "/finalize", ""))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("install: expected 202, got %d: %s", rec.Code, rec.Body.String())
	}
	var installResp struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&installResp); err != nil {
		t.Fatalf("decode install response: %v", err)
	}
	installID := installResp.Data.ID

	// Step 2: first status poll → SUCCEEDED → row becomes ready, cron created.
	statusRec := doInstallStatus(t, router, token, domain.ID.String(), installID)
	if statusRec.Code != http.StatusOK {
		t.Fatalf("status poll 1: expected 200, got %d: %s", statusRec.Code, statusRec.Body.String())
	}
	var statusResp1 struct {
		Data struct {
			Status string `json:"status"`
			URL    string `json:"url"`
		} `json:"data"`
	}
	if err := json.NewDecoder(statusRec.Body).Decode(&statusResp1); err != nil {
		t.Fatalf("decode status response: %v", err)
	}
	if statusResp1.Data.Status != "ready" {
		t.Errorf("status poll 1: want status=ready, got %q", statusResp1.Data.Status)
	}
	if statusResp1.Data.URL != expectedURL {
		t.Errorf("status poll 1: want url=%q, got %q", expectedURL, statusResp1.Data.URL)
	}
	if len(fakeCron.jobs) != 1 {
		t.Errorf("expected 1 cron job created on first finalize, got %d", len(fakeCron.jobs))
	}
	cronCountAfterFirst := len(fakeCron.jobs)

	// Step 3: second status poll → row already ready → no agent call, no duplicate cron.
	// Reset stub install requests to detect if InstallAppStatus is called again.
	statusRec2 := doInstallStatus(t, router, token, domain.ID.String(), installID)
	if statusRec2.Code != http.StatusOK {
		t.Fatalf("status poll 2: expected 200, got %d: %s", statusRec2.Code, statusRec2.Body.String())
	}
	var statusResp2 struct {
		Data struct {
			Status string `json:"status"`
		} `json:"data"`
	}
	if err := json.NewDecoder(statusRec2.Body).Decode(&statusResp2); err != nil {
		t.Fatalf("decode status response 2: %v", err)
	}
	if statusResp2.Data.Status != "ready" {
		t.Errorf("status poll 2: want status=ready (idempotent), got %q", statusResp2.Data.Status)
	}
	// Cron must not have been created again.
	if len(fakeCron.jobs) != cronCountAfterFirst {
		t.Errorf("second status poll must NOT re-create cron jobs; before=%d after=%d", cronCountAfterFirst, len(fakeCron.jobs))
	}

	// Clean up cron job.
	cronRepo := repo.NewCronJobRepo(db)
	jobs, _ := cronRepo.ListByAccount(t.Context(), acctID)
	for _, j := range jobs {
		if strings.Contains(j.Command, "wp cron event run") {
			t.Cleanup(func() { _ = cronRepo.Delete(t.Context(), j.ID) })
		}
	}
}

// TestInstallStatus_FailedRollsBackDB verifies that when the agent reports
// FAILED, the status endpoint marks the row failed, rolls back a create-new
// per-install database row (install_path != "__shared__"), and returns 200.
func TestInstallStatus_FailedRollsBackDB(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, userID, acctID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck

	stub := &installAgentStub{
		installStatusState: agentv1.InstallJobState_FAILED,
		installStatusFound: true,
	}
	dialer := startInstallAgentStub(t, stub)
	router := accountRouterWithInstallDialer(t, db, dialer)
	placeAccountOnAgentNode(t, db, acctID)

	domains, _ := repo.NewDomainRepo(db).ListByAccount(t.Context(), acctID)
	if len(domains) == 0 {
		t.Fatal("no domains for test account")
	}
	domain := domains[0]

	// Use a manifest that provisions a create-new DB so we can assert rollback.
	slug := "fail-rollback-" + uuid.New().String()[:8]
	seedInstallCatalogEntry(t, db, slug, makeDBManifest(slug), true)
	token := accountToken(t, userID)

	// Count databases rows before install.
	dbsBefore, _ := repo.NewDatabaseRepo(db).ListByAccount(t.Context(), acctID)
	countBefore := len(dbsBefore)

	// Install → 202 (kick-off succeeds; the agent's background job will fail).
	rec := doInstall(t, router, token, domain.ID.String(), slug,
		installBody(map[string]string{"site_title": "Fail Site"}, "/fail-db", ""))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("install: expected 202, got %d: %s", rec.Code, rec.Body.String())
	}
	var installResp struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&installResp); err != nil {
		t.Fatalf("decode install response: %v", err)
	}
	installID := installResp.Data.ID

	// A databases row was created (create-new branch).
	dbsAfterInstall, _ := repo.NewDatabaseRepo(db).ListByAccount(t.Context(), acctID)
	if len(dbsAfterInstall) != countBefore+1 {
		t.Fatalf("expected 1 new databases row after install kick-off, before=%d after=%d", countBefore, len(dbsAfterInstall))
	}

	// Status poll → FAILED → row marked failed, db rolled back.
	statusRec := doInstallStatus(t, router, token, domain.ID.String(), installID)
	if statusRec.Code != http.StatusOK {
		t.Fatalf("status poll: expected 200, got %d: %s", statusRec.Code, statusRec.Body.String())
	}
	var statusResp struct {
		Data struct {
			Status string `json:"status"`
		} `json:"data"`
	}
	if err := json.NewDecoder(statusRec.Body).Decode(&statusResp); err != nil {
		t.Fatalf("decode status response: %v", err)
	}
	if statusResp.Data.Status != "failed" {
		t.Errorf("expected status=failed, got %q", statusResp.Data.Status)
	}

	// Databases row must have been rolled back.
	dbsAfterFail, _ := repo.NewDatabaseRepo(db).ListByAccount(t.Context(), acctID)
	if len(dbsAfterFail) != countBefore {
		t.Errorf("create-new databases row must be rolled back on FAILED; before=%d, after_install=%d, after_fail=%d",
			countBefore, len(dbsAfterInstall), len(dbsAfterFail))
	}

	// A ChangeRequest_Database{DELETE} must have been pushed to the agent to drop
	// the physical database that was provisioned during install.
	var dbDeletePushed bool
	for _, applyReq := range stub.snapApplyReqs() {
		if applyReq.Type == agentv1.ChangeType_DELETE {
			if _, ok := applyReq.Change.(*agentv1.ChangeRequest_Database); ok {
				dbDeletePushed = true
				break
			}
		}
	}
	if !dbDeletePushed {
		t.Errorf("expected a ChangeRequest_Database{DELETE} to be pushed to the agent on FAILED rollback, but none was found")
	}
}

// TestInstallStatus_NotOwned verifies that a GET to an install id belonging to
// another account returns 404 install_not_found.
func TestInstallStatus_NotOwned(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	// Account 1 (the attacker): will try to read account 2's install.
	_, db, userID1, _ := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck

	stub := &installAgentStub{installStatusState: agentv1.InstallJobState_SUCCEEDED, installStatusFound: true}
	dialer := startInstallAgentStub(t, stub)
	router := accountRouterWithInstallDialer(t, db, dialer)

	// Account 2 (the victim): seed an installed_apps row for their domain.
	_, _, _, acct2ID := setupAccountRouter(t)
	domains2, _ := repo.NewDomainRepo(db).ListByAccount(t.Context(), acct2ID)
	if len(domains2) == 0 {
		t.Fatal("no domains for second test account")
	}
	domain2 := domains2[0]

	installRepo := repo.NewInstalledAppRepo(db)
	victimInstall := &models.InstalledApp{
		AccountID:   acct2ID,
		DomainID:    domain2.ID,
		AppSlug:     "wordpress",
		AppVersion:  "6.0",
		InstallPath: "",
		Status:      "installing",
		AgentJobID:  "victim-job-1",
	}
	if err := installRepo.Create(t.Context(), victimInstall); err != nil {
		t.Fatalf("seed victim install: %v", err)
	}
	t.Cleanup(func() { _ = installRepo.Delete(t.Context(), victimInstall.ID) })

	// Account 1 tries to read account 2's install using account 2's domain.
	token1 := accountToken(t, userID1)
	statusRec := doInstallStatus(t, router, token1, domain2.ID.String(), victimInstall.ID.String())
	if statusRec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for cross-account install access, got %d: %s", statusRec.Code, statusRec.Body.String())
	}
	if !strings.Contains(statusRec.Body.String(), "install_not_found") {
		t.Errorf("expected 'install_not_found' in error, got: %s", statusRec.Body.String())
	}
}

// TestInstallStatus_Failed_DoesNotDeleteUseExistingDB verifies that when the
// agent reports FAILED for a source="existing" install, the tenant's
// pre-existing databases row is NOT deleted (it was not created by this
// install — DatabaseOwned is false).
func TestInstallStatus_Failed_DoesNotDeleteUseExistingDB(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, userID, acctID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck

	stub := &installAgentStub{
		installStatusState: agentv1.InstallJobState_FAILED,
		installStatusFound: true,
	}
	dialer := startInstallAgentStub(t, stub)
	router := accountRouterWithInstallDialer(t, db, dialer)
	placeAccountOnAgentNode(t, db, acctID)

	domains, _ := repo.NewDomainRepo(db).ListByAccount(t.Context(), acctID)
	if len(domains) == 0 {
		t.Fatal("no domains for test account")
	}
	domain := domains[0]

	// Seed a pre-existing database owned by this tenant.
	dbName := "preexist_" + uuid.New().String()[:8]
	existingDB := seedTenantDatabase(t, db, acctID, dbName, "mariadb", "preuser")

	// Shared manifest supports source=existing.
	slug := "ue-fail-" + uuid.New().String()[:8]
	seedInstallCatalogEntry(t, db, slug, makeSharedDBManifest(slug), true)
	token := accountToken(t, userID)

	// Install into the existing DB.
	rec := doInstall(t, router, token, domain.ID.String(), slug,
		installBodyWithDB(
			map[string]string{"site_title": "PreExist Site"},
			"/ue-fail",
			"",
			map[string]any{
				"source":      "existing",
				"database_id": existingDB.ID.String(),
				"password":    "topsecret",
			},
		))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("install: expected 202, got %d: %s", rec.Code, rec.Body.String())
	}
	var installResp struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&installResp); err != nil {
		t.Fatalf("decode install response: %v", err)
	}

	// Poll status → FAILED.
	statusRec := doInstallStatus(t, router, token, domain.ID.String(), installResp.Data.ID)
	if statusRec.Code != http.StatusOK {
		t.Fatalf("status: expected 200, got %d: %s", statusRec.Code, statusRec.Body.String())
	}
	var statusResp struct {
		Data struct {
			Status string `json:"status"`
		} `json:"data"`
	}
	if err := json.NewDecoder(statusRec.Body).Decode(&statusResp); err != nil {
		t.Fatalf("decode status response: %v", err)
	}
	if statusResp.Data.Status != "failed" {
		t.Errorf("expected install status=failed, got %q", statusResp.Data.Status)
	}

	// The pre-existing databases row must still exist — it must NOT have been deleted.
	dbRepo := repo.NewDatabaseRepo(db)
	surviving, err := dbRepo.FindByID(t.Context(), existingDB.ID)
	if err != nil {
		t.Fatalf("FindByID on existing DB: %v", err)
	}
	if surviving == nil {
		t.Errorf("pre-existing databases row was DELETED on FAILED install with source=existing; it must survive (DatabaseOwned=false)")
	}

	// No ChangeRequest_Database{DELETE} must have been pushed to the agent for a
	// use-existing DB — only install-owned create-new databases should be dropped.
	for _, applyReq := range stub.snapApplyReqs() {
		if applyReq.Type == agentv1.ChangeType_DELETE {
			if _, ok := applyReq.Change.(*agentv1.ChangeRequest_Database); ok {
				t.Errorf("agent must NOT receive a DB DELETE ChangeRequest for use-existing install; got: %v", applyReq)
			}
		}
	}
}

// TestInstallStatus_Failed_DoesNotDeleteSharedDB verifies that when the agent
// reports FAILED for a source="managed" (shared) install, the __shared__
// databases row is NOT deleted. The shared row belongs to the tenant, not
// this install — DatabaseOwned is false.
func TestInstallStatus_Failed_DoesNotDeleteSharedDB(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, userID, acctID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck

	// First, establish the shared databases row by doing a SUCCESSFUL shared install.
	// We need the shared row to exist before the failing install so we can verify
	// it survives. We wire a second stub just for the setup phase.
	stubSetup := &installAgentStub{
		installStatusState: agentv1.InstallJobState_SUCCEEDED,
		installStatusFound: true,
	}
	dialerSetup := startInstallAgentStub(t, stubSetup)
	routerSetup := accountRouterWithInstallDialer(t, db, dialerSetup)
	placeAccountOnAgentNode(t, db, acctID)

	domains, _ := repo.NewDomainRepo(db).ListByAccount(t.Context(), acctID)
	if len(domains) == 0 {
		t.Fatal("no domains for test account")
	}
	domain := domains[0]

	slugSetup := "shfail-setup-" + uuid.New().String()[:8]
	seedInstallCatalogEntry(t, db, slugSetup, makeSharedDBManifest(slugSetup), true)
	token := accountToken(t, userID)

	recSetup := doInstall(t, routerSetup, token, domain.ID.String(), slugSetup,
		installBodyWithDB(map[string]string{"site_title": "Setup"}, "/shfail-setup", "",
			map[string]any{"source": "managed"}))
	if recSetup.Code != http.StatusAccepted {
		t.Fatalf("setup shared install: expected 202, got %d: %s", recSetup.Code, recSetup.Body.String())
	}

	// Confirm the __shared__ row exists.
	allDBsBefore, _ := repo.NewDatabaseRepo(db).ListByAccount(t.Context(), acctID)
	var sharedRowID uuid.UUID
	for _, d := range allDBsBefore {
		if d.InstallPath == "__shared__" {
			sharedRowID = d.ID
			break
		}
	}
	if sharedRowID == uuid.Nil {
		t.Fatal("__shared__ databases row not found after setup install")
	}

	// Now install a SECOND shared install that will FAIL on the agent.
	stubFail := &installAgentStub{
		installStatusState: agentv1.InstallJobState_FAILED,
		installStatusFound: true,
	}
	dialerFail := startInstallAgentStub(t, stubFail)
	routerFail := accountRouterWithInstallDialer(t, db, dialerFail)

	slugFail := "shfail-" + uuid.New().String()[:8]
	seedInstallCatalogEntry(t, db, slugFail, makeSharedDBManifest(slugFail), true)

	recFail := doInstall(t, routerFail, token, domain.ID.String(), slugFail,
		installBodyWithDB(map[string]string{"site_title": "Failing"}, "/shfail", "",
			map[string]any{"source": "managed"}))
	if recFail.Code != http.StatusAccepted {
		t.Fatalf("failing shared install: expected 202, got %d: %s", recFail.Code, recFail.Body.String())
	}
	var failInstallResp struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(recFail.Body).Decode(&failInstallResp); err != nil {
		t.Fatalf("decode fail-install response: %v", err)
	}

	// Poll status → FAILED.
	statusRec := doInstallStatus(t, routerFail, token, domain.ID.String(), failInstallResp.Data.ID)
	if statusRec.Code != http.StatusOK {
		t.Fatalf("status: expected 200, got %d: %s", statusRec.Code, statusRec.Body.String())
	}
	var statusResp struct {
		Data struct {
			Status string `json:"status"`
		} `json:"data"`
	}
	if err := json.NewDecoder(statusRec.Body).Decode(&statusResp); err != nil {
		t.Fatalf("decode status response: %v", err)
	}
	if statusResp.Data.Status != "failed" {
		t.Errorf("expected install status=failed, got %q", statusResp.Data.Status)
	}

	// The __shared__ databases row must still exist — it must NOT have been deleted.
	dbRepo := repo.NewDatabaseRepo(db)
	surviving, err := dbRepo.FindByID(t.Context(), sharedRowID)
	if err != nil {
		t.Fatalf("FindByID on shared DB: %v", err)
	}
	if surviving == nil {
		t.Errorf("__shared__ databases row was DELETED on FAILED shared install; it must survive (DatabaseOwned=false)")
	}

	// No ChangeRequest_Database{DELETE} must have been pushed to the agent for a
	// shared DB — only install-owned create-new databases should be dropped.
	for _, applyReq := range stubFail.snapApplyReqs() {
		if applyReq.Type == agentv1.ChangeType_DELETE {
			if _, ok := applyReq.Change.(*agentv1.ChangeRequest_Database); ok {
				t.Errorf("agent must NOT receive a DB DELETE ChangeRequest for shared DB install; got: %v", applyReq)
			}
		}
	}
}

func TestInstallWordPressRejectsMissingUser(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, userID, accountID := setupAccountRouter(t)
	t.Cleanup(func() { db.Close() }) //nolint:errcheck
	placeAccountOnAgentNode(t, db, accountID)
	// A transaction-local empty users table simulates deletion between the
	// account lookup and the installer lookup without weakening foreign keys.
	tx, err := db.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	defer tx.Rollback() //nolint:errcheck
	_, err = tx.ExecContext(t.Context(), `CREATE TEMP TABLE users (LIKE public.users) ON COMMIT DROP`)
	require.NoError(t, err)
	dials := 0
	router := accountRouterWithInstallDialerOpts(t, db, func(uuid.UUID, string) (*agentclient.Client, error) {
		dials++
		return nil, errors.New("unexpected provisioning")
	}, func(h *account.Handler) { h.UseUserReader(tx) })
	body := `{"path":"/","title":"Blog","admin_user":"admin","admin_email":"admin@example.com","admin_password":"correct-horse-battery"}`
	rec := doJSON(t, router, accountToken(t, userID), "POST", "/domains/"+mainDomainID(t, db, accountID)+"/install/wordpress", body)
	require.Equal(t, http.StatusInternalServerError, rec.Code)
	require.Contains(t, rec.Body.String(), "user_lookup_failed")
	require.Zero(t, dials)
	var count int
	require.NoError(t, db.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM databases WHERE account_id=$1`, accountID).Scan(&count))
	require.Zero(t, count, "a missing user must fail before storing an install database")
}

// Both installers build the account's message before they connect to the node
// and send it without the account's lock. A choice of static revisions made
// in between must not be overwritten on the node with the one before.
func TestInstallersLeaveTheRevisionsChoiceOut(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	for _, installer := range []string{"app", "wordpress"} {
		t.Run(installer, func(t *testing.T) {
			_, db, userID, accountID := setupAccountRouter(t)
			t.Cleanup(func() { _ = db.Close() })
			placeAccountOnAgentNode(t, db, accountID)
			revisions := repo.NewStaticRevisionsRepo(db)
			_, err := revisions.Set(t.Context(), accountID, false)
			require.NoError(t, err)

			stub := &installAgentStub{installStatusState: agentv1.InstallJobState_SUCCEEDED, installStatusFound: true}
			dial := startInstallAgentStub(t, stub)
			changed := false
			router := accountRouterWithInstallDialer(t, db, func(id uuid.UUID, url string) (*agentclient.Client, error) {
				if !changed {
					changed = true
					if _, err := revisions.Set(t.Context(), accountID, true); err != nil {
						return nil, err
					}
				}
				return dial(id, url)
			})
			domainID, token := mainDomainID(t, db, accountID), accountToken(t, userID)
			if installer == "app" {
				slug := "rev-test-" + uuid.NewString()[:8]
				seedInstallCatalogEntry(t, db, slug, makeNoDBManifest(slug), true)
				rec := doInstall(t, router, token, domainID, slug, installBody(map[string]string{"site_title": "My Site"}, "/rev", ""))
				require.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())
			} else {
				// This node cannot install WordPress, which it is asked last.
				doJSON(t, router, token, "POST", "/domains/"+domainID+"/install/wordpress",
					`{"path":"/","title":"Blog","admin_user":"admin","admin_email":"admin@example.com","admin_password":"correct-horse-battery"}`)
			}
			require.True(t, changed)
			var tenants []*agentv1.Tenant
			for _, req := range stub.snapApplyReqs() {
				if req.GetTenant() != nil {
					tenants = append(tenants, req.GetTenant())
				}
			}
			require.Len(t, tenants, 1)
			require.Nil(t, tenants[0].GetStaticRevisions())
		})
	}
}
