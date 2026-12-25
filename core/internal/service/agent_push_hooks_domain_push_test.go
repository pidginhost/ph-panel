package service_test

import (
	"database/sql"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"

	"github.com/pidginhost/ph-panel/core/internal/crypto"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// closedDB returns a pool whose every query fails the way a dropped
// connection would.
func closedDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("postgres", "")
	require.NoError(t, err)
	require.NoError(t, db.Close())
	return db
}

// emitSynchronously sends each event through its own synchronous push
// context and returns the per-event push results.
func emitSynchronously(t *testing.T, hooks *service.AgentPushHooks, events []service.Event) []error {
	t.Helper()
	dispatcher := service.NewEventDispatcher()
	service.RegisterAgentPushHooks(dispatcher, hooks)
	errs := make([]error, 0, len(events))
	for _, e := range events {
		ctx, result := service.SynchronousAgentPushes(t.Context())
		dispatcher.Emit(ctx, e)
		errs = append(errs, result())
	}
	return errs
}

// The agent replaces a stored Domain wholesale on UPDATE and Knot reads an
// empty record set as "clear the zone". A Domain built from a failed read
// would wipe live records, basic-auth directories or deny rules, so any
// load failure must drop the push and report it instead.
func TestAgentPushHooks_DomainLoadFailureSkipsPush(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck
	closed := closedDB(t)

	nodeID := seedNode(t, db)
	accountID := seedAccountOnNode(t, nodeID)
	domainID := seedDomainForAccount(t, accountID, "load-failure.example")
	seedZoneWithRecords(t, domainID, []models.DnsRecord{
		{Type: "A", Name: "@", Content: "192.0.2.10", TTL: 3600},
	})

	domain := &models.Domain{
		ID:           domainID,
		AccountID:    accountID,
		Name:         "load-failure.example",
		DocumentRoot: "/srv/home",
		Type:         models.DomainTypeAddon,
		Status:       models.DomainStatusActive,
	}
	domainEvents := func(d *models.Domain) []service.Event {
		return []service.Event{
			{Type: service.EventDomainCreated, AccountID: accountID, Domain: d},
			{Type: service.EventDomainUpdated, AccountID: accountID, Domain: d},
			{Type: service.EventDomainSSLChanged, AccountID: accountID, Domain: d},
			{Type: service.EventDomainMailPolicyChanged, AccountID: accountID, Domain: d},
			{Type: service.EventDomainDnsChanged, AccountID: accountID, Domain: &models.Domain{ID: domainID}},
			{
				Type:      service.EventAccountCreated,
				AccountID: accountID,
				Account:   &models.Account{ID: accountID, Status: models.StatusActive},
				User:      &models.User{Username: "alice"},
				Domain:    d,
			},
		}
	}
	newHooks := func(t *testing.T, stub *recordingProvisioning, keyring *crypto.Keyring) *service.AgentPushHooks {
		pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
		pusher.WithDialer(startRecordingStub(t, stub))
		return service.NewAgentPushHooks(pusher, db, keyring, quietLogger())
	}

	t.Run("control", func(t *testing.T) {
		stub := &recordingProvisioning{}
		events := domainEvents(domain)
		for i, err := range emitSynchronously(t, newHooks(t, stub, nil), events) {
			require.NoError(t, err, events[i].Type)
		}
		require.Len(t, stub.snapshotRequests(), len(events), "every event pushes when all loads succeed")
	})

	for _, broken := range []string{
		"dns zones", "dns records", "redirects", "protected directories",
		"error pages", "hotlink protection", "ip rules", "directory index rules",
	} {
		t.Run(broken, func(t *testing.T) {
			stub := &recordingProvisioning{}
			hooks := newHooks(t, stub, nil)
			hooks.UseReaderDB(broken, closed)
			events := domainEvents(domain)
			for i, err := range emitSynchronously(t, hooks, events) {
				require.ErrorIs(t, err, service.ErrAgentPush, "%s: the load failure must be reported", events[i].Type)
			}
			require.Empty(t, stub.snapshotRequests(), "a failed load must not push a partial Domain")
		})
	}

	t.Run("domain without owner", func(t *testing.T) {
		// Protected directories are listed per owner, so an ownerless
		// domain would read as having none.
		stub := &recordingProvisioning{}
		ownerless := *domain
		ownerless.AccountID = uuid.Nil
		var events []service.Event
		for _, e := range domainEvents(&ownerless) {
			// Domain events re-read the domain row, which has its owner.
			if e.Type == service.EventAccountCreated {
				events = append(events, e)
			}
		}
		for i, err := range emitSynchronously(t, newHooks(t, stub, nil), events) {
			require.ErrorIs(t, err, service.ErrAgentPush, "%s: the missing owner must be reported", events[i].Type)
		}
		require.Empty(t, stub.snapshotRequests(), "an ownerless domain must not push without its protected directories")
	})

	t.Run("custom ssl", func(t *testing.T) {
		keyring, err := crypto.NewKeyring(schedulerTestEncryptionKey, "")
		require.NoError(t, err)
		stub := &recordingProvisioning{}
		hooks := newHooks(t, stub, keyring)
		hooks.UseReaderDB("domains", closed)

		custom := *domain
		custom.SSLMode = "custom"
		events := domainEvents(&custom)
		for i, err := range emitSynchronously(t, hooks, events) {
			require.ErrorIs(t, err, service.ErrAgentPush, "%s: the load failure must be reported", events[i].Type)
		}
		require.Empty(t, stub.snapshotRequests(), "a failed custom SSL read must not push an ACME fallback")
	})
}

