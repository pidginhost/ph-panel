package admin

import (
	"context"
	"database/sql"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/api/cpanelmig"
	"github.com/pidginhost/ph-panel/core/internal/bootstrap"
	"github.com/pidginhost/ph-panel/core/internal/ca"
	"github.com/pidginhost/ph-panel/core/internal/config"
	"github.com/pidginhost/ph-panel/core/internal/crypto"
	"github.com/pidginhost/ph-panel/core/internal/provider"
	"github.com/pidginhost/ph-panel/core/internal/redis_store"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
	"github.com/pidginhost/ph-panel/core/internal/staticsite"
	"github.com/pidginhost/ph-panel/pkg/agentclient"
)

// appPusher is the minimal interface the app-catalog fan-out needs.
// Task 5's AppCatalogPushService will satisfy it; until then the
// field stays nil and pushAppsAsync / PushApps short-circuit.
type appPusher interface {
	PushAll(ctx context.Context) (int, []error)
}

// Handler aggregates all admin route handlers.
type Handler struct {
	agentBinaryPath string
	db              *sql.DB
	plans           *repo.PlanRepo
	users           *repo.UserRepo
	accounts        *repo.AccountRepo
	auditLogs       *repo.AuditLogRepo
	nodes           *repo.NodeRepo
	nodeServices    *repo.NodeServiceRepo
	nodeHealth      *repo.NodeHealthRepo
	dnsIdentities   *repo.NodeDNSIdentityRepo
	nodeEvents      *repo.NodeEventRepo
	resourceRefs    *repo.ResourceRefRepo
	nodeMetrics     *repo.NodeMetricRepo
	dbClusters      *repo.DbClusterRepo
	whitelabel      *repo.WhitelabelRepo
	wlSettings      *service.WhitelabelSettingsService
	domains         *repo.DomainRepo
	subdomains      *repo.SubdomainRepo
	databases       *repo.DatabaseRepo
	forwarders      *repo.EmailForwarderRepo
	dnsZones        *repo.DnsZoneRepo
	dnsRecords      *repo.DnsRecordRepo
	zoneCreator     *service.ZoneCreator
	emails          *repo.EmailAccountRepo
	connLogRepo     *repo.ConnectionLogRepo
	alerts          *repo.AlertRepo
	alertChannels   *repo.AlertChannelRepo
	alertDeliveries *repo.AlertDeliveryRepo
	csm             *repo.CSMRepo
	providers       *repo.ProviderRepo
	accountSvc      *service.AccountService
	domainNames     *service.DomainNamePolicy
	limits          *service.LimitChecker
	nodePush        *service.NodePushService
	applyPusher     *service.ApplyChangePusher
	// nodeHostAddresses replaces the agent lookup of a node's interface
	// addresses in tests.
	hostAddrs       func(context.Context, uuid.UUID) ([]string, error)
	tokenSvc        *bootstrap.TokenService // optional; nil when CA not configured
	bootstrapper    *bootstrap.Bootstrapper // optional; nil when CA not configured
	installWait     *bootstrap.Waiter       // optional; nil when CA not configured
	provReg         *provider.Registry
	provisioner     *service.NodeProvisioner // optional; nil when CA / providers not configured
	mirrorApt       *service.MirrorService   // optional; nil if mirror polling disabled
	mirrorRPM       *service.MirrorService   // optional; AlmaLinux 10
	settings        *repo.SystemSettingsRepo
	fleetNS         *service.FleetNameserverService
	clusterCapacity *service.ClusterSnapshotBuilder
	clusterGuard    *service.DNSClusterGuard
	nsApply         *service.NSApplyService
	nsStage         *service.NSStageService
	dnsHealth       *service.DNSClusterHealthService
	nsLookup        nameserverLookup
	caa             *service.CAAService
	runtimes        *repo.RuntimeRepo
	reports         *repo.OperationalReportRepo
	runtimePush     *service.RuntimePushService
	appCatalog      *repo.AppCatalogRepo
	appPush         appPusher                // nil until Task 5 wires AppCatalogPushService
	backupConfigs   *repo.BackupConfigRepo   // optional; nil disables backup admin endpoints
	backups         *repo.BackupRepo         // optional; nil disables backup admin endpoints
	backupSvc       *service.BackupService   // optional; nil disables restore/forget endpoints
	backupSched     *service.BackupScheduler // optional; nil disables run-now endpoint
	restoreSvc      *service.RestoreService  // optional; nil disables granular restore endpoints
	jobs            *service.BackgroundJobs  // optional; nil disables full restores and account migrations
	webhooks        *repo.WebhookEndpointRepo
	deliveries      *repo.WebhookDeliveryRepo
	audit           *service.AuditLogger
	events          *service.EventDispatcher
	config          *config.Config
	staticSites     *staticsite.Service
	encKeyring      *crypto.Keyring
	agentDialTLS    *agentclient.NodeTLS
	redis           *redis_store.Store // optional; nil disables impersonation handoff
	// cpanelMigrations serves the owner half of the cPanel import API.
	cpanelMigrations *cpanelmig.Handler
	// caaReconcile wakes the publication worker after an issuer
	// change; tests replace it so the shared database's zones stay put.
	caaReconcile func()
	// dnsClusterContributors add later DNS cluster sections to a node's
	// DNS cluster status; empty until those stores exist.
	dnsClusterContributors []dnsClusterStatusContributor
}

