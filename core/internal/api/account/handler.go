package account

import (
	"context"
	"database/sql"
	"net"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/config"
	"github.com/pidginhost/ph-panel/core/internal/crypto"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/redis_store"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
	"github.com/pidginhost/ph-panel/core/internal/service/deliverability"
	"github.com/pidginhost/ph-panel/core/internal/staticsite"
)

// CronJobStore is the full interface over cron-job persistence that the
// account handler uses. Defined as an interface so tests can substitute a
// fake implementation without touching a real database.
type CronJobStore interface {
	ListByAccount(ctx context.Context, accountID uuid.UUID) ([]models.CronJob, error)
	ListByInstalledApp(ctx context.Context, installedAppID uuid.UUID) ([]*models.CronJob, error)
	FindByID(ctx context.Context, id uuid.UUID) (*models.CronJob, error)
	Create(ctx context.Context, job *models.CronJob) error
	Update(ctx context.Context, job *models.CronJob) error
	Delete(ctx context.Context, id uuid.UUID) error
}

type Handler struct {
	db            *sql.DB
	accounts      *repo.AccountRepo
	users         *repo.UserRepo
	plans         *repo.PlanRepo
	domains       *repo.DomainRepo
	redirects     *repo.DomainRedirectRepo
	errorPages    *repo.DomainErrorPageRepo
	subdomains    *repo.SubdomainRepo
	emails        *repo.EmailAccountRepo
	forwarders    *repo.EmailForwarderRepo
	appConns      *repo.AppConnectionRepo
	appReg        *repo.AppRegistryRepo
	prefs         *repo.PreferenceRepo
	dnsZones      *repo.DnsZoneRepo
	dnsRecords    *repo.DnsRecordRepo
	zoneCreator   *service.ZoneCreator
	caa           *service.CAAService
	protected     *repo.ProtectedDirectoryRepo
	hotlink       *repo.DomainHotlinkRepo
	ipRules       *repo.DomainIPRuleRepo
	dirIndexRules *repo.DomainDirectoryIndexRuleRepo
	siteRules     *repo.DomainSiteRuleRepo
	gitRepos      *repo.GitRepositoryRepo
	databases     *repo.DatabaseRepo
	dbUsers       *repo.DatabaseUserRepo
	dbClusters    *repo.DbClusterRepo
	apiTokens     *repo.APITokenRepo
	cronJobs      CronJobStore
	cronJobsInTx  func(*sql.Tx) CronJobStore
	backups       *repo.BackupRepo
	restores      *repo.BackupRestoreRepo
	onboarding    *repo.OnboardingRepo
	webhooks      *repo.WebhookEndpointRepo
	deliveries    *repo.WebhookDeliveryRepo
	nodes         *repo.NodeRepo
	fleet         *service.FleetAddresses
	fleetNS       *service.FleetNameserverService
	delegation    *service.DelegationService
	nodeHealth    *repo.NodeHealthRepo
	runtimes      *repo.RuntimeRepo
	appCatalog    *repo.AppCatalogRepo
	installedApps *repo.InstalledAppRepo
	limits        *service.LimitChecker
	domainNames   *service.DomainNamePolicy
	accountSvc    *service.AccountService
	backupSvc     *service.BackupService
	jobs          *service.BackgroundJobs
	wpBackups     wordPressBackups
	audit         *service.AuditLogger
	events        *service.EventDispatcher
	applyPusher   *service.ApplyChangePusher
	staticSites   *staticsite.Service
	staticDeploys *staticsite.Deploys
	// tenants builds the Tenant CREATE the installers send, the same one
	// account creation sends. It only builds; the handler pushes.
	tenants     *service.AgentPushHooks
	redis       *redis_store.Store
	config      *config.Config
	encKeyring  *crypto.Keyring
	dnsResolver deliverability.Resolver
}