// A Tenant CREATE without limits leaves a new tenant unlimited, so a plan
// that cannot be read must drop the push instead.
func TestAgentPushHooks_AccountCreatedPlanLoadFailureSkipsPush(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID := seedNode(t, db)
	accountID := seedAccountOnNode(t, nodeID)
	planID := seedPlan(t, 512, 50, 0, 64, 1024)
	missingPlanID := uuid.New()

	for _, tc := range []struct {
		name   string
		planID uuid.UUID
		broken string
	}{
		{name: "plan read fails", planID: planID, broken: "plans"},
		{name: "plan missing", planID: missingPlanID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stub := &recordingProvisioning{}
			pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
			pusher.WithDialer(startRecordingStub(t, stub))
			hooks := service.NewAgentPushHooks(pusher, db, nil, quietLogger())
			if tc.broken != "" {
				hooks.UseReaderDB(tc.broken, closedDB(t))
			}
			errs := emitSynchronously(t, hooks, []service.Event{{
				Type:      service.EventAccountCreated,
				AccountID: accountID,
				Account:   &models.Account{ID: accountID, Status: models.StatusActive, PlanID: &tc.planID},
				User:      &models.User{Username: "alice"},
			}})
			require.ErrorIs(t, errs[0], service.ErrAgentPush, "the plan failure must be reported")
			require.Empty(t, stub.snapshotRequests(), "a tenant must not be created without its limits")
		})
	}
}