// WithRedis attaches the Redis store so the owner impersonation
// endpoint can mint a one-time cross-origin handoff code. Nil leaves
// impersonation disabled (the endpoint returns 503).
func (h *Handler) WithRedis(r *redis_store.Store) *Handler {
	h.redis = r
	return h
}

// backgroundCtx returns a fresh context for fire-and-forget pushes
// kicked off after a successful HTTP response. The request context
// is already cancelled by the time the goroutine runs, so we
// detach. context.Background is enough today; if the panel ever
// adds shutdown coordination it should pass a cancellable parent.
func (h *Handler) backgroundCtx() context.Context {
	return context.Background()
}

// WithJobs attaches the runner for work that outlives its request: full
// restores and account migrations. main.go owns it so shutdown can wait for
// the jobs.
func (h *Handler) WithJobs(jobs *service.BackgroundJobs) *Handler {
	h.jobs = jobs
	return h
}

// WithMirrors attaches the apt + rpm MirrorService instances so the
// admin /updates endpoints can return available agent versions
// per channel. Either may be nil — a panel managing only Debian
// hosts has no rpm mirror service, and vice versa.
func (h *Handler) WithMirrors(apt, rpm *service.MirrorService) *Handler {
	h.mirrorApt = apt
	h.mirrorRPM = rpm
	return h
}

// WithBackups wires the backup-related repos + service +
// scheduler into the admin handler. main.go owns the lifecycle of
// the scheduler goroutine; the handler reuses the same service
// instance so admin "run now" + "restore" + "forget" calls share
// dial pools, audit traces, and any future once-per-day catalog
// guards.
func (h *Handler) WithBackups(
	configs *repo.BackupConfigRepo,
	catalog *repo.BackupRepo,
	svc *service.BackupService,
	sched *service.BackupScheduler,
) *Handler {
	h.backupConfigs = configs
	h.backups = catalog
	h.backupSvc = svc
	h.backupSched = sched
	return h
}