// NewHandler builds the account-facing HTTP handler. applyPusher
// may be nil — endpoints that drive synchronous agent RPCs (the
// WordPress installer in particular) will return 503 in that
// state. Wiring is optional so the test path / HTTP-only panel
// mode keeps working.
func NewHandler(db *sql.DB, cfg *config.Config, audit *service.AuditLogger, events *service.EventDispatcher, applyPusher *service.ApplyChangePusher) *Handler {
	// Built once; cfg.Validate already rejected an invalid key pair at boot.
	encKeyring, err := cfg.EncryptionKeyring()
	if err != nil {
		panic("account: build encryption keyring: " + err.Error())
	}
	tenants := service.NewAgentPushHooks(nil, db, encKeyring, nil)
	tenants.WithWhitelabelResolver(service.NewWhitelabelResolver(db))
	limits := service.NewLimitChecker(db)
	return &Handler{
		db:            db,
		accounts:      repo.NewAccountRepo(db),
		users:         repo.NewUserRepo(db),
		plans:         repo.NewPlanRepo(db),
		domains:       repo.NewDomainRepo(db),
		redirects:     repo.NewDomainRedirectRepo(db),
		errorPages:    repo.NewDomainErrorPageRepo(db),
		subdomains:    repo.NewSubdomainRepo(db),
		emails:        repo.NewEmailAccountRepo(db),
		forwarders:    repo.NewEmailForwarderRepo(db),
		appConns:      repo.NewAppConnectionRepo(db),
		appReg:        repo.NewAppRegistryRepo(db),
		prefs:         repo.NewPreferenceRepo(db),
		dnsZones:      repo.NewDnsZoneRepo(db),
		dnsRecords:    repo.NewDnsRecordRepo(db),
		zoneCreator:   service.NewZoneCreator(db),
		caa:           service.NewCAAService(db, events),
		protected:     repo.NewProtectedDirectoryRepo(db),
		hotlink:       repo.NewDomainHotlinkRepo(db),
		ipRules:       repo.NewDomainIPRuleRepo(db),
		dirIndexRules: repo.NewDomainDirectoryIndexRuleRepo(db),
		siteRules:     repo.NewDomainSiteRuleRepo(db),
		gitRepos:      repo.NewGitRepositoryRepo(db),
		databases:     repo.NewDatabaseRepo(db),
		dbUsers:       repo.NewDatabaseUserRepo(db),
		dbClusters:    repo.NewDbClusterRepo(db),
		apiTokens:     repo.NewAPITokenRepo(db),
		cronJobs:      repo.NewCronJobRepo(db),
		cronJobsInTx:  func(tx *sql.Tx) CronJobStore { return repo.NewCronJobRepo(tx) },
		backups:       repo.NewBackupRepo(db),
		restores:      repo.NewBackupRestoreRepo(db),
		onboarding:    repo.NewOnboardingRepo(db),
		webhooks:      repo.NewWebhookEndpointRepo(db, encKeyring),
		deliveries:    repo.NewWebhookDeliveryRepo(db),
		nodes:         repo.NewNodeRepo(db),
		fleet:         service.NewFleetAddresses(repo.NewNodeRepo(db), nil),
		fleetNS:       service.NewFleetNameserverService(repo.NewSystemSettingsRepo(db), repo.NewNodeRepo(db), nil),
		nodeHealth:    repo.NewNodeHealthRepo(db),
		runtimes:      repo.NewRuntimeRepo(db),
		appCatalog:    repo.NewAppCatalogRepo(db),
		installedApps: repo.NewInstalledAppRepo(db),
		limits:        limits,
		domainNames:   service.NewDomainNamePolicy(db, cfg.PanelHostnames()),
		accountSvc:    service.NewAccountService(db, service.NewNodeProvisionService(db), events),
		audit:         audit,
		events:        events,
		applyPusher:   applyPusher,
		staticSites:   staticsite.NewServiceFromPusher(db, events, limits, applyPusher, cfg.HeartbeatStaleAfter).WithNamePolicy(service.NewDomainNamePolicy(db, cfg.PanelHostnames())),
		staticDeploys: staticsite.NewDeploys(db, siteDialer(applyPusher), cfg.HeartbeatStaleAfter),
		tenants:       tenants,
		config:        cfg,
		encKeyring:    encKeyring,
		dnsResolver:   net.DefaultResolver,
	}
}

func (h *Handler) WithBackups(catalog *repo.BackupRepo, svc *service.BackupService) *Handler {
	h.backups = catalog
	h.backupSvc = svc
	return h
}

// WithJobs attaches the runner for work that outlives its request, such as
// full restores. main.go owns it so shutdown can wait for the jobs.
func (h *Handler) WithJobs(jobs *service.BackgroundJobs) *Handler {
	h.jobs = jobs
	return h
}

// WithStaticWake sets what starts the static site runner on a choice of
// earlier versions. Without it the runner finds the choice at its next tick.
func (h *Handler) WithStaticWake(wake func()) *Handler {
	h.staticSites.WithWake(wake)
	return h
}

