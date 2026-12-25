package service_test

import (
	"bytes"
	"context"
	"database/sql"
	"log/slog"
	"net"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
	"github.com/pidginhost/ph-panel/pkg/agentclient"
)

// recordingProvisioning captures every ApplyChange request so the
// hook test can assert on the full ChangeRequest shape (oneof branch,
// tenant id, change type, field values) — not just the op_id that
// countingProvisioning records.
type recordingProvisioning struct {
	agentv1.UnimplementedProvisioningServiceServer

	mu       sync.Mutex
	requests []*agentv1.ChangeRequest
	calls    atomic.Int64
}

// ListResources answers as a node that holds nothing.
func (s *recordingProvisioning) ListResources(context.Context, *agentv1.ListResourcesRequest) (*agentv1.ListResourcesResponse, error) {
	return &agentv1.ListResourcesResponse{}, nil
}

func (s *recordingProvisioning) ApplyChange(_ context.Context, req *agentv1.ChangeRequest) (*agentv1.ChangeResult, error) {
	s.calls.Add(1)
	s.mu.Lock()
	s.requests = append(s.requests, req)
	s.mu.Unlock()
	return &agentv1.ChangeResult{Success: true, Message: "ok"}, nil
}

func (s *recordingProvisioning) snapshotRequests() []*agentv1.ChangeRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*agentv1.ChangeRequest, len(s.requests))
	copy(out, s.requests)
	return out
}