// NewHandler creates a new admin handler with all required repos.
// caMgr is optional — when nil, admin endpoints that require the CA
// (bootstrap / PKI) return 503 "ca_not_configured" rather than
// silently 404ing, so operators see a clear signal about the
// deployment mode instead of a confusing missing-route error. When
// non-nil, caMgr also provides the mTLS client config used for
// outbound dials to bootstrapped agents (orphan delete, etc.).
//
// provReg is the provider registry from cmd/phpanel/main.go. nil
// disables the auto-provision endpoints — useful for tests or
// minimum-deploy operators that haven't enabled cloud providers.
func NewHandler(db *sql.DB, cfg *config.Config, audit *service.AuditLogger, events *service.EventDispatcher, caMgr *ca.Manager, provReg *provider.Registry) *Handler {
	var agentDialTLS *agentclient.NodeTLS
	if caMgr != nil {
		nodeTLS, err := caMgr.AgentNodeTLS(context.Background(), ca.SplitSANs(cfg.GRPCServerAddrs))
		if err != nil {
			panic("admin: build agent client TLS config: " + err.Error())
		}
		agentDialTLS = nodeTLS
	}
	// Built once here; cfg.Validate already rejected an invalid pair at
	// boot, so an error would be a programming fault, not operator input.
	encKeyring, err := cfg.EncryptionKeyring()
	if err != nil {
		panic("admin: build encryption keyring: " + err.Error())
	}
	h := &Handler{
		db:              db,
		limits:          service.NewLimitChecker(db),
		plans:           repo.NewPlanRepo(db),
		users:           repo.NewUserRepo(db),
		accounts:        repo.NewAccountRepo(db),
		auditLogs:       repo.NewAuditLogRepo(db),
		nodes:           repo.NewNodeRepo(db),
		nodeServices:    repo.NewNodeServiceRepo(db),
		nodeHealth:      repo.NewNodeHealthRepo(db),
		dnsIdentities:   repo.NewNodeDNSIdentityRepo(db).WithReconcileTrigger(repo.MarkDNSClusterPinChanged),
		nodeEvents:      repo.NewNodeEventRepo(db),
		resourceRefs:    repo.NewResourceRefRepo(db),
		nodeMetrics:     repo.NewNodeMetricRepo(db),
		dbClusters:      repo.NewDbClusterRepo(db),
		whitelabel:      repo.NewWhitelabelRepo(db),
		wlSettings:      service.NewWhitelabelSettingsService(db, cfg.PanelHostnames()),
		domains:         repo.NewDomainRepo(db),
		subdomains:      repo.NewSubdomainRepo(db),
		databases:       repo.NewDatabaseRepo(db),
		forwarders:      repo.NewEmailForwarderRepo(db),
		dnsZones:        repo.NewDnsZoneRepo(db),
		dnsRecords:      repo.NewDnsRecordRepo(db),
		zoneCreator:     service.NewZoneCreator(db),
		emails:          repo.NewEmailAccountRepo(db),
		connLogRepo:     repo.NewConnectionLogRepo(db),
		alerts:          repo.NewAlertRepo(db),
		alertChannels:   repo.NewAlertChannelRepo(db, encKeyring),
		alertDeliveries: repo.NewAlertDeliveryRepo(db),
		csm:             repo.NewCSMRepo(db, encKeyring),
		providers:       repo.NewProviderRepo(db),
		accountSvc:      service.NewAccountService(db, service.NewNodeProvisionService(db), events),
		domainNames:     service.NewDomainNamePolicy(db, cfg.PanelHostnames()),
		applyPusher:     service.NewApplyChangePusher(db, nil, agentDialTLS),
		provReg:         provReg,
		settings:        repo.NewSystemSettingsRepo(db),
		nsLookup:        defaultNameserverLookup,
		runtimes:        repo.NewRuntimeRepo(db),
		reports:         repo.NewOperationalReportRepo(db),
		appCatalog:      repo.NewAppCatalogRepo(db),
		webhooks:        repo.NewWebhookEndpointRepo(db, encKeyring),
		deliveries:      repo.NewWebhookDeliveryRepo(db),
		audit:           audit,
		events:          events,
		config:          cfg,
		encKeyring:      encKeyring,
		agentDialTLS:    agentDialTLS,
	}
	h.fleetNS = service.NewFleetNameserverService(h.settings, h.nodes, nil).WithEvents(events).WithCapacityCheck(db).WithStaging()
	h.caa = service.NewCAAService(db, events)
	h.caaReconcile = service.RequestCAAPublication
	h.clusterCapacity = service.NewClusterSnapshotBuilder(nil)
	h.clusterGuard = &service.DNSClusterGuard{}
	// The handler only starts, cancels and reads jobs; the runner in main ticks them.
	h.nsApply = service.NewNSApplyService(db, events, "", nil)
	// Reads and cancels stages; the runner in main verifies and activates.
	h.nsStage = service.NewNSStageService(db, encKeyring, h.applyPusher, h.fleetNS, cfg.HeartbeatStaleAfter, nil)
	// Reads persisted health; the poller in main samples the agents.
	h.dnsHealth = service.NewDNSClusterHealthService(db, encKeyring, h.applyPusher, nil)
	h.staticSites = staticsite.NewServiceFromPusher(db, events, h.limits, h.applyPusher, cfg.HeartbeatStaleAfter)
	// Send the preflighted tenant before replaying its resource events.
	h.nodePush = service.NewNodePushService(db, encKeyring, events).WithPusher(h.applyPusher)
	// Granular restore service — wires the agent's snapshot list /
	// browse / restore RPCs to the admin SPA tree picker (E3+E4).
	// Self-contained: dials per-call via the same TLS config the
	// apply pusher uses, so adding it does not require additional
	// constructor wiring in main.go.
	h.restoreSvc = service.NewRestoreServiceFromPusher(db, nil, agentDialTLS, h.applyPusher, h.accountSvc)
	// Runtime fan-out — pushes the panel-managed runtime catalog to
	// every (label-matching) node on save / label edit.
	h.runtimePush = service.NewRuntimePushService(h.runtimes, h.nodes, h.applyPusher, nil)
	// App catalog fan-out — pushes the operator-authored app catalog
	// to every active node on save / delete / explicit push.
	h.appPush = service.NewAppCatalogPushService(h.appCatalog, h.nodes, h.applyPusher, nil)
	// cPanel account imports -- shared with the reseller mount so the two
	// surfaces cannot enforce ownership differently.
	h.cpanelMigrations = h.newCpanelMigrationHandler()
	if caMgr != nil {
		tokens := repo.NewBootstrapTokenRepo(db)
		h.tokenSvc = bootstrap.NewTokenService(tokens, caMgr)
		h.bootstrapper = bootstrap.NewBootstrapper(h.nodes, tokens, caMgr, nil)
		// Completes the handshake once an install command has been run.
		h.installWait = bootstrap.NewWaiter(h.bootstrapper.Bootstrap, 15*time.Second, nil)

		if provReg != nil {
			h.provisioner = service.NewNodeProvisioner(service.NodeProvisionerConfig{
				Nodes:             h.nodes,
				Providers:         h.providers,
				Tokens:            h.tokenSvc,
				Bootstrapper:      h.bootstrapper,
				Registry:          provReg,
				EncryptionKeyring: encKeyring,
				PanelURL:          cfg.PublicURL,
			})
		}
	}
	return h
}