// The agent replaces a stored Domain on every push, so a push without the
// custom certificate swaps a working custom cert for ACME. Every full
// Domain push must carry the SSL config.
func TestAgentPushHooks_EveryDomainPushCarriesCustomSSL(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	keyring, err := crypto.NewKeyring(schedulerTestEncryptionKey, "")
	require.NoError(t, err)
	certEnc, err := keyring.Encrypt([]byte("cert-pem"))
	require.NoError(t, err)
	keyEnc, err := keyring.Encrypt([]byte("key-pem"))
	require.NoError(t, err)

	nodeID := seedNode(t, db)
	accountID := seedAccountOnNode(t, nodeID)
	domainID := seedDomainForAccount(t, accountID, "custom-ssl.example.com")
	_, err = db.Exec(`UPDATE domains SET ssl_enabled=true, ssl_mode='custom',
		custom_cert_encrypted=$2, custom_key_encrypted=$3 WHERE id=$1`, domainID, certEnc, keyEnc)
	require.NoError(t, err)

	domain := &models.Domain{
		ID:           domainID,
		AccountID:    accountID,
		Name:         "custom-ssl.example.com",
		DocumentRoot: "/srv/home",
		Type:         models.DomainTypeAddon,
		Status:       models.DomainStatusActive,
		SSLEnabled:   true,
		SSLMode:      "custom",
	}
	events := []service.Event{
		{Type: service.EventDomainCreated, AccountID: accountID, Domain: domain},
		{Type: service.EventDomainUpdated, AccountID: accountID, Domain: domain},
		{Type: service.EventDomainSSLChanged, AccountID: accountID, Domain: domain},
		{Type: service.EventDomainMailPolicyChanged, AccountID: accountID, Domain: domain},
		{Type: service.EventDomainDnsChanged, AccountID: accountID, Domain: &models.Domain{ID: domainID}},
		{
			Type:      service.EventAccountCreated,
			AccountID: accountID,
			Account:   &models.Account{ID: accountID, Status: models.StatusActive},
			User:      &models.User{Username: "alice"},
			Domain:    domain,
		},
	}

	stub := &recordingProvisioning{}
	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(startRecordingStub(t, stub))
	hooks := service.NewAgentPushHooks(pusher, db, keyring, quietLogger())
	for i, err := range emitSynchronously(t, hooks, events) {
		require.NoError(t, err, events[i].Type)
	}

	reqs := stub.snapshotRequests()
	require.Len(t, reqs, len(events))
	for i, req := range reqs {
		var pushed *agentv1.Domain
		switch c := req.Change.(type) {
		case *agentv1.ChangeRequest_Domain:
			pushed = c.Domain
		case *agentv1.ChangeRequest_Tenant:
			require.Len(t, c.Tenant.Domains, 1, events[i].Type)
			pushed = c.Tenant.Domains[0]
		default:
			t.Fatalf("%s: unexpected change %T", events[i].Type, req.Change)
		}
		require.NotNil(t, pushed.Ssl, "%s: the push must carry the SSL config", events[i].Type)
		require.Equal(t, []byte("cert-pem"), pushed.Ssl.CustomCert, events[i].Type)
		require.Equal(t, []byte("key-pem"), pushed.Ssl.CustomKey, events[i].Type)
	}

	for _, tc := range []struct {
		name      string
		keyring   *crypto.Keyring
		cert, key []byte
	}{
		{name: "unconfigured keyring", cert: certEnc, key: keyEnc},
		{name: "missing certificate", keyring: keyring, key: keyEnc},
		{name: "missing private key", keyring: keyring, cert: certEnc},
		{name: "unreadable certificate", keyring: keyring, cert: []byte("invalid"), key: keyEnc},
		{name: "unreadable private key", keyring: keyring, cert: certEnc, key: []byte("invalid")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := db.Exec(`UPDATE domains SET custom_cert_encrypted=$2, custom_key_encrypted=$3 WHERE id=$1`, domainID, tc.cert, tc.key)
			require.NoError(t, err)
			before := len(stub.snapshotRequests())
			hooks := service.NewAgentPushHooks(pusher, db, tc.keyring, quietLogger())
			for i, err := range emitSynchronously(t, hooks, events) {
				require.ErrorIs(t, err, service.ErrAgentPush, events[i].Type)
			}
			require.Len(t, stub.snapshotRequests(), before, "unavailable custom SSL must not replace the live certificate with ACME")
			req, err := hooks.TenantCreateRequest(t.Context(), accountID, events[5].Account, "alice", domain)
			require.Error(t, err, "installers must receive the failure without a synchronous push context")
			require.Nil(t, req)
		})
	}
}

