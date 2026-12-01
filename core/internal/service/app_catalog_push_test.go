package service_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"

	"github.com/pidginhost/phpanel/core/internal/appmanifest"
	"github.com/pidginhost/phpanel/core/internal/models"
	"github.com/pidginhost/phpanel/core/internal/repo"
	"github.com/pidginhost/phpanel/core/internal/service"
)

// fakeAppSetter records SetApps calls so tests can assert on them.
type fakeAppSetter struct {
	calls []fakeSetAppsCall
	errFn func(nodeID uuid.UUID) error
}

type fakeSetAppsCall struct {
	NodeID uuid.UUID
	Req    *agentv1.SetAppsRequest
}

func (f *fakeAppSetter) SetApps(_ context.Context, nodeID uuid.UUID, req *agentv1.SetAppsRequest) (*agentv1.SetAppsResult, error) {
	f.calls = append(f.calls, fakeSetAppsCall{NodeID: nodeID, Req: req})
	if f.errFn != nil {
		if err := f.errFn(nodeID); err != nil {
			return nil, err
		}
	}
	return &agentv1.SetAppsResult{Success: true, Message: "ok"}, nil
}

// calledNodeIDs returns the set of node IDs that SetApps was called with.
func (f *fakeAppSetter) calledNodeIDs() map[uuid.UUID]bool {
	m := make(map[uuid.UUID]bool, len(f.calls))
	for _, c := range f.calls {
		m[c.NodeID] = true
	}
	return m
}