// Shutdown signals the auto-provisioner state machine to stop —
// in-flight goroutines wake at their next ctx.Done() check and
// bail out cleanly instead of writing to a torn-down DB. Called
// from cmd/phpanel/main.go during graceful shutdown.
func (h *Handler) Shutdown() {
	if h.provisioner != nil {
		h.provisioner.Shutdown()
	}
	if h.installWait != nil {
		h.installWait.Stop()
	}
}

// Routes mounts all admin routes on the given router.
func (h *Handler) Routes(r chi.Router) {
	// Plans
	r.Get("/plans", h.ListPlans)
	r.Post("/plans", h.CreatePlan)
	r.Get("/plans/{id}", h.GetPlan)
	r.Put("/plans/{id}", h.UpdatePlan)
	r.Delete("/plans/{id}", h.DeletePlan)

	// Resellers
	r.Get("/resellers", h.ListResellers)
	r.Post("/resellers", h.CreateReseller)
	r.Get("/resellers/{id}", h.GetReseller)
	r.Put("/resellers/{id}", h.UpdateReseller)
	r.Delete("/resellers/{id}", h.DeleteReseller)
	r.Get("/resellers/{id}/whitelabel", h.GetResellerWhitelabel)
	r.Put("/resellers/{id}/whitelabel", h.UpdateResellerWhitelabel)

	// Nodes
	r.Get("/nodes", h.ListNodes)
	r.Post("/nodes", h.CreateNode)
	r.Get("/nodes/installer", h.NodeInstaller)
	r.Get("/nodes/{id}", h.GetNode)
	r.Put("/nodes/{id}", h.UpdateNode)
	r.Delete("/nodes/{id}", h.DeleteNode)
	r.Post("/nodes/{id}/services", h.CreateNodeService)
	r.Put("/nodes/{id}/services/{serviceID}", h.UpdateNodeService)
	r.Delete("/nodes/{id}/services/{serviceID}", h.DeleteNodeService)
	r.Post("/nodes/{id}/push", h.PushNodeConfig)
	r.Post("/nodes/{id}/bootstrap/token", h.IssueBootstrapToken)
	r.Post("/nodes/{id}/bootstrap", h.RunBootstrap)
	r.Post("/nodes/{id}/provision/retry", h.RetryProvision)
	r.Post("/nodes/{id}/ptr", h.SetNodePTR)
	r.Post("/nodes/{id}/install-command", h.IssueInstallCommand)
	r.Get("/nodes/{id}/install-command", h.GetNodeInstallCommand)
	r.Get("/nodes/{id}/preflight", h.RunNodePreflight)
	r.Get("/nodes/{id}/dns-cluster", h.GetNodeDNSCluster)
	r.Post("/nodes/{id}/dns-cluster/approve-pin", h.ApproveNodeDNSPin)
	r.Patch("/nodes/{id}/labels", h.UpdateNodeLabels)
	r.Get("/nodes/{id}/ip-addresses", h.ListNodeIPAddresses)
	r.Post("/nodes/{id}/ip-addresses", h.CreateNodeIPAddress)
	r.Put("/nodes/{id}/ip-addresses/{ipID}", h.UpdateNodeIPAddress)
	r.Delete("/nodes/{id}/ip-addresses/{ipID}", h.DeleteNodeIPAddress)
	r.Post("/nodes/{id}/ip-addresses/{ipID}/ptr", h.SetNodeIPAddressPTR)

	// CSM on a node, through the agent's CSMService: the active firewall
	// blocks, which of them cover an address, and lifting them.
	r.Get("/nodes/{id}/csm/blocks", h.ListNodeCSMBlocks)
	r.Get("/nodes/{id}/csm/blocks/check", h.CheckNodeCSMBlock)
	r.Post("/nodes/{id}/csm/unban", h.UnbanNodeCSMIP)

	// Database HA clusters (Patroni). Control-plane registration only:
	// the operator stands the cluster up first, then registers it and
	// its member nodes here. Placement + routing land in later phases.
	r.Get("/db-clusters", h.ListDbClusters)
	r.Post("/db-clusters", h.CreateDbCluster)
	r.Get("/db-clusters/{id}", h.GetDbCluster)
	r.Post("/db-clusters/{id}/members", h.AddDbClusterMember)
	// Agent-driven cluster bootstrap. Mints + seals cluster secrets and
	// pushes each member its bootstrap state.
	r.Post("/db-clusters/{id}/bootstrap", h.BootstrapDbCluster)

	// Account -> cluster DB migration (Phase F). Operator-triggered,
	// resumable; moves an account's PostgreSQL databases onto a cluster
	// and flips the per-account pointer. API-only for now.
	r.Get("/db-cluster-migrations", h.ListDbClusterMigrations)
	r.Get("/db-cluster-migrations/{id}", h.GetDbClusterMigration)

	// Runtimes — admin-only catalog backing per-tenant runtime
	// pinning. Saving any row triggers a fan-out push to every
	// label-matching node.
	r.Get("/runtimes", h.ListRuntimes)
	r.Get("/runtimes/labels", h.ListRuntimeLabels)
	r.Post("/runtimes/push", h.PushRuntimes)
	r.Post("/runtimes", h.CreateRuntime)
	r.Post("/runtimes/{id}/migrate", h.MigrateRuntimeAccounts)
	r.Put("/runtimes/{id}", h.UpdateRuntime)
	r.Delete("/runtimes/{id}", h.DeleteRuntime)

	// Apps — operator-authored app catalog. Each mutation triggers a
	// fan-out push to every node (appPush nil until Task 5 wires it).
	r.Get("/apps", h.ListApps)
	r.Post("/apps/push", h.PushApps)
	r.Post("/apps", h.CreateApp)
	r.Put("/apps/{id}", h.UpdateApp)
	r.Delete("/apps/{id}", h.DeleteApp)

	// Backups
	r.Get("/nodes/{id}/backup-config", h.GetNodeBackupConfig)
	r.Put("/nodes/{id}/backup-config", h.PutNodeBackupConfig)
	r.Post("/nodes/{id}/backup-config/init", h.InitNodeBackupRepo)
	r.Get("/backups", h.ListBackups)
	r.Get("/backups/events", h.ListBackupEvents)
	r.Post("/backups/run-now", h.RunBackupNow)
	r.Post("/backups/{id}/restore", h.RestoreBackup)
	r.Delete("/backups/{id}", h.ForgetBackup)
	r.Get("/account-migrations", h.ListAccountMigrations)

	// Granular restore (E3+E4) — tenant-scoped restic snapshot
	// picker. The "tenant" id is the panel-side account id; the
	// service maps it to the agent + restic tenant_id.
	r.Get("/tenants/{id}/backups/snapshots", h.ListRestoreSnapshots)
	r.Get("/tenants/{id}/backups/snapshots/{snapshot_id}", h.BrowseRestoreSnapshot)
	r.Post("/tenants/{id}/backups/restore", h.RestoreBackupPaths)

	// Cloud providers — registry of credentials sets the panel
	// can use to spin up VMs for new nodes. Listing sizes /
	// images / regions backs the admin "Add Node from Provider"
	// wizard so operators don't have to copy-paste slugs from
	// the provider's docs.
	r.Get("/providers", h.ListProviders)
	r.Post("/providers", h.CreateProvider)
	r.Delete("/providers/{id}", h.DeleteProvider)
	r.Get("/providers/{id}/images", h.ListProviderImages)
	r.Get("/providers/{id}/sizes", h.ListProviderSizes)
	r.Get("/providers/{id}/regions", h.ListProviderRegions)
	r.Post("/providers/{id}/nodes", h.CreateProviderNode)

	// Accounts
	r.Get("/accounts", h.ListAllAccounts)
	r.Post("/accounts", h.CreateAccount)
	r.Get("/accounts/{id}", h.GetAccount)
	r.Put("/accounts/{id}", h.UpdateAccount)
	r.Put("/accounts/{id}/plan", h.ChangeAccountPlan)
	r.Post("/accounts/{id}/suspend", h.SuspendAccount)
	r.Post("/accounts/{id}/activate", h.ActivateAccount)
	r.Get("/accounts/{id}/move-dns", h.MoveDNS)
	r.Post("/accounts/{id}/migrate", h.MigrateAccount)
	r.Get("/accounts/{id}/migrations", h.ListAccountMigrationsForAccount)
	r.Post("/accounts/{id}/db-cluster-migrate", h.MigrateAccountToCluster)

	// cPanel account imports
	h.cpanelMigrationRoutes(r)
	r.Delete("/accounts/{id}", h.TerminateAccount)

	// Domains
	r.Get("/domains", h.ListAllDomains)
	r.Post("/domains/{domainID}/ownership/verify", h.VerifyDomainOwnership)
	r.Get("/dns/health", h.DNSClusterHealth)
	r.Get("/dns/nameservers", h.GetDNSNameservers)
	r.Put("/dns/nameservers", h.PutDNSNameservers)
	r.Get("/dns/nameservers/stage", h.GetDNSNameserverStage)
	r.Post("/dns/nameservers/stage", h.PostDNSNameserverStage)
	r.Post("/dns/nameservers/apply", h.StartDNSNameserverApply)
	r.Get("/dns/nameservers/apply", h.GetDNSNameserverApply)
	r.Post("/dns/nameservers/apply/cancel", h.CancelDNSNameserverApply)
	r.Get("/dns/caa", h.GetDNSCAAIssuers)
	r.Put("/dns/caa", h.PutDNSCAAIssuers)
	r.Post("/dns/promote", h.DNSPromoteZone)
	r.Get("/dns/dnssec", h.DNSSECStatus)
	r.Put("/dns/dnssec", h.SetDNSSEC)
	r.Post("/dns/dnssec/rollover", h.RotateDNSSECKey)
	r.Post("/dns/dnssec/ksk-submitted", h.ConfirmDNSSECKSKSubmitted)
	r.Get("/domains/{domainID}/dns", h.GetDomainDNSZone)
	r.Get("/domains/{domainID}/dns/records", h.ListDomainDNSRecords)
	r.Post("/domains/{domainID}/dns/enable", h.EnableStaticZone)

	// Emails
	r.Get("/emails", h.ListAllEmails)
	r.Post("/mail/queue/action", h.ManageMailQueue)
	r.Post("/mail/queue/learn", h.LearnQueuedMail)

	// Users
	r.Get("/users", h.ListAllUsers)
	r.Post("/impersonate/{id}", h.Impersonate)

	// Audit logs
	r.Get("/audit-logs", h.ListAuditLogs)
	r.Get("/service-clients", h.ListServiceClients)
	r.Post("/service-clients", h.CreateServiceClient)
	r.Patch("/service-clients/{clientID}", h.UpdateServiceClient)
	r.Delete("/service-clients/{clientID}", h.DeleteServiceClient)
	r.Post("/service-clients/{clientID}/credentials", h.IssueServiceCredential)
	r.Delete("/service-clients/{clientID}/credentials/{credentialID}", h.RevokeServiceCredential)

	// Generic panel-event webhooks.
	r.Get("/webhook-events", h.ListWebhookEvents)
	r.Get("/webhooks", h.ListWebhooks)
	r.Post("/webhooks", h.CreateWebhook)
	r.Put("/webhooks/{webhookID}", h.UpdateWebhook)
	r.Delete("/webhooks/{webhookID}", h.DeleteWebhook)
	r.Get("/webhooks/{webhookID}/deliveries", h.ListWebhookDeliveries)

	// Connection logs
	r.Get("/connection-logs", h.ListConnectionLogs)
	r.Get("/connection-logs/stats", h.GetConnectionLogStats)

	// Stats
	r.Get("/stats", h.GetStats)
	r.Get("/operational-reports", h.ListOperationalReports)

	// Agent update / version-pin status
	r.Get("/updates", h.GetUpdates)

	// Fleet health — per-node heartbeat / load snapshots used by the
	// admin fleet dashboard. Read-only aggregation across nodes +
	// node_health.
	r.Get("/fleet/health", h.FleetHealth)

	// Fleet event feed — cross-node node_events with optional filters
	// on node, event_type, severity, resource, and time window. Used
	// by the admin event-drill-down UI.
	r.Get("/fleet/events", h.FleetEvents)
	r.Get("/fleet/metrics", h.FleetMetrics)

	// Orphan resolution — list drifted resources surfaced by the
	// scanner, push a targeted delete against the owning agent, or
	// adopt the agent's resource into the panel DB without firing
	// a redundant CREATE push back.
	r.Get("/fleet/orphans", h.ListOrphans)
	r.Post("/fleet/orphans/delete", h.DeleteOrphan)
	r.Post("/fleet/orphans/adopt", h.AdoptOrphan)

	// Security — CSM findings across the fleet, the per-attacker fleet
	// view, and the verdict callbacks the panel answered.
	r.Get("/security/findings", h.ListSecurityFindings)
	r.Get("/security/attackers", h.ListSecurityAttackers)
	r.Get("/security/verdicts", h.ListSecurityVerdicts)

	// Alerting — list firing/resolved alerts, silence by id, manage
	// notification channels, view per-alert delivery history.
	r.Get("/fleet/alerts", h.ListAlerts)
	r.Post("/fleet/alerts/{id}/silence", h.SilenceAlert)
	r.Get("/fleet/alerts/{id}/deliveries", h.ListAlertDeliveries)
	r.Get("/fleet/alert-channels", h.ListAlertChannels)
	r.Post("/fleet/alert-channels", h.CreateAlertChannel)
	r.Patch("/fleet/alert-channels/{id}", h.UpdateAlertChannel)
	r.Delete("/fleet/alert-channels/{id}", h.DeleteAlertChannel)
	r.Post("/fleet/alert-channels/{id}/test", h.TestAlertChannel)
}