// Every Tenant CREATE (account create, app and WordPress installs) comes
// from TenantCreateRequest, so none can drop limits or domain state.
func TestAgentPushHooks_TenantCreateRequest(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID := seedNode(t, db)
	accountID := seedAccountOnNode(t, nodeID)
	planID := seedPlan(t, 512, 50, 0, 64, 1024)
	domainID := seedDomainForAccount(t, accountID, "tenant-create.example")
	_, err := db.Exec(`UPDATE domains SET mail_routing='remote', mta_sts_mode='enforce',
		php_version='8.3', waf_mode='detect' WHERE id=$1`, domainID)
	require.NoError(t, err)
	seedZoneWithRecords(t, domainID, []models.DnsRecord{
		{Type: "A", Name: "@", Content: "192.0.2.20", TTL: 3600},
	})
	domain, err := repo.NewDomainRepo(db).FindByID(t.Context(), domainID)
	require.NoError(t, err)
	require.NotNil(t, domain)

	account := func(plan uuid.UUID) *models.Account {
		return &models.Account{
			ID:              accountID,
			Status:          models.StatusActive,
			RuntimeName:     "php",
			RuntimeVersion:  "8.4",
			PlanID:          &plan,
			PHPIniOverrides: map[string]string{"memory_limit": "256M"},
			// A non-default mode, so the account has a policy to push.
			SpamFilterMode: models.SpamFilterModeStrict,
		}
	}

	t.Run("full state", func(t *testing.T) {
		hooks := service.NewAgentPushHooks(nil, db, nil, quietLogger())
		req, err := hooks.TenantCreateRequest(t.Context(), accountID, account(planID), "alice", domain)
		require.NoError(t, err)
		require.Equal(t, accountID.String(), req.TenantId)
		require.Equal(t, agentv1.ChangeType_CREATE, req.Type)
		tenant := req.Change.(*agentv1.ChangeRequest_Tenant).Tenant
		require.Equal(t, "alice", tenant.Username)
		require.NotNil(t, tenant.Limits, "the plan's limits must travel with the CREATE")
		require.Equal(t, uint64(512)*1024*1024, tenant.Limits.MemoryMaxBytes)
		require.Equal(t, "256M", tenant.Runtime.Settings["memory_limit"])
		require.NotNil(t, tenant.SpamPolicy)
		require.Equal(t, agentv1.MailSpamFilterMode_MAIL_SPAM_FILTER_MODE_STRICT, tenant.SpamPolicy.Mode)
		require.Len(t, tenant.Domains, 1)
		d := tenant.Domains[0]
		require.Equal(t, agentv1.MailRouting_MAIL_ROUTING_REMOTE, d.MailRouting)
		require.Equal(t, models.MTASTSModeEnforce, d.MtaStsMode)
		require.Equal(t, "8.3", d.PhpVersion)
		require.Equal(t, models.WAFModeDetect, d.WafMode)
		require.Len(t, d.DnsRecords, 1, "the initial domain carries its zone")
		require.NotNil(t, d.Ssl)
	})

	t.Run("no plan", func(t *testing.T) {
		hooks := service.NewAgentPushHooks(nil, db, nil, quietLogger())
		acct := account(planID)
		acct.PlanID = nil
		req, err := hooks.TenantCreateRequest(t.Context(), accountID, acct, "alice", domain)
		require.NoError(t, err)
		require.Nil(t, req.Change.(*agentv1.ChangeRequest_Tenant).Tenant.Limits,
			"an account without a plan gets the agent's defaults")
	})

	for _, tc := range []struct {
		name   string
		planID uuid.UUID
		broken string
	}{
		{name: "plan read fails", planID: planID, broken: "plans"},
		{name: "plan missing", planID: uuid.New()},
		{name: "domain read fails", planID: planID, broken: "dns records"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hooks := service.NewAgentPushHooks(nil, db, nil, quietLogger())
			if tc.broken != "" {
				hooks.UseReaderDB(tc.broken, closedDB(t))
			}
			req, err := hooks.TenantCreateRequest(t.Context(), accountID, account(tc.planID), "alice", domain)
			require.Error(t, err)
			require.Nil(t, req, "no request may be built from a failed read")
		})
	}
}

// The node refuses the whole account's web configuration over one stored
// folder it cannot serve. A folder it never protected stays out of the push;
// a sign-in message it refuses must not cost the folder its password.
func TestAgentPushHooks_StoredProtectedDirectoryNodeRefuses(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck
	accountID := seedAccountOnNode(t, seedNode(t, db))
	domainID := seedDomainForAccount(t, accountID, "stored-folders.example")
	dirs := repo.NewProtectedDirectoryRepo(db)
	for path, realm := range map[string]string{"/my files": "Staff", "/private": "off", "/paid": "Pay $5", "/good": "Staff", "/a%20b": "Staff"} {
		require.NoError(t, dirs.Create(t.Context(), &models.ProtectedDirectory{AccountID: accountID, DomainID: domainID, Path: path, Realm: realm},
			[]models.ProtectedDirectoryUser{{Username: "ana", PasswordHash: "hash"}}))
	}
	domain, err := repo.NewDomainRepo(db).FindByID(t.Context(), domainID)
	require.NoError(t, err)

	stub := &recordingProvisioning{}
	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(startRecordingStub(t, stub))
	hooks := service.NewAgentPushHooks(pusher, db, nil, quietLogger())
	errs := emitSynchronously(t, hooks, []service.Event{{Type: service.EventDomainUpdated, AccountID: accountID, Domain: domain}})
	require.NoError(t, errs[0])

	got := map[string]string{}
	for _, d := range stub.snapshotRequests()[0].GetDomain().GetProtectedDirectories() {
		require.Len(t, d.GetUsers(), 1)
		got[d.GetPath()] = d.GetRealm()
	}
	require.Equal(t, map[string]string{"/good": "Staff", "/a%20b": "Staff", "/private": "Protected Area", "/paid": "Protected Area"}, got)
}