// startRecordingStub wires a bufconn-backed ProvisioningService using
// the supplied stub and returns a dialer that the pusher can use.
func startRecordingStub(t *testing.T, stub agentv1.ProvisioningServiceServer) func(uuid.UUID, string) (*agentclient.Client, error) {
	t.Helper()
	lis := bufconn.Listen(1 << 16)
	srv := grpc.NewServer()
	agentv1.RegisterProvisioningServiceServer(srv, stub)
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

// seedAccountOnNode creates an account pinned to nodeID. Used by the
// hook tests to give tenantNode() a valid NodeID to look up. Seeds
// two users (owner + account) because accounts.reseller_id is NOT
// NULL in the schema.
func seedAccountOnNode(t *testing.T, nodeID uuid.UUID) uuid.UUID {
	t.Helper()
	db := openPusherTestDB(t)

	ownerID := uuid.New()
	userID := uuid.New()
	accountID := uuid.New()

	_, err := db.Exec(`INSERT INTO users (id, username, email, password_hash, role)
		VALUES ($1, $2, $3, 'x', 'owner')`,
		ownerID, "o-"+uuid.NewString()[:8], "o-"+uuid.NewString()[:8]+"@example.test")
	require.NoError(t, err, "seed owner")
	_, err = db.Exec(`INSERT INTO users (id, username, email, password_hash, role)
		VALUES ($1, $2, $3, 'x', 'account')`,
		userID, "u-"+uuid.NewString()[:8], "u-"+uuid.NewString()[:8]+"@example.test")
	require.NoError(t, err, "seed user")

	_, err = db.Exec(`INSERT INTO accounts (id, user_id, reseller_id, plan_id, node_id, status, main_domain)
		VALUES ($1, $2, $3, NULL, $4, 'active', $5)`,
		accountID, userID, ownerID, nodeID, "seed-"+uuid.NewString()[:8]+".test")
	require.NoError(t, err, "seed account")

	t.Cleanup(func() {
		_, _ = db.Exec("DELETE FROM accounts WHERE id = $1", accountID)
		_, _ = db.Exec("DELETE FROM users WHERE id IN ($1, $2)", userID, ownerID)
	})
	return accountID
}

func TestAgentPushHooks_DomainCreated_FiresApplyChange(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID := seedNode(t, db)
	accountID := seedAccountOnNode(t, nodeID)
	domainID := uuid.New()
	_, err := db.Exec(`INSERT INTO domains (id, account_id, name, type, document_root, status, mail_routing, ssl_enabled, mta_sts_mode, directory_index_mode)
		VALUES ($1, $2, 'created.example', 'addon', '/srv/created', 'active', 'remote', false, 'enforce', 'disabled')`,
		domainID, accountID)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO domain_redirects (account_id, domain_id, source_path, target_url, status_code, preserve_path)
		VALUES ($1, $2, '/old', 'https://example.net/new', 302, true)`,
		accountID, domainID)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO domain_hotlink_protection
		(account_id, domain_id, enabled, allowed_hosts, protected_extensions, allow_empty_referer, redirect_url)
		VALUES ($1, $2, true, $3, $4, true, 'https://created.example/blocked.png')`,
		accountID, domainID, pq.Array([]string{"cdn.example.com"}), pq.Array([]string{"jpg", "png"}))
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO domain_ip_rules (account_id, domain_id, cidr, action)
		VALUES ($1, $2, '198.51.100.0/24', 'deny')`,
		accountID, domainID)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO domain_directory_index_rules (account_id, domain_id, path, mode)
		VALUES ($1, $2, '/downloads', 'enabled')`,
		accountID, domainID)
	require.NoError(t, err)
	_, err = db.Exec(`WITH dir AS (
			INSERT INTO protected_directories (account_id, domain_id, path, realm)
			VALUES ($1, $2, '/admin', 'Staff') RETURNING id)
		INSERT INTO protected_directory_users (protected_directory_id, username, password_hash)
		SELECT id, 'staff', 'stored-hash' FROM dir`,
		accountID, domainID)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO domain_error_pages (account_id, domain_id, status_code, content_html)
		VALUES ($1, $2, 404, '<h1>missing</h1>')`,
		accountID, domainID)
	require.NoError(t, err)

	stub := &recordingProvisioning{}
	dialer := startRecordingStub(t, stub)

	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(dialer)
	pusher.WithOperationIDGenerator(func() string { return "hook-op-create" })

	// The constructor alone must wire every domain reader: a hook set
	// missing one would push Domains without that state.

	hooks := service.NewAgentPushHooks(pusher, db, nil, quietLogger())
	var wg sync.WaitGroup
	hooks.WithSpawn(service.InlineSpawn(&wg))

	events := service.NewEventDispatcher()
	service.RegisterAgentPushHooks(events, hooks)

	events.Emit(t.Context(), service.Event{
		Type:      service.EventDomainCreated,
		AccountID: accountID,
		Domain: &models.Domain{
			ID:                 domainID,
			AccountID:          accountID,
			Name:               "created.example",
			DocumentRoot:       "/srv/created",
			Type:               models.DomainTypeAddon,
			Status:             models.DomainStatusActive,
			MailRouting:        models.DomainMailRoutingRemote,
			MTASTSMode:         models.MTASTSModeEnforce,
			DirectoryIndexMode: models.DirectoryIndexModeDisabled,
		},
	})
	wg.Wait()

	reqs := stub.snapshotRequests()
	require.Len(t, reqs, 1, "expected one ApplyChange call")
	got := reqs[0]
	assert.Equal(t, "hook-op-create", got.OperationId)
	assert.Equal(t, accountID.String(), got.TenantId)
	assert.Equal(t, agentv1.ChangeType_CREATE, got.Type)

	dchange, ok := got.Change.(*agentv1.ChangeRequest_Domain)
	require.True(t, ok, "expected Domain oneof branch")
	assert.Equal(t, "created.example", dchange.Domain.Name)
	assert.Equal(t, "/srv/created", dchange.Domain.DocumentRoot)
	assert.Equal(t, agentv1.MailRouting_MAIL_ROUTING_REMOTE, dchange.Domain.MailRouting)
	assert.Equal(t, models.MTASTSModeEnforce, dchange.Domain.MtaStsMode)
	require.Len(t, dchange.Domain.Redirects, 1)
	assert.Equal(t, "/old", dchange.Domain.Redirects[0].SourcePath)
	assert.Equal(t, "https://example.net/new", dchange.Domain.Redirects[0].TargetUrl)
	assert.Equal(t, uint32(302), dchange.Domain.Redirects[0].StatusCode)
	assert.True(t, dchange.Domain.Redirects[0].PreservePath)
	require.NotNil(t, dchange.Domain.HotlinkProtection)
	assert.True(t, dchange.Domain.HotlinkProtection.Enabled)
	assert.Equal(t, []string{"cdn.example.com"}, dchange.Domain.HotlinkProtection.AllowedHosts)
	assert.Equal(t, []string{"jpg", "png"}, dchange.Domain.HotlinkProtection.ProtectedExtensions)
	assert.True(t, dchange.Domain.HotlinkProtection.AllowEmptyReferer)
	assert.Equal(t, "https://created.example/blocked.png", dchange.Domain.HotlinkProtection.RedirectUrl)
	require.Len(t, dchange.Domain.IpAccessRules, 1)
	assert.Equal(t, "198.51.100.0/24", dchange.Domain.IpAccessRules[0].Cidr)
	assert.Equal(t, models.DomainIPRuleActionDeny, dchange.Domain.IpAccessRules[0].Action)
	assert.Equal(t, models.DirectoryIndexModeDisabled, dchange.Domain.DirectoryIndexMode)
	require.Len(t, dchange.Domain.DirectoryIndexRules, 1)
	assert.Equal(t, "/downloads", dchange.Domain.DirectoryIndexRules[0].Path)
	assert.Equal(t, models.DirectoryIndexRuleModeEnabled, dchange.Domain.DirectoryIndexRules[0].Mode)
	require.Len(t, dchange.Domain.ProtectedDirectories, 1)
	assert.Equal(t, "/admin", dchange.Domain.ProtectedDirectories[0].Path)
	assert.Equal(t, "Staff", dchange.Domain.ProtectedDirectories[0].Realm)
	require.Len(t, dchange.Domain.ProtectedDirectories[0].Users, 1)
	assert.Equal(t, "staff", dchange.Domain.ProtectedDirectories[0].Users[0].Username)
	require.Len(t, dchange.Domain.ErrorPages, 1)
	assert.Equal(t, uint32(404), dchange.Domain.ErrorPages[0].StatusCode)
}

func TestAgentPushHooks_DomainEventsIncludeErrorPages(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID := seedNode(t, db)
	accountID := seedAccountOnNode(t, nodeID)
	domainID := seedDomainForAccount(t, accountID, "errors.example")
	_, err := db.Exec(`UPDATE domains SET mta_sts_mode='enforce', php_version='8.3', waf_mode='detect' WHERE id=$1`, domainID)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO domain_error_pages (account_id, domain_id, status_code, content_html)
		VALUES ($1, $2, 404, '<h1>missing</h1>')`,
		accountID, domainID)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO domain_directory_index_rules (account_id, domain_id, path, mode)
		VALUES ($1, $2, '/downloads', 'enabled')`,
		accountID, domainID)
	require.NoError(t, err)

	stub := &recordingProvisioning{}
	dialer := startRecordingStub(t, stub)

	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(dialer)

	hooks := service.NewAgentPushHooks(pusher, db, nil, quietLogger())
	var wg sync.WaitGroup
	hooks.WithSpawn(service.InlineSpawn(&wg))

	events := service.NewEventDispatcher()
	service.RegisterAgentPushHooks(events, hooks)

	domain := &models.Domain{
		ID:           domainID,
		AccountID:    accountID,
		Name:         "errors.example",
		DocumentRoot: "/srv/home",
		Type:         models.DomainTypeAddon,
		Status:       models.DomainStatusActive,
		MTASTSMode:   models.MTASTSModeEnforce,
		PHPVersion:   "8.3",
		WAFMode:      "detect",
	}
	cases := []struct {
		name   string
		event  service.Event
		domain func(*agentv1.ChangeRequest) *agentv1.Domain
	}{
		{
			name:  "domain create",
			event: service.Event{Type: service.EventDomainCreated, AccountID: accountID, Domain: domain},
			domain: func(req *agentv1.ChangeRequest) *agentv1.Domain {
				return req.Change.(*agentv1.ChangeRequest_Domain).Domain
			},
		},
		{
			name:  "domain update",
			event: service.Event{Type: service.EventDomainUpdated, AccountID: accountID, Domain: domain},
			domain: func(req *agentv1.ChangeRequest) *agentv1.Domain {
				return req.Change.(*agentv1.ChangeRequest_Domain).Domain
			},
		},
		{
			name:  "ssl change",
			event: service.Event{Type: service.EventDomainSSLChanged, AccountID: accountID, Domain: domain},
			domain: func(req *agentv1.ChangeRequest) *agentv1.Domain {
				return req.Change.(*agentv1.ChangeRequest_Domain).Domain
			},
		},
		{
			name:  "mail policy change",
			event: service.Event{Type: service.EventDomainMailPolicyChanged, AccountID: accountID, Domain: domain},
			domain: func(req *agentv1.ChangeRequest) *agentv1.Domain {
				return req.Change.(*agentv1.ChangeRequest_Domain).Domain
			},
		},
		{
			name:  "dns change",
			event: service.Event{Type: service.EventDomainDnsChanged, AccountID: accountID, Domain: &models.Domain{ID: domainID}},
			domain: func(req *agentv1.ChangeRequest) *agentv1.Domain {
				return req.Change.(*agentv1.ChangeRequest_Domain).Domain
			},
		},
		{
			name: "account bootstrap",
			event: service.Event{
				Type:      service.EventAccountCreated,
				AccountID: accountID,
				Account:   &models.Account{ID: accountID, Status: models.StatusActive},
				User:      &models.User{Username: "alice"},
				Domain:    domain,
			},
			domain: func(req *agentv1.ChangeRequest) *agentv1.Domain {
				tenant := req.Change.(*agentv1.ChangeRequest_Tenant).Tenant
				require.Len(t, tenant.Domains, 1)
				return tenant.Domains[0]
			},
		},
	}

	for i, tc := range cases {
		events.Emit(t.Context(), tc.event)
		wg.Wait()

		reqs := stub.snapshotRequests()
		require.Len(t, reqs, i+1, tc.name)
		gotDomain := tc.domain(reqs[i])
		assert.Equal(t, models.MTASTSModeEnforce, gotDomain.MtaStsMode, tc.name)
		require.Len(t, gotDomain.ErrorPages, 1, tc.name)
		assert.Equal(t, uint32(404), gotDomain.ErrorPages[0].StatusCode, tc.name)
		assert.Equal(t, "<h1>missing</h1>", gotDomain.ErrorPages[0].Content, tc.name)
		require.Len(t, gotDomain.DirectoryIndexRules, 1, tc.name)
		assert.Equal(t, "/downloads", gotDomain.DirectoryIndexRules[0].Path, tc.name)
		assert.Equal(t, models.DirectoryIndexRuleModeEnabled, gotDomain.DirectoryIndexRules[0].Mode, tc.name)
		assert.Equal(t, "8.3", gotDomain.PhpVersion, tc.name)
		assert.Equal(t, "detect", gotDomain.WafMode, tc.name)
	}
}

func TestAgentPushHooks_DomainDeleted_FiresApplyChange(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID := seedNode(t, db)
	accountID := seedAccountOnNode(t, nodeID)

	stub := &recordingProvisioning{}
	dialer := startRecordingStub(t, stub)

	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(dialer)
	pusher.WithOperationIDGenerator(func() string { return "hook-op-delete" })

	hooks := service.NewAgentPushHooks(pusher, db, nil, quietLogger())
	var wg sync.WaitGroup
	hooks.WithSpawn(service.InlineSpawn(&wg))

	events := service.NewEventDispatcher()
	service.RegisterAgentPushHooks(events, hooks)

	domainID := seedDomainForAccount(t, accountID, "delete.example.com")
	require.NoError(t, repo.NewDomainRepo(db).Delete(t.Context(), domainID))
	events.Emit(t.Context(), service.Event{
		Type:      service.EventDomainDeleted,
		AccountID: accountID,
		Domain:    &models.Domain{ID: domainID},
	})
	wg.Wait()

	reqs := stub.snapshotRequests()
	require.Len(t, reqs, 1)
	got := reqs[0]
	assert.Equal(t, "hook-op-delete", got.OperationId)
	assert.Equal(t, agentv1.ChangeType_DELETE, got.Type)
	dchange, ok := got.Change.(*agentv1.ChangeRequest_Domain)
	require.True(t, ok)
	assert.Equal(t, "delete.example.com", dchange.Domain.Name)
}

func TestAgentPushHooks_UnplacedAccount_SkipsPush(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	// Account with no NodeID.
	ownerID := uuid.New()
	userID := uuid.New()
	accountID := uuid.New()
	_, err := db.Exec(`INSERT INTO users (id, username, email, password_hash, role)
		VALUES ($1, $2, $3, 'x', 'owner')`,
		ownerID, "o-"+uuid.NewString()[:8], "o-"+uuid.NewString()[:8]+"@example.test")
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO users (id, username, email, password_hash, role)
		VALUES ($1, $2, $3, 'x', 'account')`,
		userID, "u-"+uuid.NewString()[:8], "u-"+uuid.NewString()[:8]+"@example.test")
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO accounts (id, user_id, reseller_id, plan_id, node_id, status, main_domain)
		VALUES ($1, $2, $3, NULL, NULL, 'active', $4)`,
		accountID, userID, ownerID, "unplaced-"+uuid.NewString()[:8]+".test")
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.Exec("DELETE FROM accounts WHERE id = $1", accountID)
		_, _ = db.Exec("DELETE FROM users WHERE id IN ($1, $2)", userID, ownerID)
	})

	stub := &recordingProvisioning{}
	dialer := startRecordingStub(t, stub)

	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(dialer)

	hooks := service.NewAgentPushHooks(pusher, db, nil, quietLogger())
	var wg sync.WaitGroup
	hooks.WithSpawn(service.InlineSpawn(&wg))

	events := service.NewEventDispatcher()
	service.RegisterAgentPushHooks(events, hooks)

	events.Emit(t.Context(), service.Event{
		Type:      service.EventDomainCreated,
		AccountID: accountID,
		Domain:    &models.Domain{Name: "nope.example"},
	})
	wg.Wait()

	assert.Equal(t, int64(0), stub.calls.Load(), "unplaced account must not trigger a push")
}

func TestAgentPushHooks_NilDomain_IsIgnored(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID := seedNode(t, db)
	accountID := seedAccountOnNode(t, nodeID)

	stub := &recordingProvisioning{}
	dialer := startRecordingStub(t, stub)

	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(dialer)

	hooks := service.NewAgentPushHooks(pusher, db, nil, quietLogger())
	var wg sync.WaitGroup
	hooks.WithSpawn(service.InlineSpawn(&wg))

	events := service.NewEventDispatcher()
	service.RegisterAgentPushHooks(events, hooks)

	events.Emit(t.Context(), service.Event{
		Type:      service.EventDomainCreated,
		AccountID: accountID,
		Domain:    nil,
	})
	wg.Wait()

	assert.Equal(t, int64(0), stub.calls.Load())
}

// seedDomainForAccount creates a domain row the email hook can look
// up to resolve local_part → full address. Like every domain that
// predates ownership verification, it is verified as legacy.
func seedDomainForAccount(t *testing.T, accountID uuid.UUID, name string) uuid.UUID {
	t.Helper()
	db := openPusherTestDB(t)
	domainID := uuid.New()
	_, err := db.Exec(`INSERT INTO domains (id, account_id, name, type, status, document_root,
			ownership_verified_at, ownership_verified_via)
		VALUES ($1, $2, $3, 'addon', 'active', '/srv/home', NOW(), 'legacy')`,
		domainID, accountID, name)
	require.NoError(t, err, "seed domain")
	t.Cleanup(func() {
		_, _ = db.Exec("DELETE FROM domains WHERE id = $1", domainID)
	})
	return domainID
}

func TestAgentPushHooks_EmailCreated_FiresApplyChange(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID := seedNode(t, db)
	accountID := seedAccountOnNode(t, nodeID)
	domainID := seedDomainForAccount(t, accountID, "mail.example")

	stub := &recordingProvisioning{}
	dialer := startRecordingStub(t, stub)

	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(dialer)
	pusher.WithOperationIDGenerator(func() string { return "hook-email-create" })

	hooks := service.NewAgentPushHooks(pusher, db, nil, quietLogger())
	var wg sync.WaitGroup
	hooks.WithSpawn(service.InlineSpawn(&wg))

	events := service.NewEventDispatcher()
	service.RegisterAgentPushHooks(events, hooks)

	event := service.Event{
		Type:      service.EventEmailCreated,
		AccountID: accountID,
		Email: &models.EmailAccount{
			ID:           uuid.New(),
			AccountID:    accountID,
			DomainID:     domainID,
			LocalPart:    "alice",
			PasswordHash: "hash-goes-here",
			QuotaMB:      250,
			Status:       models.EmailStatusActive,
		},
	}
	require.NoError(t, repo.NewEmailAccountRepo(db).Create(t.Context(), event.Email))
	events.Emit(t.Context(), event)
	wg.Wait()

	reqs := stub.snapshotRequests()
	require.Len(t, reqs, 1)
	got := reqs[0]
	assert.Equal(t, "hook-email-create", got.OperationId)
	assert.Equal(t, accountID.String(), got.TenantId)
	assert.Equal(t, agentv1.ChangeType_CREATE, got.Type)

	echange, ok := got.Change.(*agentv1.ChangeRequest_Email)
	require.True(t, ok, "expected Email oneof branch")
	assert.Equal(t, "alice@mail.example", echange.Email.Address)
	assert.Equal(t, "hash-goes-here", echange.Email.PasswordHash)
	assert.Equal(t, uint64(250)*1024*1024, echange.Email.QuotaBytes)
}

func TestAgentPushHooks_EmailUpdated_FiresApplyChange(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID := seedNode(t, db)
	accountID := seedAccountOnNode(t, nodeID)
	domainID := seedDomainForAccount(t, accountID, "reset.example")

	stub := &recordingProvisioning{}
	dialer := startRecordingStub(t, stub)

	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(dialer)
	pusher.WithOperationIDGenerator(func() string { return "hook-email-update" })

	hooks := service.NewAgentPushHooks(pusher, db, nil, quietLogger())
	var wg sync.WaitGroup
	hooks.WithSpawn(service.InlineSpawn(&wg))

	events := service.NewEventDispatcher()
	service.RegisterAgentPushHooks(events, hooks)

	event := service.Event{
		Type:      service.EventEmailUpdated,
		AccountID: accountID,
		Email: &models.EmailAccount{
			ID:                   uuid.New(),
			AccountID:            accountID,
			DomainID:             domainID,
			LocalPart:            "alice",
			PasswordHash:         "new-hash",
			QuotaMB:              512,
			Status:               models.EmailStatusActive,
			AutoresponderEnabled: true,
			AutoresponderSubject: "Away",
			AutoresponderBody:    "Back tomorrow.",
			Filters: []models.EmailFilter{
				{
					ID:          "rule-1",
					Name:        "Invoices",
					Enabled:     true,
					Field:       "subject",
					Operator:    "contains",
					Value:       "Invoice",
					Action:      "fileinto",
					Destination: "Invoices",
				},
			},
		},
	}
	require.NoError(t, repo.NewEmailAccountRepo(db).Create(t.Context(), event.Email))
	require.NoError(t, repo.NewEmailAccountRepo(db).UpdateAutoresponder(t.Context(), event.Email.ID, true, event.Email.AutoresponderSubject, event.Email.AutoresponderBody))
	require.NoError(t, repo.NewEmailAccountRepo(db).UpdateFilters(t.Context(), event.Email.ID, event.Email.Filters))
	events.Emit(t.Context(), event)
	wg.Wait()

	reqs := stub.snapshotRequests()
	require.Len(t, reqs, 1)
	got := reqs[0]
	assert.Equal(t, "hook-email-update", got.OperationId)
	assert.Equal(t, accountID.String(), got.TenantId)
	assert.Equal(t, agentv1.ChangeType_UPDATE, got.Type)

	echange, ok := got.Change.(*agentv1.ChangeRequest_Email)
	require.True(t, ok, "expected Email oneof branch")
	assert.Equal(t, "alice@reset.example", echange.Email.Address)
	assert.Equal(t, "new-hash", echange.Email.PasswordHash)
	assert.Equal(t, uint64(512)*1024*1024, echange.Email.QuotaBytes)
	assert.True(t, echange.Email.AutoresponderEnabled)
	assert.Equal(t, "Away", echange.Email.AutoresponderSubject)
	assert.Equal(t, "Back tomorrow.", echange.Email.AutoresponderBody)
	require.Len(t, echange.Email.Filters, 1)
	assert.Equal(t, "rule-1", echange.Email.Filters[0].Id)
	assert.Equal(t, "subject", echange.Email.Filters[0].Field)
	assert.Equal(t, "fileinto", echange.Email.Filters[0].Action)
}

func TestAgentPushHooks_EmailCreated_RefreshesDomainName(t *testing.T) {
	// A queued event must not use an obsolete denormalised domain name.
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID := seedNode(t, db)
	accountID := seedAccountOnNode(t, nodeID)
	domainID := seedDomainForAccount(t, accountID, "denorm.example")

	stub := &recordingProvisioning{}
	dialer := startRecordingStub(t, stub)

	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(dialer)

	hooks := service.NewAgentPushHooks(pusher, db, nil, quietLogger())
	var wg sync.WaitGroup
	hooks.WithSpawn(service.InlineSpawn(&wg))

	events := service.NewEventDispatcher()
	service.RegisterAgentPushHooks(events, hooks)

	event := service.Event{
		Type:      service.EventEmailCreated,
		AccountID: accountID,
		Email: &models.EmailAccount{
			AccountID:  accountID,
			DomainID:   domainID,
			DomainName: "obsolete.example",
			Status:     models.EmailStatusActive,
			LocalPart:  "bob",
			QuotaMB:    100,
		},
	}
	require.NoError(t, repo.NewEmailAccountRepo(db).Create(t.Context(), event.Email))
	events.Emit(t.Context(), event)
	wg.Wait()

	reqs := stub.snapshotRequests()
	require.Len(t, reqs, 1)
	echange, ok := reqs[0].Change.(*agentv1.ChangeRequest_Email)
	require.True(t, ok)
	assert.Equal(t, "bob@denorm.example", echange.Email.Address)
}

func TestAgentPushHooks_EmailDeleted_FiresApplyChange(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID := seedNode(t, db)
	accountID := seedAccountOnNode(t, nodeID)
	domainID := seedDomainForAccount(t, accountID, "delmail.example")

	stub := &recordingProvisioning{}
	dialer := startRecordingStub(t, stub)

	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(dialer)
	pusher.WithOperationIDGenerator(func() string { return "hook-email-delete" })

	hooks := service.NewAgentPushHooks(pusher, db, nil, quietLogger())
	var wg sync.WaitGroup
	hooks.WithSpawn(service.InlineSpawn(&wg))

	events := service.NewEventDispatcher()
	service.RegisterAgentPushHooks(events, hooks)

	event := service.Event{
		Type:      service.EventEmailDeleted,
		AccountID: accountID,
		Email: &models.EmailAccount{
			ID:        uuid.New(),
			AccountID: accountID,
			DomainID:  domainID,
			LocalPart: "carol",
			Status:    models.EmailStatusDeleted,
		},
	}
	require.NoError(t, repo.NewEmailAccountRepo(db).Create(t.Context(), event.Email))
	events.Emit(t.Context(), event)
	wg.Wait()

	reqs := stub.snapshotRequests()
	require.Len(t, reqs, 1)
	got := reqs[0]
	assert.Equal(t, "hook-email-delete", got.OperationId)
	assert.Equal(t, agentv1.ChangeType_DELETE, got.Type)
	echange, ok := got.Change.(*agentv1.ChangeRequest_Email)
	require.True(t, ok)
	assert.Equal(t, "carol@delmail.example", echange.Email.Address)
	// Delete payload carries only the address — no hash, no quota.
	assert.Empty(t, echange.Email.PasswordHash)
	assert.Equal(t, uint64(0), echange.Email.QuotaBytes)
}

// seedPlan creates a plan with known limits so the
// onAccountUpdated hook has something to translate into
// agentv1.ResourceLimits.
func seedPlan(t *testing.T, memVmemMB, cpuLimit, ioLimit, nproc, diskMB int) uuid.UUID {
	t.Helper()
	db := openPusherTestDB(t)
	planID := uuid.New()
	_, err := db.Exec(`INSERT INTO plans (id, name, disk_space_mb, bandwidth_mb, memory_mb,
		cpu_cores, vmem_mb, cpu_limit, io_limit, nproc, max_domains, max_subdomains,
		max_email_accounts, max_databases)
		VALUES ($1, $2, $3, 0, 0, 1, $4, $5, $6, $7, 0, 0, 0, 0)`,
		planID, "test-plan-"+uuid.NewString()[:8], diskMB, memVmemMB, cpuLimit, ioLimit, nproc)
	require.NoError(t, err, "seed plan")
	t.Cleanup(func() {
		_, _ = db.Exec("DELETE FROM plans WHERE id = $1", planID)
	})
	return planID
}

func TestAgentPushHooks_AccountUpdated_FiresTenantUpdateWithLimits(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID := seedNode(t, db)
	planID := seedPlan(t /* vmem_mb= */, 2048 /* cpu_limit= */, 50,
		/* io_limit= */ 10 /* nproc= */, 256 /* disk_mb= */, 5000)
	accountID := seedAccountOnNode(t, nodeID)
	_, err := db.Exec(`UPDATE accounts SET plan_id=$2 WHERE id=$1`, accountID, planID)
	require.NoError(t, err)
	var username string
	require.NoError(t, db.QueryRow(`SELECT u.username FROM users u JOIN accounts a ON a.user_id=u.id WHERE a.id=$1`, accountID).Scan(&username))

	stub := &recordingProvisioning{}
	dialer := startRecordingStub(t, stub)

	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(dialer)
	pusher.WithOperationIDGenerator(func() string { return "hook-acct-update" })

	hooks := service.NewAgentPushHooks(pusher, db, nil, quietLogger())
	var wg sync.WaitGroup
	hooks.WithSpawn(service.InlineSpawn(&wg))

	events := service.NewEventDispatcher()
	service.RegisterAgentPushHooks(events, hooks)

	events.Emit(t.Context(), service.Event{
		Type:      service.EventAccountUpdated,
		AccountID: accountID,
		Account: &models.Account{
			ID:     accountID,
			Status: "active",
			PlanID: &planID,
		},
		User: &models.User{Username: "alice"},
	})
	wg.Wait()

	reqs := stub.snapshotRequests()
	require.Len(t, reqs, 1)
	got := reqs[0]
	assert.Equal(t, "hook-acct-update", got.OperationId)
	assert.Equal(t, agentv1.ChangeType_UPDATE, got.Type)
	tc, ok := got.Change.(*agentv1.ChangeRequest_Tenant)
	require.True(t, ok)
	assert.Equal(t, accountID.String(), tc.Tenant.Id)
	assert.Equal(t, username, tc.Tenant.Username)
	assert.Equal(t, "active", tc.Tenant.Status)
	require.NotNil(t, tc.Tenant.Limits)
	assert.Equal(t, uint64(2048)*1024*1024, tc.Tenant.Limits.MemoryMaxBytes,
		"2048 MB vmem → bytes")
	assert.Equal(t, uint64(50_000), tc.Tenant.Limits.CpuQuotaUs,
		"50%% CPU limit → 50000us quota over a 100000us period")
	assert.Equal(t, uint64(100_000), tc.Tenant.Limits.CpuPeriodUs)
	assert.Equal(t, uint64(10)*1024*1024, tc.Tenant.Limits.IoReadBps,
		"10 MB/s IO cap applies symmetrically to read")
	assert.Equal(t, uint64(10)*1024*1024, tc.Tenant.Limits.IoWriteBps)
	assert.Equal(t, uint32(256), tc.Tenant.Limits.PidsMax)
	assert.Equal(t, uint64(5000)*1024*1024, tc.Tenant.Limits.DiskQuotaBytes)

	// The stored default runtime must reach the agent with the limits.
	require.NotNil(t, tc.Tenant.Runtime, "Tenant UPDATE must carry Runtime so runtime changes propagate")
	assert.Equal(t, "php", tc.Tenant.Runtime.Runtime)
	assert.Equal(t, "8.5", tc.Tenant.Runtime.Version)
}

func TestAgentPushHooks_AccountUpdated_HonoursPerAccountRuntime(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID := seedNode(t, db)
	planID := seedPlan(t, 1024, 100, 5, 128, 2048)
	accountID := seedAccountOnNode(t, nodeID)
	_, err := db.Exec(`UPDATE accounts SET plan_id=$2, runtime_name='python', runtime_version='3.12' WHERE id=$1`, accountID, planID)
	require.NoError(t, err)

	stub := &recordingProvisioning{}
	dialer := startRecordingStub(t, stub)

	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(dialer)

	hooks := service.NewAgentPushHooks(pusher, db, nil, quietLogger())
	var wg sync.WaitGroup
	hooks.WithSpawn(service.InlineSpawn(&wg))

	events := service.NewEventDispatcher()
	service.RegisterAgentPushHooks(events, hooks)

	events.Emit(t.Context(), service.Event{
		Type:      service.EventAccountUpdated,
		AccountID: accountID,
		Account: &models.Account{
			ID:             accountID,
			Status:         "active",
			PlanID:         &planID,
			RuntimeName:    "python",
			RuntimeVersion: "3.12",
		},
		User: &models.User{Username: "alice"},
	})
	wg.Wait()

	reqs := stub.snapshotRequests()
	require.Len(t, reqs, 1)
	tc, ok := reqs[0].Change.(*agentv1.ChangeRequest_Tenant)
	require.True(t, ok)
	require.NotNil(t, tc.Tenant.Runtime)
	assert.Equal(t, "python", tc.Tenant.Runtime.Runtime,
		"per-account runtime override must reach the agent — without this the runtime selector UI would do nothing")
	assert.Equal(t, "3.12", tc.Tenant.Runtime.Version)
}

func TestAgentPushHooks_AccountUpdated_HonoursOverrideDiskSpace(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID := seedNode(t, db)
	planID := seedPlan(t, 1024, 100, 0, 128, 1000)
	accountID := seedAccountOnNode(t, nodeID)

	stub := &recordingProvisioning{}
	dialer := startRecordingStub(t, stub)

	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(dialer)

	hooks := service.NewAgentPushHooks(pusher, db, nil, quietLogger())
	var wg sync.WaitGroup
	hooks.WithSpawn(service.InlineSpawn(&wg))

	events := service.NewEventDispatcher()
	service.RegisterAgentPushHooks(events, hooks)

	override := int64(9999)
	_, err := db.Exec(`UPDATE accounts SET plan_id=$2, override_disk_space_mb=$3 WHERE id=$1`, accountID, planID, override)
	require.NoError(t, err)
	events.Emit(t.Context(), service.Event{
		Type:      service.EventAccountUpdated,
		AccountID: accountID,
		Account: &models.Account{
			ID:                  accountID,
			Status:              "active",
			PlanID:              &planID,
			OverrideDiskSpaceMB: &override,
		},
	})
	wg.Wait()

	reqs := stub.snapshotRequests()
	require.Len(t, reqs, 1)
	tc := reqs[0].Change.(*agentv1.ChangeRequest_Tenant)
	assert.Equal(t, uint64(9999)*1024*1024, tc.Tenant.Limits.DiskQuotaBytes,
		"per-account override must take precedence over plan.DiskSpaceMB")
}

func TestAgentPushHooks_AccountUpdated_NoPlanSkipsPush(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID := seedNode(t, db)
	accountID := seedAccountOnNode(t, nodeID)

	stub := &recordingProvisioning{}
	dialer := startRecordingStub(t, stub)

	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(dialer)

	hooks := service.NewAgentPushHooks(pusher, db, nil, quietLogger())
	var wg sync.WaitGroup
	hooks.WithSpawn(service.InlineSpawn(&wg))

	events := service.NewEventDispatcher()
	service.RegisterAgentPushHooks(events, hooks)

	events.Emit(t.Context(), service.Event{
		Type:      service.EventAccountUpdated,
		AccountID: accountID,
		Account: &models.Account{
			ID:     accountID,
			Status: "active",
			PlanID: nil, // no plan assigned
		},
	})
	wg.Wait()

	assert.Equal(t, int64(0), stub.calls.Load(),
		"accounts without a plan must not push a zero-limits Tenant UPDATE")
}

// Tenant-limits unit tests — no Postgres needed for the pure
// conversion logic.
func TestBuildResourceLimits_NilPlan(t *testing.T) {
	t.Parallel()
	assert.Nil(t, service.BuildResourceLimits(nil, nil))
}

func TestBuildResourceLimits_ZeroCPULimitMeansUnlimited(t *testing.T) {
	t.Parallel()
	plan := &models.Plan{VmemMB: 512, CPULimit: 0}
	limits := service.BuildResourceLimits(plan, nil)
	require.NotNil(t, limits)
	assert.Equal(t, uint64(0), limits.CpuQuotaUs)
	assert.Equal(t, uint64(0), limits.CpuPeriodUs,
		"no CPU limit → emit zero quota and zero period, which the agent reads as unlimited")
}

func TestBuildResourceLimits_FallsBackFromVmemToMemory(t *testing.T) {
	t.Parallel()
	// VmemMB unset → use MemoryMB (older plan shape).
	plan := &models.Plan{VmemMB: 0, MemoryMB: 256}
	limits := service.BuildResourceLimits(plan, nil)
	require.NotNil(t, limits)
	assert.Equal(t, uint64(256)*1024*1024, limits.MemoryMaxBytes)
}

func TestAgentPushHooks_TenantStatusChanged_FiresApplyChange(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID := seedNode(t, db)
	accountID := seedAccountOnNode(t, nodeID)
	_, err := db.Exec(`UPDATE accounts SET status='suspended' WHERE id=$1`, accountID)
	require.NoError(t, err)
	var username string
	require.NoError(t, db.QueryRow(`SELECT u.username FROM users u JOIN accounts a ON a.user_id=u.id WHERE a.id=$1`, accountID).Scan(&username))

	stub := &recordingProvisioning{}
	dialer := startRecordingStub(t, stub)

	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(dialer)
	pusher.WithOperationIDGenerator(func() string { return "hook-tenant-status" })

	hooks := service.NewAgentPushHooks(pusher, db, nil, quietLogger())
	var wg sync.WaitGroup
	hooks.WithSpawn(service.InlineSpawn(&wg))

	events := service.NewEventDispatcher()
	service.RegisterAgentPushHooks(events, hooks)

	events.Emit(t.Context(), service.Event{
		Type:      service.EventTenantStatusChanged,
		AccountID: accountID,
		Account: &models.Account{
			ID:     accountID,
			Status: "suspended",
		},
		User: &models.User{
			Username: "alice",
		},
	})
	wg.Wait()

	reqs := stub.snapshotRequests()
	require.Len(t, reqs, 1)
	got := reqs[0]
	assert.Equal(t, "hook-tenant-status", got.OperationId)
	assert.Equal(t, accountID.String(), got.TenantId)
	assert.Equal(t, agentv1.ChangeType_UPDATE, got.Type)
	tchange, ok := got.Change.(*agentv1.ChangeRequest_Tenant)
	require.True(t, ok, "expected Tenant oneof branch")
	assert.Equal(t, accountID.String(), tchange.Tenant.Id)
	assert.Equal(t, username, tchange.Tenant.Username)
	assert.Equal(t, "suspended", tchange.Tenant.Status)
	// No limits / domains / emails — only a status change.
	assert.Nil(t, tchange.Tenant.Limits)
	assert.Empty(t, tchange.Tenant.Domains)
}

func TestAgentPushHooks_TenantStatusChanged_NilAccount_IsIgnored(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID := seedNode(t, db)
	accountID := seedAccountOnNode(t, nodeID)

	stub := &recordingProvisioning{}
	dialer := startRecordingStub(t, stub)

	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(dialer)

	hooks := service.NewAgentPushHooks(pusher, db, nil, quietLogger())
	var wg sync.WaitGroup
	hooks.WithSpawn(service.InlineSpawn(&wg))

	events := service.NewEventDispatcher()
	service.RegisterAgentPushHooks(events, hooks)

	events.Emit(t.Context(), service.Event{
		Type:      service.EventTenantStatusChanged,
		AccountID: accountID,
		Account:   nil,
	})
	wg.Wait()

	assert.Equal(t, int64(0), stub.calls.Load())
}

func TestAgentPushHooks_SubdomainCreated_FiresApplyChange(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID := seedNode(t, db)
	accountID := seedAccountOnNode(t, nodeID)
	domainID := seedDomainForAccount(t, accountID, "parent.example")

	stub := &recordingProvisioning{}
	dialer := startRecordingStub(t, stub)

	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(dialer)
	pusher.WithOperationIDGenerator(func() string { return "hook-sub-create" })

	hooks := service.NewAgentPushHooks(pusher, db, nil, quietLogger())
	var wg sync.WaitGroup
	hooks.WithSpawn(service.InlineSpawn(&wg))

	events := service.NewEventDispatcher()
	service.RegisterAgentPushHooks(events, hooks)

	event := service.Event{
		Type:      service.EventSubdomainCreated,
		AccountID: accountID,
		Subdomain: &models.Subdomain{
			ID:           uuid.New(),
			AccountID:    accountID,
			DomainID:     domainID,
			Prefix:       "blog",
			DocumentRoot: "/home/alice/blog",
			Status:       models.DomainStatusActive,
		},
	}
	require.NoError(t, repo.NewSubdomainRepo(db).Create(t.Context(), event.Subdomain))
	events.Emit(t.Context(), event)
	wg.Wait()

	reqs := stub.snapshotRequests()
	require.Len(t, reqs, 1)
	got := reqs[0]
	assert.Equal(t, "hook-sub-create", got.OperationId)
	assert.Equal(t, agentv1.ChangeType_CREATE, got.Type)
	sc, ok := got.Change.(*agentv1.ChangeRequest_Subdomain)
	require.True(t, ok, "expected Subdomain oneof branch")
	assert.Equal(t, "blog.parent.example", sc.Subdomain.Name, "FQDN must be prefix + '.' + parent domain name")
	assert.Equal(t, "/home/alice/blog", sc.Subdomain.DocumentRoot)
}

func TestAgentPushHooks_SubdomainDeleted_FiresApplyChange(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID := seedNode(t, db)
	accountID := seedAccountOnNode(t, nodeID)
	domainID := seedDomainForAccount(t, accountID, "parent.example")

	stub := &recordingProvisioning{}
	dialer := startRecordingStub(t, stub)

	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(dialer)
	pusher.WithOperationIDGenerator(func() string { return "hook-sub-delete" })

	hooks := service.NewAgentPushHooks(pusher, db, nil, quietLogger())
	var wg sync.WaitGroup
	hooks.WithSpawn(service.InlineSpawn(&wg))

	events := service.NewEventDispatcher()
	service.RegisterAgentPushHooks(events, hooks)

	event := service.Event{
		Type:      service.EventSubdomainDeleted,
		AccountID: accountID,
		Subdomain: &models.Subdomain{
			ID: uuid.New(), AccountID: accountID, DomainID: domainID, Prefix: "shop", Status: models.DomainStatusDeleted,
		},
	}
	require.NoError(t, repo.NewSubdomainRepo(db).Create(t.Context(), event.Subdomain))
	events.Emit(t.Context(), event)
	wg.Wait()

	reqs := stub.snapshotRequests()
	require.Len(t, reqs, 1)
	got := reqs[0]
	assert.Equal(t, agentv1.ChangeType_DELETE, got.Type)
	sc, ok := got.Change.(*agentv1.ChangeRequest_Subdomain)
	require.True(t, ok)
	assert.Equal(t, "shop.parent.example", sc.Subdomain.Name)
}

func TestAgentPushHooks_TenantDeletedHonorsEventNodeOverride(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	currentNodeID := seedNode(t, db)
	overrideNodeID := seedNode(t, db)
	_, err := db.Exec(`UPDATE nodes SET agent_url = 'bufnet://override-node' WHERE id = $1`, overrideNodeID)
	require.NoError(t, err)
	accountID := seedAccountOnNode(t, currentNodeID)
	account, err := repo.NewAccountRepo(db).FindByID(t.Context(), accountID)
	require.NoError(t, err)
	require.NotNil(t, account)
	user, err := repo.NewUserRepo(db).FindByID(t.Context(), account.UserID)
	require.NoError(t, err)

	stub := &recordingProvisioning{}
	baseDialer := startRecordingStub(t, stub)
	var endpoints []string
	var dialedNodes []uuid.UUID

	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(func(nodeID uuid.UUID, endpoint string) (*agentclient.Client, error) {
		endpoints = append(endpoints, endpoint)
		dialedNodes = append(dialedNodes, nodeID)
		return baseDialer(nodeID, endpoint)
	})
	pusher.WithOperationIDGenerator(func() string { return "hook-tenant-delete-override" })

	hooks := service.NewAgentPushHooks(pusher, db, nil, quietLogger())
	var wg sync.WaitGroup
	hooks.WithSpawn(service.InlineSpawn(&wg))

	events := service.NewEventDispatcher()
	service.RegisterAgentPushHooks(events, hooks)
	events.Emit(t.Context(), service.Event{
		Type:      service.EventTenantDeleted,
		AccountID: accountID,
		NodeID:    &overrideNodeID,
		Account:   account,
		User:      user,
	})
	wg.Wait()

	require.Equal(t, []string{"bufnet://override-node"}, endpoints)
	require.Equal(t, []uuid.UUID{overrideNodeID}, dialedNodes,
		"the dial must expect the identity of the node whose agent_url it uses")
	reqs := stub.snapshotRequests()
	require.Len(t, reqs, 1)
	got := reqs[0]
	assert.Equal(t, agentv1.ChangeType_DELETE, got.Type)
	assert.Equal(t, accountID.String(), got.TenantId)
}

func TestAgentPushHooks_SubdomainCreated_EmptyPrefix_SkipsPush(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID := seedNode(t, db)
	accountID := seedAccountOnNode(t, nodeID)
	domainID := seedDomainForAccount(t, accountID, "parent.example")

	stub := &recordingProvisioning{}
	dialer := startRecordingStub(t, stub)

	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(dialer)

	hooks := service.NewAgentPushHooks(pusher, db, nil, quietLogger())
	var wg sync.WaitGroup
	hooks.WithSpawn(service.InlineSpawn(&wg))

	events := service.NewEventDispatcher()
	service.RegisterAgentPushHooks(events, hooks)

	event := service.Event{
		Type:      service.EventSubdomainCreated,
		AccountID: accountID,
		Subdomain: &models.Subdomain{
			ID: uuid.New(), AccountID: accountID, DomainID: domainID, Prefix: "", Status: models.DomainStatusActive,
		},
	}
	require.NoError(t, repo.NewSubdomainRepo(db).Create(t.Context(), event.Subdomain))
	events.Emit(t.Context(), event)
	wg.Wait()

	assert.Equal(t, int64(0), stub.calls.Load(), "empty prefix must not propagate — FQDN would collide with parent domain")
}

func TestAgentPushHooks_ForwarderCreated_FiresApplyChange(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID := seedNode(t, db)
	accountID := seedAccountOnNode(t, nodeID)
	domainID := seedDomainForAccount(t, accountID, "example.com")

	stub := &recordingProvisioning{}
	dialer := startRecordingStub(t, stub)

	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(dialer)
	pusher.WithOperationIDGenerator(func() string { return "hook-fwd-create" })

	hooks := service.NewAgentPushHooks(pusher, db, nil, quietLogger())
	var wg sync.WaitGroup
	hooks.WithSpawn(service.InlineSpawn(&wg))

	events := service.NewEventDispatcher()
	service.RegisterAgentPushHooks(events, hooks)

	forwarder := &models.EmailForwarder{
		AccountID: accountID, DomainID: domainID,
		Source: "sales@example.com", Destination: "alice@example.com",
	}
	require.NoError(t, repo.NewEmailForwarderRepo(db).Create(t.Context(), forwarder))
	events.Emit(t.Context(), service.Event{
		Type:      service.EventEmailForwarderCreated,
		AccountID: accountID,
		Forwarder: forwarder,
	})
	wg.Wait()

	reqs := stub.snapshotRequests()
	require.Len(t, reqs, 1)
	got := reqs[0]
	assert.Equal(t, "hook-fwd-create", got.OperationId)
	assert.Equal(t, agentv1.ChangeType_CREATE, got.Type)
	fc, ok := got.Change.(*agentv1.ChangeRequest_Forwarder)
	require.True(t, ok, "expected Forwarder oneof branch")
	assert.Equal(t, "sales@example.com", fc.Forwarder.Source)
	assert.Equal(t, "alice@example.com", fc.Forwarder.Destination)
}

func TestAgentPushHooks_ForwarderDeleted_FiresApplyChange(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID := seedNode(t, db)
	accountID := seedAccountOnNode(t, nodeID)
	domainID := seedDomainForAccount(t, accountID, "example.com")

	stub := &recordingProvisioning{}
	dialer := startRecordingStub(t, stub)

	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(dialer)

	hooks := service.NewAgentPushHooks(pusher, db, nil, quietLogger())
	var wg sync.WaitGroup
	hooks.WithSpawn(service.InlineSpawn(&wg))

	events := service.NewEventDispatcher()
	service.RegisterAgentPushHooks(events, hooks)

	events.Emit(t.Context(), service.Event{
		Type:      service.EventEmailForwarderDeleted,
		AccountID: accountID,
		Forwarder: &models.EmailForwarder{
			ID: uuid.New(), AccountID: accountID, DomainID: domainID, Source: "sales@example.com", Destination: "Alice@example.com",
		},
	})
	wg.Wait()

	reqs := stub.snapshotRequests()
	require.Len(t, reqs, 1)
	got := reqs[0]
	assert.Equal(t, agentv1.ChangeType_DELETE, got.Type)
	fc, ok := got.Change.(*agentv1.ChangeRequest_Forwarder)
	require.True(t, ok)
	assert.Equal(t, "sales@example.com", fc.Forwarder.Source)
	assert.Equal(t, "Alice@example.com", fc.Forwarder.Destination, "a source-only delete removes every recipient")
}

func TestAgentPushHooks_CronJobLifecycle_FiresApplyChange(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID := seedNode(t, db)
	accountID := seedAccountOnNode(t, nodeID)
	jobID := uuid.New()
	_, err := db.Exec(`INSERT INTO cron_jobs (id, account_id, schedule, command, comment, enabled)
		VALUES ($1, $2, '@hourly', '/usr/bin/php /home/alice/cron.php', 'poller', true)`, jobID, accountID)
	require.NoError(t, err)

	stub := &recordingProvisioning{}
	dialer := startRecordingStub(t, stub)

	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(dialer)
	pusher.WithOperationIDGenerator(func() string { return "hook-cron" })

	hooks := service.NewAgentPushHooks(pusher, db, nil, quietLogger())
	var wg sync.WaitGroup
	hooks.WithSpawn(service.InlineSpawn(&wg))

	events := service.NewEventDispatcher()
	service.RegisterAgentPushHooks(events, hooks)

	events.Emit(t.Context(), service.Event{
		Type:      service.EventCronJobCreated,
		AccountID: accountID,
		CronJob: &models.CronJob{
			ID:        jobID,
			AccountID: accountID,
			Schedule:  "@hourly",
			Command:   "/usr/bin/php /home/alice/cron.php",
			Comment:   "poller",
			Enabled:   true,
		},
	})
	_, err = db.Exec(`UPDATE cron_jobs SET schedule='*/15 * * * *', comment='every fifteen' WHERE id=$1`, jobID)
	require.NoError(t, err)
	events.Emit(t.Context(), service.Event{
		Type:      service.EventCronJobUpdated,
		AccountID: accountID,
		CronJob: &models.CronJob{
			ID:        jobID,
			AccountID: accountID,
			Schedule:  "*/15 * * * *",
			Command:   "/usr/bin/php /home/alice/cron.php",
			Comment:   "every fifteen",
			Enabled:   true,
		},
	})
	_, err = db.Exec(`DELETE FROM cron_jobs WHERE id=$1`, jobID)
	require.NoError(t, err)
	events.Emit(t.Context(), service.Event{
		Type:      service.EventCronJobDeleted,
		AccountID: accountID,
		CronJob: &models.CronJob{
			ID:        jobID,
			AccountID: accountID,
		},
	})
	wg.Wait()

	reqs := stub.snapshotRequests()
	require.Len(t, reqs, 3)

	assert.Equal(t, agentv1.ChangeType_CREATE, reqs[0].Type)
	created := reqs[0].GetCronJob()
	require.NotNil(t, created)
	assert.Equal(t, jobID.String(), created.Id)
	assert.Equal(t, "@hourly", created.Schedule)
	assert.Equal(t, "/usr/bin/php /home/alice/cron.php", created.Command)
	assert.True(t, created.Enabled)

	assert.Equal(t, agentv1.ChangeType_UPDATE, reqs[1].Type)
	updated := reqs[1].GetCronJob()
	require.NotNil(t, updated)
	assert.Equal(t, "*/15 * * * *", updated.Schedule)
	assert.Equal(t, "every fifteen", updated.Comment)

	assert.Equal(t, agentv1.ChangeType_DELETE, reqs[2].Type)
	deleted := reqs[2].GetCronJob()
	require.NotNil(t, deleted)
	assert.Equal(t, jobID.String(), deleted.Id)
	assert.Empty(t, deleted.Command)
}

func TestAgentPushHooks_EmailCreated_MissingDomain_SkipsPush(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID := seedNode(t, db)
	accountID := seedAccountOnNode(t, nodeID)

	stub := &recordingProvisioning{}
	dialer := startRecordingStub(t, stub)

	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(dialer)

	hooks := service.NewAgentPushHooks(pusher, db, nil, quietLogger())
	var wg sync.WaitGroup
	hooks.WithSpawn(service.InlineSpawn(&wg))

	events := service.NewEventDispatcher()
	service.RegisterAgentPushHooks(events, hooks)

	events.Emit(t.Context(), service.Event{
		Type:      service.EventEmailCreated,
		AccountID: accountID,
		Email: &models.EmailAccount{
			AccountID: accountID,
			DomainID:  uuid.New(), // no matching row, no denormalised name
			LocalPart: "orphan",
			QuotaMB:   10,
		},
	})
	wg.Wait()

	assert.Equal(t, int64(0), stub.calls.Load(),
		"unresolvable domain must not propagate a half-qualified email")
}

func TestAgentPushHooks_AccountCreated_FiresTenantCreateWithLimits(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID := seedNode(t, db)
	accountID := seedAccountOnNode(t, nodeID)
	planID := seedPlan(t /* vmem_mb= */, 1024 /* cpu_limit= */, 100,
		/* io_limit= */ 5 /* nproc= */, 128 /* disk_mb= */, 2048)

	stub := &recordingProvisioning{}
	dialer := startRecordingStub(t, stub)

	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(dialer)
	pusher.WithOperationIDGenerator(func() string { return "hook-acct-create" })

	hooks := service.NewAgentPushHooks(pusher, db, nil, quietLogger())
	var wg sync.WaitGroup
	hooks.WithSpawn(service.InlineSpawn(&wg))

	events := service.NewEventDispatcher()
	service.RegisterAgentPushHooks(events, hooks)

	events.Emit(t.Context(), service.Event{
		Type:      service.EventAccountCreated,
		AccountID: accountID,
		Account: &models.Account{
			ID:     accountID,
			Status: "active",
			PlanID: &planID,
		},
		User: &models.User{Username: "alice"},
		Domain: &models.Domain{
			ID:           uuid.New(),
			AccountID:    accountID,
			Name:         "first.example",
			DocumentRoot: "/home/alice/public_html",
			Type:         models.DomainTypeAddon,
			Status:       "active",
		},
	})
	wg.Wait()

	reqs := stub.snapshotRequests()
	require.Len(t, reqs, 1)
	got := reqs[0]
	assert.Equal(t, "hook-acct-create", got.OperationId)
	assert.Equal(t, accountID.String(), got.TenantId)
	assert.Equal(t, agentv1.ChangeType_CREATE, got.Type)
	tc, ok := got.Change.(*agentv1.ChangeRequest_Tenant)
	require.True(t, ok, "expected Tenant oneof branch")
	assert.Equal(t, accountID.String(), tc.Tenant.Id)
	assert.Equal(t, "alice", tc.Tenant.Username)
	assert.Equal(t, "active", tc.Tenant.Status)
	require.NotNil(t, tc.Tenant.Limits)
	assert.Equal(t, uint64(1024)*1024*1024, tc.Tenant.Limits.MemoryMaxBytes)
	assert.Equal(t, uint64(2048)*1024*1024, tc.Tenant.Limits.DiskQuotaBytes)
	require.Len(t, tc.Tenant.Domains, 1, "initial domain must travel with the Tenant CREATE")
	assert.Equal(t, "first.example", tc.Tenant.Domains[0].Name)
	assert.Equal(t, "/home/alice/public_html", tc.Tenant.Domains[0].DocumentRoot)

	// Tenant CREATE must carry a RuntimeConfig so the agent's runtime
	// provisioner spawns the per-tenant php-fpm pool. Without this the
	// nginx vhost falls through to IsStatic=true and every PHP request
	// 404s — the failure mode confirmed during the 2026-04-29 smoke test.
	require.NotNil(t, tc.Tenant.Runtime, "Tenant CREATE must carry a runtime so the agent starts php-fpm")
	assert.Equal(t, "php", tc.Tenant.Runtime.Runtime, "phase 2 default is PHP")
	assert.Equal(t, "8.5", tc.Tenant.Runtime.Version, "default version is 8.5")
}

func TestAgentPushHooks_AccountCreated_NoDomainStillFiresTenantCreate(t *testing.T) {
	// An account created without a MainDomain must still propagate to
	// the agent — otherwise the tenant's system user + cgroup + home
	// dir would never be provisioned until the first domain lands.
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID := seedNode(t, db)
	accountID := seedAccountOnNode(t, nodeID)
	planID := seedPlan(t, 512, 50, 0, 64, 1024)

	stub := &recordingProvisioning{}
	dialer := startRecordingStub(t, stub)

	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(dialer)

	hooks := service.NewAgentPushHooks(pusher, db, nil, quietLogger())
	var wg sync.WaitGroup
	hooks.WithSpawn(service.InlineSpawn(&wg))

	events := service.NewEventDispatcher()
	service.RegisterAgentPushHooks(events, hooks)

	events.Emit(t.Context(), service.Event{
		Type:      service.EventAccountCreated,
		AccountID: accountID,
		Account: &models.Account{
			ID:     accountID,
			Status: "active",
			PlanID: &planID,
		},
		User: &models.User{Username: "bob"},
	})
	wg.Wait()

	reqs := stub.snapshotRequests()
	require.Len(t, reqs, 1)
	tc := reqs[0].Change.(*agentv1.ChangeRequest_Tenant)
	assert.Equal(t, "bob", tc.Tenant.Username)
	assert.Empty(t, tc.Tenant.Domains)
	require.NotNil(t, tc.Tenant.Limits)
}

func TestAgentPushHooks_AccountCreated_NoPlanStillFiresTenantCreate(t *testing.T) {
	// Different rationale from onAccountUpdated: for CREATE we'd rather
	// the tenant exist on the agent without limits than not exist at
	// all. A follow-up UpdateAccount will sync limits once a plan is
	// assigned.
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID := seedNode(t, db)
	accountID := seedAccountOnNode(t, nodeID)

	stub := &recordingProvisioning{}
	dialer := startRecordingStub(t, stub)

	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(dialer)

	hooks := service.NewAgentPushHooks(pusher, db, nil, quietLogger())
	var wg sync.WaitGroup
	hooks.WithSpawn(service.InlineSpawn(&wg))

	events := service.NewEventDispatcher()
	service.RegisterAgentPushHooks(events, hooks)

	events.Emit(t.Context(), service.Event{
		Type:      service.EventAccountCreated,
		AccountID: accountID,
		Account: &models.Account{
			ID:     accountID,
			Status: "active",
			PlanID: nil,
		},
		User: &models.User{Username: "carol"},
	})
	wg.Wait()

	reqs := stub.snapshotRequests()
	require.Len(t, reqs, 1)
	tc := reqs[0].Change.(*agentv1.ChangeRequest_Tenant)
	assert.Equal(t, agentv1.ChangeType_CREATE, reqs[0].Type)
	assert.Nil(t, tc.Tenant.Limits,
		"no plan → no limits field; the agent applies cgroup defaults until a plan is assigned")
}

func TestAgentPushHooks_AccountCreated_UnplacedAccountSkipsPush(t *testing.T) {
	// Account created without a node placement — nothing to push to.
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	// seedUnplacedAccount inline: no NodeID.
	ownerID := uuid.New()
	userID := uuid.New()
	accountID := uuid.New()
	_, err := db.Exec(`INSERT INTO users (id, username, email, password_hash, role)
		VALUES ($1, $2, $3, 'x', 'owner')`,
		ownerID, "o-"+uuid.NewString()[:8], "o-"+uuid.NewString()[:8]+"@example.test")
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO users (id, username, email, password_hash, role)
		VALUES ($1, $2, $3, 'x', 'account')`,
		userID, "u-"+uuid.NewString()[:8], "u-"+uuid.NewString()[:8]+"@example.test")
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO accounts (id, user_id, reseller_id, plan_id, node_id, status, main_domain)
		VALUES ($1, $2, $3, NULL, NULL, 'active', $4)`,
		accountID, userID, ownerID, "unplaced-"+uuid.NewString()[:8]+".test")
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.Exec("DELETE FROM accounts WHERE id = $1", accountID)
		_, _ = db.Exec("DELETE FROM users WHERE id IN ($1, $2)", userID, ownerID)
	})

	stub := &recordingProvisioning{}
	dialer := startRecordingStub(t, stub)
	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(dialer)

	hooks := service.NewAgentPushHooks(pusher, db, nil, quietLogger())
	var wg sync.WaitGroup
	hooks.WithSpawn(service.InlineSpawn(&wg))

	events := service.NewEventDispatcher()
	service.RegisterAgentPushHooks(events, hooks)

	events.Emit(t.Context(), service.Event{
		Type:      service.EventAccountCreated,
		AccountID: accountID,
		Account: &models.Account{
			ID:     accountID,
			Status: "active",
		},
		User: &models.User{Username: "dan"},
	})
	wg.Wait()

	assert.Equal(t, int64(0), stub.calls.Load(),
		"unplaced account must not push a Tenant CREATE to a nonexistent node")
}

// seedZoneWithRecords inserts a DNS zone for an existing domain and a
// set of records, returning the zone id so tests can assert record
// membership without re-listing.
func seedZoneWithRecords(t *testing.T, domainID uuid.UUID, records []models.DnsRecord) uuid.UUID {
	t.Helper()
	db := openPusherTestDB(t)
	zoneID := uuid.New()
	_, err := db.Exec(`INSERT INTO dns_zones (id, domain_id, status, nameservers, admin_email, serial)
		VALUES ($1, $2, 'active', '{ns1.example.}', 'admin.example.com.', 1)`,
		zoneID, domainID)
	require.NoError(t, err, "seed zone")
	t.Cleanup(func() {
		_, _ = db.Exec("DELETE FROM dns_zones WHERE id = $1", zoneID)
	})
	for _, r := range records {
		_, err := db.Exec(`INSERT INTO dns_records (zone_id, type, name, content, ttl, priority)
			VALUES ($1, $2, $3, $4, $5, $6)`,
			zoneID, r.Type, r.Name, r.Content, r.TTL, r.Priority)
		require.NoError(t, err, "seed record")
	}
	return zoneID
}

func TestAgentPushHooks_DomainDnsChanged_FiresDomainUpdate(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID := seedNode(t, db)
	accountID := seedAccountOnNode(t, nodeID)
	domainID := seedDomainForAccount(t, accountID, "dns.example")
	seedZoneWithRecords(t, domainID, []models.DnsRecord{
		{Type: "A", Name: "@", Content: "1.2.3.4", TTL: 3600},
		{Type: "A", Name: "www", Content: "1.2.3.4", TTL: 3600},
		{Type: "MX", Name: "@", Content: "mail.dns.example.", TTL: 3600, Priority: 10},
	})

	stub := &recordingProvisioning{}
	dialer := startRecordingStub(t, stub)

	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(dialer)
	pusher.WithOperationIDGenerator(func() string { return "hook-dns-change" })

	hooks := service.NewAgentPushHooks(pusher, db, nil, quietLogger())
	var wg sync.WaitGroup
	hooks.WithSpawn(service.InlineSpawn(&wg))

	events := service.NewEventDispatcher()
	service.RegisterAgentPushHooks(events, hooks)

	events.Emit(t.Context(), service.Event{
		Type:      service.EventDomainDnsChanged,
		AccountID: accountID,
		Domain:    &models.Domain{ID: domainID},
	})
	wg.Wait()

	reqs := stub.snapshotRequests()
	require.Len(t, reqs, 1)
	got := reqs[0]
	assert.Equal(t, "hook-dns-change", got.OperationId)
	assert.Equal(t, accountID.String(), got.TenantId)
	assert.Equal(t, agentv1.ChangeType_UPDATE, got.Type)
	dc, ok := got.Change.(*agentv1.ChangeRequest_Domain)
	require.True(t, ok, "expected Domain oneof branch")
	assert.Equal(t, "dns.example", dc.Domain.Name)
	require.Len(t, dc.Domain.DnsRecords, 3, "all zone records must travel with the UPDATE")

	// Find the MX record and verify priority was folded into Data.
	var mx *agentv1.DNSRecord
	for _, r := range dc.Domain.DnsRecords {
		if r.Type == "MX" {
			mx = r
			break
		}
	}
	require.NotNil(t, mx)
	assert.Equal(t, "10 mail.dns.example.", mx.Data,
		"MX priority must be folded into Data — the agent proto has no dedicated priority field")
}

// The SOA MNAME comes from the zone's persisted nameserver list, so a
// later fleet setting edit does not rewrite existing zones.
func TestAgentPushHooks_DomainPush_CarriesSoaMname(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID := seedNode(t, db)
	accountID := seedAccountOnNode(t, nodeID)

	cases := []struct {
		name        string
		nameservers []string // nil: no zone at all
		want        string
	}{
		{"zone with nameservers", []string{"ns1.fleet.example.net.", "ns2.fleet.example.net."}, "ns1.fleet.example.net."},
		{"zone without nameservers", []string{}, ""},
		{"no zone", nil, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			domainID := seedDomainForAccount(t, accountID, "mname-"+uuid.NewString()[:8]+".example")
			if tc.nameservers != nil {
				zoneID := uuid.New()
				_, err := db.Exec(`INSERT INTO dns_zones (id, domain_id, status, nameservers, admin_email, serial)
					VALUES ($1, $2, 'active', $3, 'admin.example.com.', 1)`,
					zoneID, domainID, pq.Array(tc.nameservers))
				require.NoError(t, err, "seed zone")
				t.Cleanup(func() { _, _ = db.Exec("DELETE FROM dns_zones WHERE id = $1", zoneID) })
			}

			stub := &recordingProvisioning{}
			pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
			pusher.WithDialer(startRecordingStub(t, stub))
			hooks := service.NewAgentPushHooks(pusher, db, nil, quietLogger())
			var wg sync.WaitGroup
			hooks.WithSpawn(service.InlineSpawn(&wg))
			events := service.NewEventDispatcher()
			service.RegisterAgentPushHooks(events, hooks)

			events.Emit(t.Context(), service.Event{
				Type:      service.EventDomainDnsChanged,
				AccountID: accountID,
				Domain:    &models.Domain{ID: domainID},
			})
			wg.Wait()

			reqs := stub.snapshotRequests()
			require.Len(t, reqs, 1)
			dc, ok := reqs[0].Change.(*agentv1.ChangeRequest_Domain)
			require.True(t, ok, "expected Domain oneof branch")
			assert.Equal(t, tc.want, dc.Domain.SoaMname)
		})
	}
}

func TestAgentPushHooks_DomainDnsChanged_MissingDomainSkips(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID := seedNode(t, db)
	accountID := seedAccountOnNode(t, nodeID)

	stub := &recordingProvisioning{}
	dialer := startRecordingStub(t, stub)

	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(dialer)

	hooks := service.NewAgentPushHooks(pusher, db, nil, quietLogger())
	var wg sync.WaitGroup
	hooks.WithSpawn(service.InlineSpawn(&wg))

	events := service.NewEventDispatcher()
	service.RegisterAgentPushHooks(events, hooks)

	// Emit with a domain id that doesn't exist — the hook should not
	// push a half-populated Domain UPDATE.
	events.Emit(t.Context(), service.Event{
		Type:      service.EventDomainDnsChanged,
		AccountID: accountID,
		Domain:    &models.Domain{ID: uuid.New()},
	})
	wg.Wait()

	assert.Equal(t, int64(0), stub.calls.Load(),
		"unresolvable domain must not emit a zero-fields Domain UPDATE")
}

func TestAgentPushHooks_AccountCreated_IncludesInitialDnsRecords(t *testing.T) {
	// The zone DNSHooks creates in onAccountCreated lives in the DB by
	// the time AgentPushHooks.onAccountCreated runs (handler order in
	// router.go). The Tenant CREATE payload must carry those initial
	// NS / A records so the agent's Knot provisioner sees them on the
	// first sync pass.
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID := seedNode(t, db)
	accountID := seedAccountOnNode(t, nodeID)
	domainID := seedDomainForAccount(t, accountID, "fresh.example")
	seedZoneWithRecords(t, domainID, []models.DnsRecord{
		{Type: "NS", Name: "@", Content: "ns1.test.", TTL: 3600},
		{Type: "A", Name: "@", Content: "1.2.3.4", TTL: 3600},
		{Type: "A", Name: "www", Content: "1.2.3.4", TTL: 3600},
	})

	stub := &recordingProvisioning{}
	dialer := startRecordingStub(t, stub)

	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(dialer)

	hooks := service.NewAgentPushHooks(pusher, db, nil, quietLogger())
	var wg sync.WaitGroup
	hooks.WithSpawn(service.InlineSpawn(&wg))

	events := service.NewEventDispatcher()
	service.RegisterAgentPushHooks(events, hooks)

	events.Emit(t.Context(), service.Event{
		Type:      service.EventAccountCreated,
		AccountID: accountID,
		Account:   &models.Account{ID: accountID, Status: "active"},
		User:      &models.User{Username: "alice"},
		Domain: &models.Domain{
			ID: domainID, AccountID: accountID, Name: "fresh.example",
			DocumentRoot: "/home/alice/public_html",
		},
	})
	wg.Wait()

	reqs := stub.snapshotRequests()
	require.Len(t, reqs, 1)
	tc := reqs[0].Change.(*agentv1.ChangeRequest_Tenant)
	require.Len(t, tc.Tenant.Domains, 1)
	assert.Len(t, tc.Tenant.Domains[0].DnsRecords, 3,
		"initial NS + A @ + A www must travel with the Tenant CREATE")
}

// Pure conversion unit tests — no Postgres needed.
func TestDnsRecordsToProto_MXPriorityFoldedIntoData(t *testing.T) {
	t.Parallel()
	out := service.DnsRecordsToProto([]models.DnsRecord{
		{Type: "MX", Name: "@", Content: "mail.example.", TTL: 3600, Priority: 10},
		{Type: "A", Name: "www", Content: "1.2.3.4", TTL: 600, Priority: 0},
		{Type: "SRV", Name: "_sip._tcp", Content: "0 5 5060 sip.example.", TTL: 60, Priority: 5},
	})
	require.Len(t, out, 3)
	assert.Equal(t, "10 mail.example.", out[0].Data)
	assert.Equal(t, "1.2.3.4", out[1].Data, "non-priority records must not acquire a prefix")
	assert.Equal(t, "5 0 5 5060 sip.example.", out[2].Data,
		"SRV priority is folded the same way as MX")
	assert.Equal(t, uint32(3600), out[0].Ttl)
}

func TestDnsRecordsToProto_SRVPriorityZeroFolded(t *testing.T) {
	t.Parallel()
	out := service.DnsRecordsToProto([]models.DnsRecord{
		// Auto-discovery SRV: priority 0 is valid and mandatory in the
		// rdata. The panel stores priority in the column and "weight
		// port target" in content, so the conversion must prepend the
		// zero priority to produce a well-formed 4-field SRV rdata.
		{Type: "SRV", Name: "_imaps._tcp", Content: "1 993 mail.example.com.", TTL: 3600, Priority: 0},
		// "do-not-use" SRV: priority 0, weight 0, port 0, root target.
		{Type: "SRV", Name: "_imap._tcp", Content: "0 0 .", TTL: 3600, Priority: 0},
	})
	require.Len(t, out, 2)
	assert.Equal(t, "0 1 993 mail.example.com.", out[0].Data)
	assert.Equal(t, "0 0 0 .", out[1].Data)
}

func TestDnsRecordsToProto_SRVPriorityZeroCompleteDataNotDoublePrefixed(t *testing.T) {
	t.Parallel()
	out := service.DnsRecordsToProto([]models.DnsRecord{
		{Type: "SRV", Name: "_sip._tcp", Content: "0 5 5060 sip.example.", TTL: 60, Priority: 0},
	})
	require.Len(t, out, 1)
	assert.Equal(t, "0 5 5060 sip.example.", out[0].Data)
}

func TestAgentPushHooks_DatabaseCreated_FiresDatabaseCreate(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID := seedNode(t, db)
	accountID := seedAccountOnNode(t, nodeID)

	stub := &recordingProvisioning{}
	dialer := startRecordingStub(t, stub)

	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(dialer)
	pusher.WithOperationIDGenerator(func() string { return "hook-db-create" })

	hooks := service.NewAgentPushHooks(pusher, db, nil, quietLogger())
	var wg sync.WaitGroup
	hooks.WithSpawn(service.InlineSpawn(&wg))

	events := service.NewEventDispatcher()
	service.RegisterAgentPushHooks(events, hooks)

	events.Emit(t.Context(), service.Event{
		Type:             service.EventDatabaseCreated,
		AccountID:        accountID,
		Database:         storedDatabase(t, db, accountID, "app_db", "mariadb", "app_user"),
		DatabasePassword: "s3cret-transient",
	})
	wg.Wait()

	reqs := stub.snapshotRequests()
	require.Len(t, reqs, 1)
	got := reqs[0]
	assert.Equal(t, "hook-db-create", got.OperationId)
	assert.Equal(t, accountID.String(), got.TenantId)
	assert.Equal(t, agentv1.ChangeType_CREATE, got.Type)
	dc, ok := got.Change.(*agentv1.ChangeRequest_Database)
	require.True(t, ok, "expected Database oneof branch")
	assert.Equal(t, "app_db", dc.Database.Name)
	assert.Equal(t, "mariadb", dc.Database.Engine)
	assert.Equal(t, "app_user", dc.Database.Username)
	assert.Equal(t, "s3cret-transient", dc.Database.Password,
		"the transient password must travel on the CREATE push — the agent needs it to create the DB user")
}

// storedDatabase is a database the panel has a row for: a push sends the
// row, not the copy on the event.
func storedDatabase(t *testing.T, db *sql.DB, accountID uuid.UUID, name, engine, username string) *models.Database {
	t.Helper()
	d := &models.Database{AccountID: accountID, Name: name, Engine: engine, Username: username}
	require.NoError(t, repo.NewDatabaseRepo(db).Create(t.Context(), d))
	return d
}

func TestAgentPushHooks_DatabaseUpdated_FiresDatabaseUpdate(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID := seedNode(t, db)
	accountID := seedAccountOnNode(t, nodeID)

	stub := &recordingProvisioning{}
	dialer := startRecordingStub(t, stub)

	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(dialer)
	pusher.WithOperationIDGenerator(func() string { return "hook-db-update" })

	hooks := service.NewAgentPushHooks(pusher, db, nil, quietLogger())
	var wg sync.WaitGroup
	hooks.WithSpawn(service.InlineSpawn(&wg))

	events := service.NewEventDispatcher()
	service.RegisterAgentPushHooks(events, hooks)

	events.Emit(t.Context(), service.Event{
		Type:             service.EventDatabaseUpdated,
		AccountID:        accountID,
		Database:         storedDatabase(t, db, accountID, "app_db", "postgresql", "app_user"),
		DatabasePassword: "rotated-transient",
	})
	wg.Wait()

	reqs := stub.snapshotRequests()
	require.Len(t, reqs, 1)
	got := reqs[0]
	assert.Equal(t, "hook-db-update", got.OperationId)
	assert.Equal(t, accountID.String(), got.TenantId)
	assert.Equal(t, agentv1.ChangeType_UPDATE, got.Type)
	dc, ok := got.Change.(*agentv1.ChangeRequest_Database)
	require.True(t, ok, "expected Database oneof branch")
	assert.Equal(t, "app_db", dc.Database.Name)
	assert.Equal(t, "postgresql", dc.Database.Engine)
	assert.Equal(t, "app_user", dc.Database.Username)
	assert.Equal(t, "rotated-transient", dc.Database.Password,
		"the transient password must travel on the UPDATE push so the agent can rotate the DB user")
}

func TestAgentPushHooks_DatabaseDeleted_FiresDatabaseDelete(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID := seedNode(t, db)
	accountID := seedAccountOnNode(t, nodeID)

	stub := &recordingProvisioning{}
	dialer := startRecordingStub(t, stub)

	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(dialer)
	pusher.WithOperationIDGenerator(func() string { return "hook-db-delete" })

	hooks := service.NewAgentPushHooks(pusher, db, nil, quietLogger())
	var wg sync.WaitGroup
	hooks.WithSpawn(service.InlineSpawn(&wg))

	events := service.NewEventDispatcher()
	service.RegisterAgentPushHooks(events, hooks)

	events.Emit(t.Context(), service.Event{
		Type:      service.EventDatabaseDeleted,
		AccountID: accountID,
		Database: &models.Database{
			ID: uuid.New(), AccountID: accountID,
			Name: "to_delete", Engine: "postgresql",
		},
	})
	wg.Wait()

	reqs := stub.snapshotRequests()
	require.Len(t, reqs, 1)
	got := reqs[0]
	assert.Equal(t, agentv1.ChangeType_DELETE, got.Type)
	dc, ok := got.Change.(*agentv1.ChangeRequest_Database)
	require.True(t, ok)
	assert.Equal(t, "to_delete", dc.Database.Name,
		"delete only needs the identifier; engine/username do not travel")
	assert.Empty(t, dc.Database.Password,
		"delete must not carry a password — there's nothing to set on the agent side")
}

func TestAgentPushHooks_DatabaseCreated_NilPayloadIgnored(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID := seedNode(t, db)
	accountID := seedAccountOnNode(t, nodeID)

	stub := &recordingProvisioning{}
	dialer := startRecordingStub(t, stub)
	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(dialer)

	hooks := service.NewAgentPushHooks(pusher, db, nil, quietLogger())
	var wg sync.WaitGroup
	hooks.WithSpawn(service.InlineSpawn(&wg))

	events := service.NewEventDispatcher()
	service.RegisterAgentPushHooks(events, hooks)

	events.Emit(t.Context(), service.Event{
		Type: service.EventDatabaseCreated, AccountID: accountID, Database: nil,
	})
	wg.Wait()

	assert.Equal(t, int64(0), stub.calls.Load())
}

func TestAgentPushHooks_DatabaseUserUpdated_FiresDatabaseUserUpdate(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID := seedNode(t, db)
	accountID := seedAccountOnNode(t, nodeID)

	stub := &recordingProvisioning{}
	dialer := startRecordingStub(t, stub)

	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(dialer)
	pusher.WithOperationIDGenerator(func() string { return "hook-db-user-update" })

	hooks := service.NewAgentPushHooks(pusher, db, nil, quietLogger())
	var wg sync.WaitGroup
	hooks.WithSpawn(service.InlineSpawn(&wg))

	events := service.NewEventDispatcher()
	service.RegisterAgentPushHooks(events, hooks)

	appDB := storedDatabase(t, db, accountID, "app_db", "mariadb", "app_user")
	reader := &models.DatabaseUser{AccountID: accountID, Engine: "mariadb", Username: "app_reader"}
	users := repo.NewDatabaseUserRepo(db)
	require.NoError(t, users.Create(t.Context(), reader))
	require.NoError(t, users.SetGrants(t.Context(), reader.ID, []models.DatabaseGrant{{
		DatabaseID: appDB.ID,
		Privileges: []string{"SELECT", "UPDATE"},
	}}))
	events.Emit(t.Context(), service.Event{
		Type:                 service.EventDatabaseUserUpdated,
		AccountID:            accountID,
		DatabaseUser:         reader,
		DatabaseUserPassword: "rotated-user-secret",
	})
	wg.Wait()

	reqs := stub.snapshotRequests()
	require.Len(t, reqs, 1)
	got := reqs[0]
	assert.Equal(t, "hook-db-user-update", got.OperationId)
	assert.Equal(t, accountID.String(), got.TenantId)
	assert.Equal(t, agentv1.ChangeType_UPDATE, got.Type)
	du, ok := got.Change.(*agentv1.ChangeRequest_DatabaseUser)
	require.True(t, ok, "expected DatabaseUser oneof branch")
	assert.Equal(t, "app_reader", du.DatabaseUser.Username)
	assert.Equal(t, "mariadb", du.DatabaseUser.Engine)
	assert.Equal(t, "rotated-user-secret", du.DatabaseUser.Password,
		"transient password rotation must be forwarded without panel persistence")
	require.Len(t, du.DatabaseUser.Grants, 1)
	assert.Equal(t, "app_db", du.DatabaseUser.Grants[0].DatabaseName)
	assert.Equal(t, []string{"SELECT", "UPDATE"}, du.DatabaseUser.Grants[0].Privileges)
}

func TestAgentPushHooks_DatabaseUserDeleted_FiresIdentifierOnlyDelete(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID := seedNode(t, db)
	accountID := seedAccountOnNode(t, nodeID)

	stub := &recordingProvisioning{}
	dialer := startRecordingStub(t, stub)

	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(dialer)
	pusher.WithOperationIDGenerator(func() string { return "hook-db-user-delete" })

	hooks := service.NewAgentPushHooks(pusher, db, nil, quietLogger())
	var wg sync.WaitGroup
	hooks.WithSpawn(service.InlineSpawn(&wg))

	events := service.NewEventDispatcher()
	service.RegisterAgentPushHooks(events, hooks)

	events.Emit(t.Context(), service.Event{
		Type:      service.EventDatabaseUserDeleted,
		AccountID: accountID,
		DatabaseUser: &models.DatabaseUser{
			ID: uuid.New(), AccountID: accountID, Engine: "postgresql", Username: "obsolete_user",
			Grants: []models.DatabaseGrant{{DatabaseName: "should_not_travel", Privileges: []string{"ALL"}}},
		},
		DatabaseUserPassword: "should-not-travel",
	})
	wg.Wait()

	reqs := stub.snapshotRequests()
	require.Len(t, reqs, 1)
	got := reqs[0]
	assert.Equal(t, agentv1.ChangeType_DELETE, got.Type)
	du, ok := got.Change.(*agentv1.ChangeRequest_DatabaseUser)
	require.True(t, ok, "expected DatabaseUser oneof branch")
	assert.Equal(t, "obsolete_user", du.DatabaseUser.Username)
	assert.Equal(t, "postgresql", du.DatabaseUser.Engine)
	assert.Empty(t, du.DatabaseUser.Password)
	assert.Empty(t, du.DatabaseUser.Grants)
}

// rejectingProvisioning models an agent that accepts the RPC but
// rejects the change with Success=false. The original "tenant not
// found" silent failure that wasted hours of debugging looked exactly
// like this on the wire — RPC succeeded, but the agent reported a
// business-level no-op.
type rejectingProvisioning struct {
	agentv1.UnimplementedProvisioningServiceServer
	message string
	calls   atomic.Int64
}

func (s *rejectingProvisioning) ApplyChange(_ context.Context, _ *agentv1.ChangeRequest) (*agentv1.ChangeResult, error) {
	s.calls.Add(1)
	return &agentv1.ChangeResult{Success: false, Message: s.message}, nil
}

func TestAgentPushHooks_LogsAgentRejection(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID := seedNode(t, db)
	accountID := seedAccountOnNode(t, nodeID)

	stub := &rejectingProvisioning{message: "tenant not found"}
	dialer := startRecordingStub(t, stub)

	// Capture the hook's log output so the assertion proves the
	// rejection actually surfaced — without this, the discard logger
	// would let a regression silently pass.
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelWarn}))

	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(dialer)

	hooks := service.NewAgentPushHooks(pusher, db, nil, logger)
	var wg sync.WaitGroup
	hooks.WithSpawn(service.InlineSpawn(&wg))

	events := service.NewEventDispatcher()
	service.RegisterAgentPushHooks(events, hooks)

	domainID := seedDomainForAccount(t, accountID, "rejected.example.com")
	require.NoError(t, repo.NewDomainRepo(db).Delete(t.Context(), domainID))
	events.Emit(t.Context(), service.Event{
		Type:      service.EventDomainDeleted,
		AccountID: accountID,
		Domain:    &models.Domain{ID: domainID},
	})
	wg.Wait()

	require.Equal(t, int64(1), stub.calls.Load(), "the agent must still see the call — only the result is rejected")
	logged := logBuf.String()
	assert.Contains(t, logged, "agent push rejected",
		"a Success=false response must surface as a 'rejected' warn log, not be silently swallowed")
	assert.Contains(t, logged, "tenant not found",
		"the agent's rejection message must appear in the warn log so operators can diagnose without re-running")
}

func TestAgentPushHooks_DomainUpdateCarriesSiteRules(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID := seedNode(t, db)
	accountID := seedAccountOnNode(t, nodeID)
	domainID := seedDomainForAccount(t, accountID, "rules.example")
	rules := repo.NewDomainSiteRuleRepo(db)
	for _, rule := range []models.DomainSiteRule{
		{Kind: models.SiteRuleHeader, Path: "/*", Name: "X-Frame-Options", Value: "DENY"},
		{Kind: models.SiteRuleDeny, Path: "/private/*"},
		{Kind: models.SiteRuleHeader, Path: "/media/*", Name: "X-A", Value: "1"},
		{Kind: models.SiteRuleHeader, Path: "/*", Name: "X-B", Value: "2"},
		{Kind: models.SiteRuleFrontController, Path: "/blog", Value: "/blog/index.php"},
	} {
		rule.AccountID, rule.DomainID = accountID, domainID
		require.NoError(t, rules.Create(t.Context(), &rule))
	}
	require.NoError(t, rules.SetSetting(t.Context(), accountID, domainID, models.SiteRuleAssetCache, "on"))
	require.NoError(t, rules.SetSetting(t.Context(), accountID, domainID, models.SiteRuleCanonicalName, models.CanonicalWWW))

	stub := &recordingProvisioning{}
	dialer := startRecordingStub(t, stub)
	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(dialer)
	hooks := service.NewAgentPushHooks(pusher, db, nil, quietLogger())
	var wg sync.WaitGroup
	hooks.WithSpawn(service.InlineSpawn(&wg))
	events := service.NewEventDispatcher()
	service.RegisterAgentPushHooks(events, hooks)

	events.Emit(t.Context(), service.Event{Type: service.EventDomainUpdated, AccountID: accountID, Domain: &models.Domain{
		ID: domainID, AccountID: accountID, Name: "rules.example", DocumentRoot: "/srv/home",
		Type: models.DomainTypeAddon, Status: models.DomainStatusActive,
	}})
	wg.Wait()
	reqs := stub.snapshotRequests()
	require.Len(t, reqs, 1)
	got := reqs[0].Change.(*agentv1.ChangeRequest_Domain).Domain
	assert.Equal(t, "www.rules.example", got.CanonicalName)
	assert.Equal(t, []string{"www.rules.example"}, got.Aliases)
	sr := got.SiteRules
	require.NotNil(t, sr)
	assert.True(t, sr.AssetCache)
	assert.Equal(t, []string{"/private/*"}, sr.DenyPaths)
	require.Len(t, sr.FrontControllers, 1)
	assert.Equal(t, "/blog/index.php", sr.FrontControllers[0].Script)
	require.Len(t, sr.Headers, 2)
	assert.Equal(t, "/*", sr.Headers[0].Path)
	require.Len(t, sr.Headers[0].Values, 2)
	assert.Equal(t, "X-B", sr.Headers[0].Values[1].Name)
	assert.Equal(t, "/media/*", sr.Headers[1].Path)
}