// WithRedis attaches the Redis store so session-management endpoints
// can list / revoke active access tokens. Optional — deployments
// without Redis (none ship today, but the field is optional for
// test paths) leave the sessions endpoints returning empty / 503.
func (h *Handler) WithRedis(r *redis_store.Store) *Handler {
	h.redis = r
	return h
}

// WithCronJobs replaces the cron-job repo with an alternative implementation.
// Intended for test injection; in production the concrete *repo.CronJobRepo is
// wired by NewHandler.
func (h *Handler) WithCronJobs(r CronJobStore) *Handler {
	h.cronJobs = r
	h.cronJobsInTx = func(*sql.Tx) CronJobStore { return r }
	return h
}

// API-token policies for the account routes. Each area with its own
// scope pair (DNS, files, databases) takes its read or write scope; a
// write scope also covers the area's reads. Static sites take
// sites:read or sites:deploy, or sites:domain:<id> for one domain, and
// account:read covers their reads; turning the feature on or off and
// deleting a version take "*", as do reading and changing the choice of
// earlier versions. Any other read takes account:read, and
// any other change takes the "*" scope. Browser (JWT) sessions are
// never restricted by these.
var (
	tokenAccountRead = mw.AnyScope("account:read")
	tokenFullAccess  = mw.AnyScope("*")
	tokenFilesRead   = mw.AnyScope("files:read", "files:write")
	tokenFilesWrite  = mw.AnyScope("files:write")
	tokenDBRead      = mw.AnyScope("db:read", "db:write")
	tokenDBWrite     = mw.AnyScope("db:write")
	tokenDNSZones    = mw.AnyDNSScope()
	tokenDNSRead     = mw.DNSDomainScope("domainID", false)
	tokenDNSWrite    = mw.DNSDomainScope("domainID", true)
	tokenSiteRead    = mw.StaticSiteScope("domainID", false)
	tokenSiteDeploy  = mw.StaticSiteScope("domainID", true)

	// tokenSessionOnly keeps credential and identity management out of
	// reach of every token, "*" included: minting or rotating API
	// tokens, minting app-launch session JWTs, changing the login email
	// or password, and listing or revoking browser sessions. A token
	// that could do any of these could outlive its own revocation or
	// widen its own access.
	tokenSessionOnly = mw.SessionOnly()

	// tokenBulkExport covers downloads that carry the account's data
	// wholesale (backup archives, mailbox exports). account:read is
	// for configuration and status, not for copying the data out.
	tokenBulkExport = tokenFullAccess
)

func hostingOnly(p mw.ScopePolicy) mw.ScopePolicy { return mw.ServesKinds(p, models.KindHosting) }
func bothKinds(p mw.ScopePolicy) mw.ScopePolicy {
	return mw.ServesKinds(p, models.KindHosting, models.KindStatic)
}