// TestAppCatalogPushAll_FansOutToActiveNodes seeds 2 active + 1 revoked
// + 1 empty-AgentURL node and asserts that SetApps was called for the 2
// active nodes and NOT for the revoked or empty-URL nodes. Each call
// must carry all enabled manifests. The test is written in terms of
// which of our seeded nodes were/weren't called so it tolerates other
// nodes already present in the shared test database.
func TestAppCatalogPushAll_FansOutToActiveNodes(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeRepo := repo.NewNodeRepo(db)
	appRepo := repo.NewAppCatalogRepo(db)

	suffix := uuid.NewString()[:8]

	// Seed nodes: 2 active, 1 revoked, 1 empty AgentURL.
	active1 := &models.Node{
		Name: "push-active1-" + suffix, Hostname: "active1-" + suffix, IPAddress: "10.1.0.1",
		Mode: models.NodeModeAllInOne, Status: models.NodeStatusActive,
		MaxAccounts: 100, AgentURL: "grpc://active1-" + suffix + ":9090", AgentToken: "tok",
	}
	active2 := &models.Node{
		Name: "push-active2-" + suffix, Hostname: "active2-" + suffix, IPAddress: "10.1.0.2",
		Mode: models.NodeModeAllInOne, Status: models.NodeStatusActive,
		MaxAccounts: 100, AgentURL: "grpc://active2-" + suffix + ":9090", AgentToken: "tok",
	}
	revoked := &models.Node{
		Name: "push-revoked-" + suffix, Hostname: "revoked-" + suffix, IPAddress: "10.1.0.3",
		Mode: models.NodeModeAllInOne, Status: models.NodeStatusActive,
		MaxAccounts: 100, AgentURL: "grpc://revoked-" + suffix + ":9090", AgentToken: "tok",
	}
	noURL := &models.Node{
		Name: "push-nourl-" + suffix, Hostname: "nourl-" + suffix, IPAddress: "10.1.0.4",
		Mode: models.NodeModeAllInOne, Status: models.NodeStatusActive,
		MaxAccounts: 100, AgentURL: "", AgentToken: "tok",
	}

	for _, n := range []*models.Node{active1, active2, revoked, noURL} {
		if err := nodeRepo.Create(t.Context(), n); err != nil {
			t.Fatalf("create node %q: %v", n.Name, err)
		}
	}
	// Revoke the "revoked" node.
	if err := nodeRepo.Revoke(t.Context(), revoked.ID, time.Now()); err != nil {
		t.Fatalf("revoke node: %v", err)
	}
	t.Cleanup(func() {
		for _, n := range []*models.Node{active1, active2, revoked, noURL} {
			if n.ID != uuid.Nil {
				_, _ = db.Exec("DELETE FROM nodes WHERE id = $1", n.ID)
			}
		}
	})

	// Seed app catalog entries: 2 enabled, 1 disabled.
	slugA := "push-app-a-" + suffix
	slugB := "push-app-b-" + suffix
	slugDis := "push-app-dis-" + suffix
	appA := &models.AppCatalog{
		Slug: slugA, Name: "App A", Version: "1.0.0", Enabled: true,
		Manifest: appmanifest.Manifest{
			Slug: slugA, Name: "App A", Version: "1.0.0",
			Fetch:   appmanifest.Fetch{URL: "https://example.com/a.tar.gz", SHA256: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
			Setup:   "echo done",
			Success: appmanifest.Success{InstalledMarker: "marker"},
		},
	}
	appB := &models.AppCatalog{
		Slug: slugB, Name: "App B", Version: "2.0.0", Enabled: true,
		Manifest: appmanifest.Manifest{
			Slug: slugB, Name: "App B", Version: "2.0.0",
			Fetch:   appmanifest.Fetch{URL: "https://example.com/b.tar.gz", SHA256: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"},
			Setup:   "echo done",
			Success: appmanifest.Success{InstalledMarker: "marker"},
		},
	}
	appDis := &models.AppCatalog{
		Slug: slugDis, Name: "Disabled App", Version: "1.0.0", Enabled: false,
		Manifest: appmanifest.Manifest{
			Slug: slugDis, Name: "Disabled App", Version: "1.0.0",
			Fetch:   appmanifest.Fetch{URL: "https://example.com/dis.tar.gz", SHA256: "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"},
			Setup:   "echo done",
			Success: appmanifest.Success{InstalledMarker: "marker"},
		},
	}
	for _, a := range []*models.AppCatalog{appA, appB, appDis} {
		if err := appRepo.Create(t.Context(), a); err != nil {
			t.Fatalf("create app %q: %v", a.Slug, err)
		}
	}
	t.Cleanup(func() {
		for _, a := range []*models.AppCatalog{appA, appB, appDis} {
			if a.ID != uuid.Nil {
				_ = appRepo.Delete(t.Context(), a.ID)
			}
		}
	})

	fake := &fakeAppSetter{}
	svc := service.NewAppCatalogPushService(appRepo, nodeRepo, fake, quietLogger())

	_, errs := svc.PushAll(t.Context())
	if len(errs) != 0 {
		t.Fatalf("PushAll returned errors: %v", errs)
	}

	// Assert which of our seeded nodes were (and weren't) called.
	calledIDs := fake.calledNodeIDs()
	if !calledIDs[active1.ID] {
		t.Errorf("active1 node %s was not pushed", active1.ID)
	}
	if !calledIDs[active2.ID] {
		t.Errorf("active2 node %s was not pushed", active2.ID)
	}
	if calledIDs[revoked.ID] {
		t.Errorf("revoked node %s must be skipped", revoked.ID)
	}
	if calledIDs[noURL.ID] {
		t.Errorf("empty-URL node %s must be skipped", noURL.ID)
	}

	// Every SetApps call for our active nodes must carry the 2 enabled apps.
	// (Other nodes in the DB share the same catalog request, so any call we
	// inspect must have at least the 2 enabled slugs.)
	for _, call := range fake.calls {
		if call.NodeID != active1.ID && call.NodeID != active2.ID {
			continue
		}
		slugsInReq := make(map[string]bool)
		for _, am := range call.Req.Apps {
			slugsInReq[am.Slug] = true
		}
		if !slugsInReq[slugA] {
			t.Errorf("node %s request missing slug %q", call.NodeID, slugA)
		}
		if !slugsInReq[slugB] {
			t.Errorf("node %s request missing slug %q", call.NodeID, slugB)
		}
		if slugsInReq[slugDis] {
			t.Errorf("node %s request must not contain disabled slug %q", call.NodeID, slugDis)
		}
	}
}

// TestAppCatalogPushAll_CollectsPerNodeErrorsNonFatal verifies that a
// per-node SetApps error is collected and does not abort the fan-out.
// We seed 2 new nodes; n1 always fails, n2 always succeeds. We then
// assert that n1's error was collected and n2 was still reached.
func TestAppCatalogPushAll_CollectsPerNodeErrorsNonFatal(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeRepo := repo.NewNodeRepo(db)
	appRepo := repo.NewAppCatalogRepo(db)

	suffix := uuid.NewString()[:8]

	// Seed 2 active nodes.
	n1 := &models.Node{
		Name: "push-err1-" + suffix, Hostname: "err1-" + suffix, IPAddress: "10.2.0.1",
		Mode: models.NodeModeAllInOne, Status: models.NodeStatusActive,
		MaxAccounts: 100, AgentURL: "grpc://err1-" + suffix + ":9090", AgentToken: "tok",
	}
	n2 := &models.Node{
		Name: "push-err2-" + suffix, Hostname: "err2-" + suffix, IPAddress: "10.2.0.2",
		Mode: models.NodeModeAllInOne, Status: models.NodeStatusActive,
		MaxAccounts: 100, AgentURL: "grpc://err2-" + suffix + ":9090", AgentToken: "tok",
	}
	for _, n := range []*models.Node{n1, n2} {
		if err := nodeRepo.Create(t.Context(), n); err != nil {
			t.Fatalf("create node: %v", err)
		}
	}
	t.Cleanup(func() {
		for _, n := range []*models.Node{n1, n2} {
			if n.ID != uuid.Nil {
				_, _ = db.Exec("DELETE FROM nodes WHERE id = $1", n.ID)
			}
		}
	})

	slug := "push-err-app-" + suffix
	app := &models.AppCatalog{
		Slug: slug, Name: "Error App", Version: "1.0.0", Enabled: true,
		Manifest: appmanifest.Manifest{
			Slug: slug, Name: "Error App", Version: "1.0.0",
			Fetch:   appmanifest.Fetch{URL: "https://example.com/err.tar.gz", SHA256: "dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd"},
			Setup:   "echo done",
			Success: appmanifest.Success{InstalledMarker: "marker"},
		},
	}
	if err := appRepo.Create(t.Context(), app); err != nil {
		t.Fatalf("create app: %v", err)
	}
	t.Cleanup(func() {
		if app.ID != uuid.Nil {
			_ = appRepo.Delete(t.Context(), app.ID)
		}
	})

	// n1 always fails; all others (including n2 and pre-existing nodes) succeed.
	failID := n1.ID
	var n1Errs int
	fake := &fakeAppSetter{
		errFn: func(nodeID uuid.UUID) error {
			if nodeID == failID {
				n1Errs++
				return errors.New("agent unavailable")
			}
			return nil
		},
	}

	svc := service.NewAppCatalogPushService(appRepo, nodeRepo, fake, quietLogger())
	_, errs := svc.PushAll(t.Context())

	// Exactly one error must mention n1.
	if n1Errs != 1 {
		t.Errorf("n1 errFn called %d times, want 1", n1Errs)
	}
	// n1 error must appear in collected errors.
	if len(errs) == 0 {
		t.Error("PushAll must collect per-node errors, got none")
	}
	// Verify that at least one collected error references n1 by name.
	found := false
	for _, e := range errs {
		if strings.Contains(e.Error(), n1.Name) {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("expected a collected error referencing n1, got: %v", errs)
	}

	// n2 must have been called (fan-out continued past n1's error).
	calledIDs := fake.calledNodeIDs()
	if !calledIDs[n2.ID] {
		t.Errorf("n2 node %s was not called — fan-out must continue past n1 error", n2.ID)
	}
}

// TestAppCatalogPushAllSkipsDisabledManifests verifies that only
// enabled entries are included in the SetApps request payload when
// pushed to our seeded node.
func TestAppCatalogPushAllSkipsDisabledManifests(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeRepo := repo.NewNodeRepo(db)
	appRepo := repo.NewAppCatalogRepo(db)

	suffix := uuid.NewString()[:8]

	// Seed 1 active node.
	n := &models.Node{
		Name: "push-dis-node-" + suffix, Hostname: "dis-node-" + suffix, IPAddress: "10.3.0.1",
		Mode: models.NodeModeAllInOne, Status: models.NodeStatusActive,
		MaxAccounts: 100, AgentURL: "grpc://dis-node-" + suffix + ":9090", AgentToken: "tok",
	}
	if err := nodeRepo.Create(t.Context(), n); err != nil {
		t.Fatalf("create node: %v", err)
	}
	t.Cleanup(func() {
		if n.ID != uuid.Nil {
			_, _ = db.Exec("DELETE FROM nodes WHERE id = $1", n.ID)
		}
	})

	slugEn := "dis-test-en-" + suffix
	slugDis := "dis-test-dis-" + suffix

	enabled := &models.AppCatalog{
		Slug: slugEn, Name: "Enabled", Version: "1.0.0", Enabled: true,
		Manifest: appmanifest.Manifest{
			Slug: slugEn, Name: "Enabled", Version: "1.0.0",
			Fetch:   appmanifest.Fetch{URL: "https://example.com/en.tar.gz", SHA256: "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"},
			Setup:   "echo done",
			Success: appmanifest.Success{InstalledMarker: "marker"},
		},
	}
	disabled := &models.AppCatalog{
		Slug: slugDis, Name: "Disabled", Version: "1.0.0", Enabled: false,
		Manifest: appmanifest.Manifest{
			Slug: slugDis, Name: "Disabled", Version: "1.0.0",
			Fetch:   appmanifest.Fetch{URL: "https://example.com/dis.tar.gz", SHA256: "ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"},
			Setup:   "echo done",
			Success: appmanifest.Success{InstalledMarker: "marker"},
		},
	}
	for _, a := range []*models.AppCatalog{enabled, disabled} {
		if err := appRepo.Create(t.Context(), a); err != nil {
			t.Fatalf("create app %q: %v", a.Slug, err)
		}
	}
	t.Cleanup(func() {
		for _, a := range []*models.AppCatalog{enabled, disabled} {
			if a.ID != uuid.Nil {
				_ = appRepo.Delete(t.Context(), a.ID)
			}
		}
	})

	fake := &fakeAppSetter{}
	svc := service.NewAppCatalogPushService(appRepo, nodeRepo, fake, quietLogger())

	_, errs := svc.PushAll(t.Context())
	if len(errs) != 0 {
		t.Fatalf("unexpected errors: %v", errs)
	}

	// Our seeded node must have been called.
	calledIDs := fake.calledNodeIDs()
	if !calledIDs[n.ID] {
		t.Fatalf("seeded node %s was not called by PushAll", n.ID)
	}

	// The call for our node must include the enabled slug and exclude
	// the disabled one.
	var nodeCall *fakeSetAppsCall
	for i := range fake.calls {
		if fake.calls[i].NodeID == n.ID {
			nodeCall = &fake.calls[i]
			break
		}
	}
	if nodeCall == nil {
		t.Fatalf("no SetApps call found for node %s", n.ID)
	}

	slugsInReq := make(map[string]bool)
	for _, am := range nodeCall.Req.Apps {
		slugsInReq[am.Slug] = true
	}
	if !slugsInReq[slugEn] {
		t.Errorf("enabled slug %q missing from request", slugEn)
	}
	if slugsInReq[slugDis] {
		t.Errorf("disabled slug %q must not appear in request", slugDis)
	}
}