// Routes registers the account API on r and returns the scoped router
// that holds each route's API-token policy. API tokens are refused on
// any route of r that is not registered through it.
func (h *Handler) Routes(r chi.Router) *mw.ScopedRouter {
	s := mw.NewScopedRouter(r)
	s.GuardStatic(h.guardStaticDomain)

	// Profile. Changing it can change the login email and password.
	s.Get("/profile", bothKinds(tokenAccountRead), h.GetProfile)
	s.Put("/profile", bothKinds(tokenSessionOnly), h.UpdateProfile)

	// Active sessions (list + revoke)
	s.Get("/sessions", bothKinds(tokenSessionOnly), h.ListSessions)
	s.Delete("/sessions/{id}", bothKinds(tokenSessionOnly), h.RevokeSession)

	// Runtime selection (PHP version, etc.) — closes #41 v1 from
	// the tenant side. Admin override lives at /admin/accounts/{id}.
	s.Get("/runtime", hostingOnly(tokenAccountRead), h.GetRuntime)
	s.Put("/runtime", hostingOnly(tokenFullAccess), h.UpdateRuntime)
	s.Get("/runtime/ini-overrides", hostingOnly(tokenAccountRead), h.GetPHPIniOverrides)
	s.Put("/runtime/ini-overrides", hostingOnly(tokenFullAccess), h.UpdatePHPIniOverrides)

	// Usage
	s.Get("/usage", bothKinds(tokenAccountRead), h.GetUsage)

	// First-login setup wizard state.
	s.Get("/onboarding", bothKinds(tokenAccountRead), h.GetOnboarding)
	s.Post("/onboarding/skip", bothKinds(tokenFullAccess), h.SkipOnboarding)
	s.Post("/onboarding/resume", bothKinds(tokenFullAccess), h.ResumeOnboarding)
	s.Post("/onboarding/complete", bothKinds(tokenFullAccess), h.CompleteOnboarding)

	// Mail settings
	s.Get("/mail/spam-policy", hostingOnly(tokenAccountRead), h.GetMailSpamPolicy)
	s.Put("/mail/spam-policy", hostingOnly(tokenFullAccess), h.UpdateMailSpamPolicy)

	// Domains
	s.Get("/domains", bothKinds(tokenAccountRead), h.ListDomains)
	s.Post("/domains", bothKinds(tokenFullAccess), h.AddDomain)
	s.Get("/domains/{domainID}", bothKinds(tokenAccountRead), h.GetDomain)
	s.Delete("/domains/{domainID}", bothKinds(tokenFullAccess), h.RemoveDomain)
	s.Patch("/domains/{domainID}/document-root", hostingOnly(tokenFullAccess), h.SetDomainDocumentRoot)
	s.Get("/domains/{domainID}/static-site", bothKinds(tokenSiteRead), h.GetStaticSite)
	s.Get("/domains/{domainID}/static-site/names", bothKinds(tokenSiteRead), h.StaticNames)
	s.Put("/domains/{domainID}/static-site/names/{name}", bothKinds(tokenFullAccess), h.ChangeStaticName)
	s.Delete("/domains/{domainID}/static-site/names/{name}", bothKinds(tokenFullAccess), h.ChangeStaticName)
	s.Put("/domains/{domainID}/static-site/canonical", bothKinds(tokenFullAccess), h.SetStaticCanonical)
	s.Put("/domains/{domainID}/static-site", bothKinds(tokenFullAccess), h.PutStaticSite)
	s.Delete("/domains/{domainID}/static-site", bothKinds(tokenFullAccess), h.DeleteStaticSite)
	s.Post("/domains/{domainID}/static-site/inventory", bothKinds(tokenSiteDeploy), h.StaticInventory)
	s.Post("/domains/{domainID}/static-site/deploys", bothKinds(tokenSiteDeploy), h.OpenStaticDeploy)
	s.Get("/domains/{domainID}/static-site/deploys/{id}", bothKinds(tokenSiteRead), h.GetStaticDeploy)
	s.Get("/domains/{domainID}/static-site/releases", bothKinds(tokenSiteRead), h.ListStaticReleases)
	s.Post("/domains/{domainID}/static-site/releases/{id}/activate", bothKinds(tokenSiteDeploy), h.ActivateStaticRelease)
	s.Delete("/domains/{domainID}/static-site/releases/{id}", bothKinds(tokenFullAccess), h.DeleteStaticRelease)
	// The choice covers every site of the account, so a token for one site or
	// for deploys does not reach it.
	s.Get("/static-revisions", bothKinds(tokenFullAccess), h.GetStaticRevisions)
	s.Put("/static-revisions", bothKinds(tokenFullAccess), h.PutStaticRevisions)
	s.Patch("/domains/{domainID}/mail-routing", hostingOnly(tokenFullAccess), h.SetDomainMailRouting)
	s.Patch("/domains/{domainID}/mta-sts", hostingOnly(tokenFullAccess), h.SetDomainMTASTSMode)
	s.Patch("/domains/{domainID}/caa", hostingOnly(tokenFullAccess), h.SetDomainCAA)
	s.Get("/domains/{domainID}/mail-client-settings", hostingOnly(tokenAccountRead), h.GetMailClientSettings)
	s.Patch("/domains/{domainID}/ssl", bothKinds(tokenFullAccess), h.SetDomainSSL)
	s.Put("/domains/{domainID}/ssl/custom", bothKinds(tokenFullAccess), h.UploadCustomSSL)
	s.Delete("/domains/{domainID}/ssl/custom", bothKinds(tokenFullAccess), h.DeleteCustomSSL)
	s.Get("/domains/{domainID}/redirects", bothKinds(tokenAccountRead), h.ListDomainRedirects)
	s.Post("/domains/{domainID}/redirects", bothKinds(tokenFullAccess), h.CreateDomainRedirect)
	s.Delete("/redirects/{redirectID}", bothKinds(tokenFullAccess), h.DeleteDomainRedirect)
	s.Get("/domains/{domainID}/error-pages", bothKinds(tokenAccountRead), h.ListDomainErrorPages)
	s.Put("/domains/{domainID}/error-pages/{code}", bothKinds(tokenFullAccess), h.SetDomainErrorPage)
	s.Delete("/domains/{domainID}/error-pages/{code}", bothKinds(tokenFullAccess), h.DeleteDomainErrorPage)
	s.Get("/domains/{domainID}/protected-directories", bothKinds(tokenAccountRead), h.ListProtectedDirectories)
	s.Post("/domains/{domainID}/protected-directories", bothKinds(tokenFullAccess), h.CreateProtectedDirectory)
	s.Put("/protected-directories/{protectedID}", bothKinds(tokenFullAccess), h.UpdateProtectedDirectory)
	s.Delete("/protected-directories/{protectedID}", bothKinds(tokenFullAccess), h.DeleteProtectedDirectory)
	// Site controls: hotlink protection, IP allow/deny, directory index.
	s.Get("/domains/{domainID}/hotlink-protection", bothKinds(tokenAccountRead), h.GetDomainHotlinkProtection)
	s.Put("/domains/{domainID}/hotlink-protection", bothKinds(tokenFullAccess), h.SetDomainHotlinkProtection)
	s.Delete("/domains/{domainID}/hotlink-protection", bothKinds(tokenFullAccess), h.DeleteDomainHotlinkProtection)
	s.Get("/domains/{domainID}/ip-rules", bothKinds(tokenAccountRead), h.ListDomainIPRules)
	s.Post("/domains/{domainID}/ip-rules", bothKinds(tokenFullAccess), h.CreateDomainIPRule)
	s.Delete("/ip-rules/{ruleID}", bothKinds(tokenFullAccess), h.DeleteDomainIPRule)
	s.Get("/domains/{domainID}/directory-index", hostingOnly(tokenAccountRead), h.GetDomainDirectoryIndex)
	s.Put("/domains/{domainID}/directory-index", hostingOnly(tokenFullAccess), h.SetDomainDirectoryIndex)
	s.Get("/domains/{domainID}/php-version", hostingOnly(tokenAccountRead), h.GetDomainPHPVersion)
	s.Put("/domains/{domainID}/php-version", hostingOnly(tokenFullAccess), h.SetDomainPHPVersion)
	s.Get("/domains/{domainID}/waf", bothKinds(tokenAccountRead), h.GetDomainWAF)
	s.Put("/domains/{domainID}/waf", bothKinds(tokenFullAccess), h.SetDomainWAF)
	s.Get("/domains/{domainID}/directory-index-rules", hostingOnly(tokenAccountRead), h.ListDomainDirectoryIndexRules)
	s.Post("/domains/{domainID}/directory-index-rules", hostingOnly(tokenFullAccess), h.CreateDomainDirectoryIndexRule)
	s.Delete("/directory-index-rules/{ruleID}", hostingOnly(tokenFullAccess), h.DeleteDomainDirectoryIndexRule)
	s.Get("/domains/{domainID}/site-rules", hostingOnly(tokenAccountRead), h.ListDomainSiteRules)
	s.Post("/domains/{domainID}/site-rules", hostingOnly(tokenFullAccess), h.CreateDomainSiteRule)
	s.Put("/domains/{domainID}/site-settings", hostingOnly(tokenFullAccess), h.SetDomainSiteSettings)
	s.Delete("/site-rules/{ruleID}", hostingOnly(tokenFullAccess), h.DeleteDomainSiteRule)
	// Git Version Control (per-account repositories)
	s.Get("/git/repositories", hostingOnly(tokenAccountRead), h.ListGitRepositories)
	s.Post("/git/repositories", hostingOnly(tokenFullAccess), h.CreateGitRepository)
	s.Post("/git/repositories/{repoID}/pull", hostingOnly(tokenFullAccess), h.PullGitRepository)
	s.Post("/git/repositories/{repoID}/deploy", hostingOnly(tokenFullAccess), h.DeployGitRepository)
	s.Delete("/git/repositories/{repoID}", hostingOnly(tokenFullAccess), h.DeleteGitRepository)
	s.Get("/domains/{domainID}/logs/errors", bothKinds(tokenAccountRead), h.TailDomainErrorLog)
	s.Get("/domains/{domainID}/logs/access/download", bothKinds(tokenAccountRead), h.DownloadDomainAccessLog)
	s.Get("/domains/{domainID}/analytics", bothKinds(tokenAccountRead), h.GetDomainAccessStats)
	s.Get("/domains/{domainID}/deliverability", hostingOnly(tokenDNSRead), h.GetDomainDeliverability)

	// One-click app installer (closes #20 v1). WordPress only for
	// now; future apps follow the same shape.
	s.Get("/domains/{domainID}/install/wordpress", hostingOnly(tokenAccountRead), h.WordPressStatus)
	s.Post("/domains/{domainID}/install/wordpress", hostingOnly(tokenFullAccess), h.InstallWordPress)
	s.Post("/domains/{domainID}/install/wordpress/update", hostingOnly(tokenFullAccess), h.UpdateWordPress)
	s.Delete("/domains/{domainID}/install/wordpress", hostingOnly(tokenFullAccess), h.UninstallWordPress)

	// Subdomains
	s.Get("/domains/{domainID}/subdomains", hostingOnly(tokenAccountRead), h.ListSubdomains)
	s.Post("/domains/{domainID}/subdomains", hostingOnly(tokenFullAccess), h.AddSubdomain)
	s.Delete("/subdomains/{subdomainID}", hostingOnly(tokenFullAccess), h.RemoveSubdomain)
	s.Post("/subdomains/{subdomainID}/apps/{slug}/install", hostingOnly(tokenFullAccess), h.InstallAppOnSubdomain)

	// Email accounts
	s.Get("/email-accounts", hostingOnly(tokenAccountRead), h.ListAccountEmailAccounts)
	s.Get("/domains/{domainID}/email-accounts", hostingOnly(tokenAccountRead), h.ListEmailAccounts)
	s.Post("/domains/{domainID}/email-accounts", hostingOnly(tokenFullAccess), h.CreateEmailAccount)
	s.Get("/email-accounts/{emailID}", hostingOnly(tokenAccountRead), h.GetEmailAccount)
	s.Patch("/email-accounts/{emailID}/password", hostingOnly(tokenFullAccess), h.ResetEmailAccountPassword)
	s.Patch("/email-accounts/{emailID}/quota", hostingOnly(tokenFullAccess), h.UpdateEmailAccountQuota)
	s.Patch("/email-accounts/{emailID}/suspension", hostingOnly(tokenFullAccess), h.UpdateEmailAccountSuspension)
	s.Patch("/email-accounts/{emailID}/autoresponder", hostingOnly(tokenFullAccess), h.UpdateEmailAccountAutoresponder)
	s.Put("/email-accounts/{emailID}/filters", hostingOnly(tokenFullAccess), h.UpdateEmailAccountFilters)
	s.Get("/email-accounts/{emailID}/export", hostingOnly(tokenBulkExport), h.ExportMailbox)
	s.Post("/email-accounts/{emailID}/import", hostingOnly(tokenFullAccess), h.ImportMailbox)
	s.Get("/email-accounts/{emailID}/usage", hostingOnly(tokenAccountRead), h.GetMailboxUsage)
	s.Post("/email-accounts/{emailID}/cleanup", hostingOnly(tokenFullAccess), h.CleanupMailbox)
	s.Delete("/email-accounts/{emailID}", hostingOnly(tokenFullAccess), h.DeleteEmailAccount)

	// Email forwarders
	s.Get("/email-forwarders", hostingOnly(tokenAccountRead), h.ListAccountEmailForwarders)
	s.Get("/domains/{domainID}/email-forwarders", hostingOnly(tokenAccountRead), h.ListEmailForwarders)
	s.Post("/domains/{domainID}/email-forwarders", hostingOnly(tokenFullAccess), h.CreateEmailForwarder)
	s.Patch("/email-forwarders/{forwarderID}", hostingOnly(tokenFullAccess), h.UpdateEmailForwarder)
	s.Delete("/email-forwarders/{forwarderID}", hostingOnly(tokenFullAccess), h.DeleteEmailForwarder)

	// DNS Zones (account-level). The handler drops zones outside a
	// per-domain token's scope.
	s.Get("/dns/zones", hostingOnly(tokenDNSZones), h.ListDNSZones)
	// Fleet nameserver names and each domain's parent delegation. The
	// list drops domains outside a per-domain token's scope.
	s.Get("/dns/nameservers", hostingOnly(tokenDNSZones), h.ListNameservers)
	s.Get("/domains/{domainID}/delegation", bothKinds(tokenDNSRead), h.GetDomainDelegation)
	s.Post("/domains/{domainID}/delegation/check", bothKinds(tokenDNSWrite), h.CheckDomainDelegation)
	// Ownership verification: until verified the domain's mail stays off.
	s.Get("/domains/{domainID}/ownership", hostingOnly(tokenDNSRead), h.GetDomainOwnership)
	s.Post("/domains/{domainID}/ownership/check", hostingOnly(tokenDNSWrite), h.CheckDomainOwnership)

	// DNS per domain. The zone endpoint answers with and without the
	// trailing slash, as it did when these routes sat on a sub-router. For a
	// static account these and the delegation routes answer dns_not_enabled
	// until an owner turns DNS on for the site.
	s.Get("/domains/{domainID}/dns", bothKinds(tokenDNSRead), h.GetDNSZone)
	s.Get("/domains/{domainID}/dns/", bothKinds(tokenDNSRead), h.GetDNSZone)
	s.Get("/domains/{domainID}/dns/records", bothKinds(tokenDNSRead), h.ListDNSRecords)
	s.Post("/domains/{domainID}/dns/records", bothKinds(tokenDNSWrite), h.CreateDNSRecord)
	s.Put("/domains/{domainID}/dns/records/{recordID}", bothKinds(tokenDNSWrite), h.UpdateDNSRecord)
	s.Delete("/domains/{domainID}/dns/records/{recordID}", bothKinds(tokenDNSWrite), h.DeleteDNSRecord)
	s.Get("/domains/{domainID}/dns/export", bothKinds(tokenDNSRead), h.ExportDNSZone)
	s.Post("/domains/{domainID}/dns/import", bothKinds(tokenDNSWrite), h.ImportDNSZone)
	s.Post("/domains/{domainID}/dns/import/preview", bothKinds(tokenDNSWrite), h.PreviewDNSImport)

	// Agent database and file-ops proxies, used by the panel-side
	// db-manager and file-manager services to forward per-tenant
	// operations to the tenant's agent. Tenant-scoped: each call
	// resolves the caller's account -> node -> agent gRPC service. See
	// databases_proxy.go and files_proxy.go. Several read operations
	// are POSTs because they carry a request body.
	s.Get("/agent-databases/list", hostingOnly(tokenDBRead), h.AgentDatabasesList)
	s.Post("/agent-databases/execute", hostingOnly(tokenDBWrite), h.AgentDatabasesExecute)
	s.Post("/agent-databases/tables", hostingOnly(tokenDBRead), h.AgentDatabasesTables)
	s.Post("/agent-databases/columns", hostingOnly(tokenDBRead), h.AgentDatabasesColumns)
	s.Post("/agent-databases/table-data", hostingOnly(tokenDBRead), h.AgentDatabasesTableData)
	s.Post("/agent-databases/slow-queries", hostingOnly(tokenDBRead), h.AgentDatabasesSlowQueries)
	s.Get("/agent-files/list", bothKinds(tokenFilesRead), h.AgentFilesList)
	s.Get("/agent-files/directory-usage", bothKinds(tokenFilesRead), h.AgentFilesDirectoryUsage)
	s.Get("/agent-files/stat", bothKinds(tokenFilesRead), h.AgentFilesStat)
	s.Get("/agent-files/read", bothKinds(tokenFilesRead), h.AgentFilesRead)
	s.Post("/agent-files/write", bothKinds(tokenFilesWrite), h.AgentFilesWrite)
	s.Post("/agent-files/mkdir", bothKinds(tokenFilesWrite), h.AgentFilesMkdir)
	s.Post("/agent-files/delete", bothKinds(tokenFilesWrite), h.AgentFilesDelete)
	s.Post("/agent-files/move", bothKinds(tokenFilesWrite), h.AgentFilesMove)
	s.Post("/agent-files/copy", bothKinds(tokenFilesWrite), h.AgentFilesCopy)
	s.Post("/agent-files/chmod", bothKinds(tokenFilesWrite), h.AgentFilesChmod)
	s.Post("/agent-files/search", bothKinds(tokenFilesRead), h.AgentFilesSearch)
	s.Post("/agent-files/archive", bothKinds(tokenFilesWrite), h.AgentFilesArchive)
	s.Post("/agent-files/extract", bothKinds(tokenFilesWrite), h.AgentFilesExtract)

	// Databases. Database credentials only reach the tenant's own
	// databases, so creating or rotating them stays within db:write.
	s.Get("/databases", hostingOnly(tokenDBRead), h.ListDatabases)
	s.Post("/databases", hostingOnly(tokenDBWrite), h.CreateDatabase)
	s.Get("/databases/naming", hostingOnly(tokenDBRead), h.GetDatabaseNaming)
	s.Get("/databases/{databaseID}/export", hostingOnly(tokenDBRead), h.ExportDatabaseDump)
	s.Post("/databases/{databaseID}/import", hostingOnly(tokenDBWrite), h.ImportDatabaseDump)
	s.Patch("/databases/{databaseID}/password", hostingOnly(tokenDBWrite), h.RotateDatabasePassword)
	s.Delete("/databases/{databaseID}", hostingOnly(tokenDBWrite), h.DeleteDatabase)
	s.Get("/database-users", hostingOnly(tokenDBRead), h.ListDatabaseUsers)
	s.Post("/database-users", hostingOnly(tokenDBWrite), h.CreateDatabaseUser)
	s.Put("/database-users/{userID}/grants", hostingOnly(tokenDBWrite), h.UpdateDatabaseUserGrants)
	s.Patch("/database-users/{userID}/password", hostingOnly(tokenDBWrite), h.RotateDatabaseUserPassword)
	s.Delete("/database-users/{userID}", hostingOnly(tokenDBWrite), h.DeleteDatabaseUser)

	// Cron Jobs (GitLab #42). Per-tenant recurring tasks, pushed to
	// the agent cron provisioner via the ApplyChange hooks in
	// internal/service/agent_push_hooks.go and included in SyncState.
	s.Get("/cron-jobs", hostingOnly(tokenAccountRead), h.ListCronJobs)
	s.Post("/cron-jobs", hostingOnly(tokenFullAccess), h.CreateCronJob)
	s.Put("/cron-jobs/{jobID}", hostingOnly(tokenFullAccess), h.UpdateCronJob)
	s.Delete("/cron-jobs/{jobID}", hostingOnly(tokenFullAccess), h.DeleteCronJob)

	// Backups. Tenant self-restore is plan gated by
	// models.PlanFeatureBackupSelfRestore and always performs a
	// suspend -> restore -> resume lifecycle through the agent.
	s.Get("/backups", bothKinds(tokenAccountRead), h.ListBackups)
	s.Get("/backups/{id}/download", bothKinds(tokenBulkExport), h.DownloadBackup)
	s.Post("/backups/{id}/restore", bothKinds(tokenFullAccess), h.RestoreBackup)

	// API Tokens
	s.Get("/api-tokens", bothKinds(tokenSessionOnly), h.ListAPITokens)
	s.Post("/api-tokens", bothKinds(tokenSessionOnly), h.CreateAPIToken)
	s.Post("/api-tokens/{tokenID}/rotate", bothKinds(tokenSessionOnly), h.RotateAPIToken)
	s.Delete("/api-tokens/{tokenID}", bothKinds(tokenSessionOnly), h.DeleteAPIToken)

	// Generic panel-event webhooks.
	s.Get("/webhook-events", bothKinds(tokenAccountRead), h.ListWebhookEvents)
	s.Get("/webhooks", bothKinds(tokenAccountRead), h.ListWebhooks)
	s.Post("/webhooks", bothKinds(tokenFullAccess), h.CreateWebhook)
	s.Put("/webhooks/{webhookID}", bothKinds(tokenFullAccess), h.UpdateWebhook)
	s.Delete("/webhooks/{webhookID}", bothKinds(tokenFullAccess), h.DeleteWebhook)
	s.Get("/webhooks/{webhookID}/deliveries", bothKinds(tokenAccountRead), h.ListWebhookDeliveries)

	// Apps (legacy app-connection registry). The session endpoint
	// mints a panel access token and decrypts stored connection
	// credentials for the app launch.
	s.Get("/apps", hostingOnly(tokenAccountRead), h.ListApps)
	s.Get("/apps/{app}/session", bothKinds(tokenSessionOnly), h.GetAppSession)

	// App installer catalog (tenant-facing installable apps + per-domain installs)
	s.Get("/installable-apps", hostingOnly(tokenAccountRead), h.ListInstallableApps)
	s.Get("/domains/{domainID}/apps", hostingOnly(tokenAccountRead), h.ListInstalledApps)
	s.Post("/domains/{domainID}/apps/{slug}/install", hostingOnly(tokenFullAccess), h.InstallApp)
	s.Get("/domains/{domainID}/apps/installs/{installID}", hostingOnly(tokenAccountRead), h.InstallStatus)
	s.Delete("/domains/{domainID}/apps/installs/{installID}", hostingOnly(tokenFullAccess), h.UninstallApp)

	// Preferences
	s.Get("/preferences/{app}", bothKinds(tokenAccountRead), h.GetPreferences)
	s.Put("/preferences/{app}", bothKinds(tokenFullAccess), h.SetPreferences)

	return s
}
