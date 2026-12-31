package api

import (
	"context"
	"database/sql"
	"log"
	"log/slog"
	"net/http"
	"os"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	accountAPI "github.com/pidginhost/ph-panel/core/internal/api/account"
	"github.com/pidginhost/ph-panel/core/internal/api/admin"
	csmAPI "github.com/pidginhost/ph-panel/core/internal/api/csm"
	resellerAPI "github.com/pidginhost/ph-panel/core/internal/api/reseller"
	"github.com/pidginhost/ph-panel/core/internal/api/servicev1"
	"github.com/pidginhost/ph-panel/core/internal/api/staticdeploy"
	"github.com/pidginhost/ph-panel/core/internal/ca"
	"github.com/pidginhost/ph-panel/core/internal/config"
	"github.com/pidginhost/ph-panel/core/internal/httputil"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/provider"
	"github.com/pidginhost/ph-panel/core/internal/redis_store"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
	"github.com/pidginhost/ph-panel/core/internal/staticsite"
	"github.com/pidginhost/ph-panel/pkg/agentclient"
	"github.com/pidginhost/ph-panel/pkg/metrics"
)

// Version is set at build time via ldflags.
var Version = "dev"

// Deps holds all dependencies needed by the API layer.
type Deps struct {
	// Shared by the two listeners, including the local fallback counters.
	ServiceAuth func(http.Handler) http.Handler
	DB          *sql.DB
	Redis       *redis_store.Store
	Config      *config.Config
	// CA is optional. When nil, admin endpoints that require the CA
	// (bootstrap / PKI) return 503. Set when Config.GRPCListen is
	// non-empty and the CA loads successfully.
	CA *ca.Manager
	// Providers carries the provider-adapter registry. nil disables
	// the auto-provision endpoints — operators that don't use cloud
	// providers can leave the registry empty / nil.
	Providers *provider.Registry
	// AgentBinaryPath is the absolute filesystem path of the
	// linux-amd64 agent binary the install script downloads. The
	// /api/downloads/agent/linux-amd64 endpoint serves it. Empty disables
	// the download and makes the install-script endpoint return 503.
	AgentBinaryPath string
	// AgentToolBinaryPath and AgentCgexecBinaryPath are the same for
	// phpanel-agent-tool and phpanel-cgexec, the other binaries the agent
	// package ships, served at /api/downloads/agent-tool/linux-amd64 and
	// /api/downloads/cgexec/linux-amd64. The install script needs all
	// three; an empty one makes the install-script endpoint return 503.
	AgentToolBinaryPath   string
	AgentCgexecBinaryPath string
	// OnShutdown is the panel's shutdown-hook registry. The router
	// pushes per-handler cleanup callbacks here (admin handler's
	// provisioner.Shutdown, etc.) so cmd/phpanel/main.go can drain
	// them cleanly before closing DB/Redis.
	OnShutdown *ShutdownHooks
	// FleetPusher, when non-nil, is wired into the system-settings
	// handler so admin saves under the `ssl.acme.` namespace trigger
	// an immediate push to every active node. Nil deployments rely
	// solely on the periodic 5-minute tick started in main.go.
	FleetPusher *service.FleetConfigService
	// MirrorApt + MirrorRPM are the package-mirror pollers that
	// feed the admin /updates endpoint. Either can be nil — a
	// fleet of only Debian hosts has no need for the rpm mirror,
	// and vice versa. Deployments without a mirror at all
	// (air-gapped) can leave both nil; the /updates endpoint
	// then returns an empty list.
	MirrorApt *service.MirrorService
	MirrorRPM *service.MirrorService

	// BackupConfigs / Backups / BackupSvc / BackupScheduler wire
	// the admin handler's backup endpoints. All four are nil in
	// deployments without ENCRYPTION_KEY or CA — those admin
	// endpoints then return 503 instead of silently 404ing.
	BackupConfigs   *repo.BackupConfigRepo
	Backups         *repo.BackupRepo
	BackupService   *service.BackupService
	BackupScheduler *service.BackupScheduler

	// Jobs runs work that outlives its request: full restores and account
	// migrations, node and database cluster. main.go owns it so shutdown can wait for running jobs
	// to record their outcome. Nil disables those endpoints (503).
	Jobs *service.BackgroundJobs

	// Delegation serves the account delegation checks. main.go owns it so
	// one worker pool serves both muxes and shutdown closes it. Nil
	// disables those endpoints (503).
	Delegation *service.DelegationService

	// WakeStaticDeploys starts the static deploy runner on a deploy that
	// was just finished. Nil leaves it to the runner's next tick.
	WakeStaticDeploys   func()
	WakeServiceAccounts func()
}

// ShutdownHooks is a tiny registry of cleanup callbacks. Goroutine-
// safe; callers Add during construction and main calls Run on
// SIGTERM. Callbacks fire in registration order so background and
// handler-owned goroutines stop before the DB closes.
type ShutdownHooks struct {
	mu    sync.Mutex
	hooks []func()
}

func NewShutdownHooks() *ShutdownHooks { return &ShutdownHooks{} }

func (s *ShutdownHooks) Add(fn func()) {
	if s == nil || fn == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hooks = append(s.hooks, fn)
}

func (s *ShutdownHooks) Run() {
	if s == nil {
		return
	}
	s.mu.Lock()
	hooks := append([]func(){}, s.hooks...)
	s.mu.Unlock()
	for _, h := range hooks {
		h()
	}
}

// NewMux creates a chi mux with all API routes and an optional SPA handler.
func NewMux(deps Deps, staticDir string) *chi.Mux {
	r := NewRouter(deps)
	if staticDir != "" {
		r.NotFound(spaHandler(staticDir).ServeHTTP)
	}
	return r
}

func NewRouter(deps Deps) *chi.Mux {
	r := chi.NewRouter()

	// Encryption keyring, built once for the repos/hooks wired below.
	// deps.Config.Validate already rejected an invalid key pair at boot.
	encKeyring, err := deps.Config.EncryptionKeyring()
	if err != nil {
		panic("router: build encryption keyring: " + err.Error())
	}

	r.Use(middleware.RequestID)
	// TrustedRealIP only rewrites RemoteAddr when the immediate peer
	// is in deps.Config.TrustedProxies — empty list = no rewrite, which
	// is the safe default for direct-internet deployments. The previous
	// chi `middleware.RealIP` honoured X-Forwarded-For unconditionally
	// and let an attacker forge their source IP, bypassing per-API-token
	// IP allowlists.
	r.Use(mw.TrustedRealIP(deps.Config.TrustedProxies))
	// Before the rate limit, so a page of a listed origin can read the
	// limit's 429 and its Retry-After. Acts on the ticket routes only.
	uploadOrigins, err := deps.Config.AllowedUploadOrigins()
	if err != nil {
		panic("router: " + err.Error())
	}
	r.Use(staticdeploy.CrossOrigin(uploadOrigins))
	r.Use(mw.PerIPRateLimit(deps.Config.IPRateLimitPerMinute, time.Minute, "/api/service/"))
	r.Use(mw.RequestLogger(log.New(os.Stdout, "", log.LstdFlags)))
	r.Use(middleware.Recoverer)
	// Conservative security-header set on every panel response —
	// HSTS (TLS deployments only), nosniff, frame-deny, referrer
	// policy, locked-down permissions policy, COOP, and CSP with
	// configured app origins in form-action for token-safe app launch.
	r.Use(mw.SecurityHeadersWithFormActions(deps.Config.AppURLs))
	// Prometheus instrumentation — labels by chi route pattern so
	// per-resource UUIDs don't blow up cardinality.
	r.Use(metrics.HTTPMiddleware)

	// Shared services
	audit := service.NewAuditLogger(deps.DB)
	if deps.OnShutdown != nil {
		// Audit writes are async; drain them on shutdown so process
		// exit cannot drop in-flight audit entries.
		deps.OnShutdown.Add(audit.Flush)
	}

	// Build the TLS config used for outbound dials to bootstrapped
	// agents. Once an agent finishes bootstrap its gRPC server
	// requires mTLS; without this config the pusher fails every push
	// with "error reading server preface: EOF". HTTP-only deployments
	// (no CA configured) get nil and fall back to plaintext dials.
	var agentDialTLS *agentclient.NodeTLS
	if deps.CA != nil {
		nodeTLS, err := deps.CA.AgentNodeTLS(context.Background(), ca.SplitSANs(deps.Config.GRPCServerAddrs))
		if err != nil {
			panic("build agent client TLS config: " + err.Error())
		}
		agentDialTLS = nodeTLS
	}

	// Event dispatcher — central hook system for side effects. The wiring is
	// shared with the background workers that create the same rows, so a
	// tenant an importer creates is provisioned exactly as one the SPA does.
	wiring := service.WireEvents(deps.DB, service.NewApplyChangePusher(deps.DB, nil, agentDialTLS),
		encKeyring, deps.Config.PublicURL, nil)
	events := wiring.Events
	if deps.BackupService != nil {
		deps.BackupService.WithEvents(events)
	}

	// Repos
	userRepo := repo.NewUserRepo(deps.DB)
	totpRepo := repo.NewTOTPSecretRepo(deps.DB, encKeyring)
	accountRepo := repo.NewAccountRepo(deps.DB)

	// Handlers
	authHandler := NewAuthHandler(userRepo, totpRepo, accountRepo, deps.Redis, deps.Config, audit)
	mailConfigHandler := NewMailConfigHandler(repo.NewDomainRepo(deps.DB))

	r.Get("/mail/config-v1.1.xml", mailConfigHandler.HandleThunderbird)
	r.Get("/.well-known/autoconfig/mail/config-v1.1.xml", mailConfigHandler.HandleThunderbird)
	r.Get("/autodiscover/autodiscover.xml", mailConfigHandler.HandleAutodiscover)
	r.Post("/autodiscover/autodiscover.xml", mailConfigHandler.HandleAutodiscover)

	r.Route("/api", func(r chi.Router) {
		r.Get("/health", HandleHealth)
		r.Get("/info", HandleInfo)

		// Public agent-binary download. The install script the
		// panel hands to a freshly-created VM curl's this URL on
		// first boot. Authentication isn't useful here — the
		// binary is the same artefact we ship in releases, and
		// the bootstrap token in the install URL is the actual
		// capability gate.
		agentBinaries := []struct{ name, route, path string }{
			{"phpanel-agent", "/downloads/agent/linux-amd64", deps.AgentBinaryPath},
			{"phpanel-agent-tool", "/downloads/agent-tool/linux-amd64", deps.AgentToolBinaryPath},
			{"phpanel-cgexec", "/downloads/cgexec/linux-amd64", deps.AgentCgexecBinaryPath},
		}
		for _, bin := range agentBinaries {
			if bin.path != "" {
				r.Get(bin.route, func(w http.ResponseWriter, r *http.Request) {
					http.ServeFile(w, r, bin.path)
				})
			}
		}

		// Install-script endpoint. The operator (or a future
		// cloud-init hook) calls this with a one-time bootstrap
		// token; the panel finds the matching node and renders
		// a self-contained bash script that drops agent.yaml +
		// downloads the binary + starts systemd. The token is
		// the authentication primitive — anyone with a valid
		// non-expired non-consumed token gets the script for
		// that node. Token is consumed at the bootstrap step,
		// not here, so an operator who pastes the curl twice
		// gets the same script both times until bootstrap
		// completes.
		if deps.CA != nil {
			tokens := repo.NewBootstrapTokenRepo(deps.DB)
			nodes := repo.NewNodeRepo(deps.DB)
			settings := repo.NewSystemSettingsRepo(deps.DB)
			caFP := deps.CA.Fingerprint()
			r.Get("/install/agent.sh", func(w http.ResponseWriter, r *http.Request) {
				// This is a deployment prerequisite, not a property of the
				// supplied token. Check it before touching the database so an
				// unconfigured panel consistently reports the endpoint as
				// unavailable.
				for _, bin := range agentBinaries {
					if bin.path == "" {
						http.Error(w, "agent binary not configured: "+bin.name, http.StatusServiceUnavailable)
						return
					}
				}
				token := strings.TrimSpace(r.URL.Query().Get("token"))
				if token == "" {
					http.Error(w, "token query param is required", http.StatusBadRequest)
					return
				}
				row, err := tokens.FindByPlaintext(r.Context(), token)
				if err != nil {
					http.Error(w, "token not found, expired, or already consumed", http.StatusUnauthorized)
					return
				}
				node, err := nodes.FindByID(r.Context(), row.NodeID)
				if err != nil || node == nil {
					http.Error(w, "node not found", http.StatusNotFound)
					return
				}
				panelURL := strings.TrimRight(deps.Config.PublicURL, "/")
				if panelURL == "" {
					http.Error(w, "panel public URL not configured", http.StatusServiceUnavailable)
					return
				}
				csmCfg, err := csmInstallerConfig(r.Context(), deps.DB, deps.Config, row.NodeID, panelURL)
				if err != nil {
					http.Error(w, "csm config: "+err.Error(), http.StatusInternalServerError)
					return
				}
				// The fleet ACME email FleetConfigService pushes. The agent
				// reads it only at start, so it goes into agent.yaml too.
				acmeEmail, err := settings.Get(r.Context(), "ssl.acme.email")
				if err != nil {
					slog.ErrorContext(r.Context(), "agent installer: load ssl.acme.email", "error", err)
					http.Error(w, "load ssl.acme.email failed", http.StatusInternalServerError)
					return
				}
				// Checksum the served binaries so the install script can verify
				// its downloads and refuse a corrupt or unexpected agent.
				binSHA := make(map[string]string, len(agentBinaries))
				for _, bin := range agentBinaries {
					var sum string
					var err error
					if bin.name == "phpanel-agent" && node.NodeType == models.NodeTypeStatic {
						sum, err = service.StaticAgentSHA256(bin.path)
						if err != nil {
							http.Error(w, "agent_too_old", http.StatusConflict)
							return
						}
					} else {
						sum, err = service.FileSHA256(bin.path)
					}
					if err != nil {
						slog.ErrorContext(r.Context(), "agent installer: checksum binary", "binary", bin.name, "error", err)
						http.Error(w, "agent binary unavailable: "+bin.name, http.StatusServiceUnavailable)
						return
					}
					binSHA[bin.name] = sum
				}
				body, rerr := service.RenderAgentInstaller(service.AgentInstallerInputs{
					PanelURL:           panelURL,
					PanelGRPCAddr:      firstNonEmpty(deps.Config.GRPCServerAddrs),
					BootstrapToken:     token,
					CAFingerprint:      caFP,
					Hostname:           node.Hostname,
					BinarySHA256:       binSHA["phpanel-agent"],
					ToolBinarySHA256:   binSHA["phpanel-agent-tool"],
					CgexecBinarySHA256: binSHA["phpanel-cgexec"],
					ACMEEmail:          strings.TrimSpace(acmeEmail),
					CSM:                csmCfg,
					NodeType:           node.NodeType,
					DNS:                node.DNSEnabled,
				})
				if rerr != nil {
					http.Error(w, "render: "+rerr.Error(), http.StatusInternalServerError)
					return
				}
				w.Header().Set("Content-Type", "text/x-shellscript; charset=utf-8")
				w.Header().Set("Content-Disposition", "inline; filename=phpanel-agent-install.sh")
				_, _ = w.Write(body)
			})
		}

		// Auth — no authentication required
		r.Route("/auth", func(r chi.Router) {
			r.Post("/login", authHandler.HandleLogin)
			r.Post("/logout", authHandler.HandleLogout)
			r.Post("/refresh", authHandler.HandleRefresh)
			r.Post("/verify-2fa", authHandler.HandleVerify2FA)
			// Cross-origin impersonation handoff: the account SPA
			// exchanges a one-time code (minted by the owner/reseller
			// impersonate endpoints) for a tenant session. The code is
			// the capability, so this is unauthenticated.
			r.Post("/impersonation-handoff", authHandler.HandleImpersonationHandoff)
		})

		// Public branding — checks reseller hostname, falls back to system settings (no auth)
		whitelabelSettings := service.NewWhitelabelSettingsService(deps.DB, deps.Config.PanelHostnames())
		whitelabelHandler := NewWhitelabelHandler(deps.DB, whitelabelSettings)
		systemSettingsRepo := repo.NewSystemSettingsRepo(deps.DB)
		systemSettingsHandler := NewSystemSettingsHandler(systemSettingsRepo, whitelabelSettings)
		if deps.FleetPusher != nil {
			systemSettingsHandler = systemSettingsHandler.WithFleetPusher(deps.FleetPusher)
		}
		r.Get("/branding", systemSettingsHandler.HandleGetBranding)
		r.Get("/branding/logo/{brand}/{version}", logoFrame(whitelabelHandler.repo.GetByID))

		// Static site deploy tickets. The ticket is the credential, so
		// the group sits outside every session group; it has its own
		// per-address limit and no mutation limit, as an archive is many
		// slices.
		staticDeploys := staticsite.NewDeploys(deps.DB,
			service.NewApplyChangePusher(deps.DB, nil, agentDialTLS).SitesClient, deps.Config.HeartbeatStaleAfter).
			WithWake(deps.WakeStaticDeploys)
		r.Route("/static-deploys", staticdeploy.NewHandler(staticDeploys, audit).Routes)
		billing := servicev1.New(deps.DB, wiring, staticDeploys, deps.Config, audit, deps.WakeServiceAccounts)
		if deps.OnShutdown != nil {
			deps.OnShutdown.Add(billing.Shutdown)
		}
		r.Route("/service/v1", func(r chi.Router) {
			auth := deps.ServiceAuth
			if auth == nil {
				auth = mw.ServiceClientAuth(repo.NewServiceClientRepo(deps.DB), deps.Redis)
			}
			r.Use(auth)
			billing.Routes(r)
		})

		var csmStore csmAPI.Store
		if deps.Config.EncryptionKey != "" {
			csmStore = repo.NewCSMRepo(deps.DB, encKeyring)
		}
		csmHandler := csmAPI.NewHandler(csmStore).WithEvents(events)
		r.Route("/csm", csmHandler.Routes)

		// Protected route groups
		authenticate := mw.Authenticator(deps.Config.JWTSecrets(), userRepo, deps.Redis)
		twoFactorHandler := NewTwoFactorHandler(userRepo, totpRepo, deps.Redis, audit)

		// 2FA management — authenticated
		r.Route("/auth/2fa", func(r chi.Router) {
			r.Use(authenticate)
			r.Get("/status", twoFactorHandler.HandleGetStatus)
			r.Post("/setup", twoFactorHandler.HandleSetup)
			r.Post("/enable", twoFactorHandler.HandleEnable)
			r.Post("/disable", twoFactorHandler.HandleDisable)
			r.Post("/backup-codes", twoFactorHandler.HandleRegenerateBackupCodes)
		})

		// Self profile — any authenticated user. Admin/owner/reseller
		// SPAs use this; account SPA still has /api/account/profile.
		meHandler := NewMeHandler(userRepo, deps.Redis, audit)
		ownSessions := accountAPI.NewOwnSessions(deps.Redis, audit)
		ownPreferences := accountAPI.NewOwnPreferences(repo.NewPreferenceRepo(deps.DB), audit)
		r.Route("/auth/me", func(r chi.Router) {
			r.Use(authenticate)
			r.Get("/", meHandler.Get)
			r.Put("/", meHandler.Update)
			// Owners and resellers have no account, so /api/account refuses
			// them. These act on the signed-in user only, whatever the role.
			r.Get("/sessions", ownSessions.List)
			r.Delete("/sessions/{id}", ownSessions.Revoke)
			r.Get("/preferences/{app}", ownPreferences.Get)
			r.Put("/preferences/{app}", ownPreferences.Set)
		})

		// Whitelabel. Effective branding is for any authenticated user;
		// owning settings is for owners and resellers only, since a client
		// hostname decides whose branding every visitor of that name sees.
		r.Route("/whitelabel", func(r chi.Router) {
			r.Use(authenticate)
			r.Get("/effective", whitelabelHandler.HandleGetEffective)
			r.Group(func(r chi.Router) {
				r.Use(mw.RequireRole(models.RoleOwner, models.RoleReseller))
				r.Get("/", whitelabelHandler.HandleGetOwn)
				r.Put("/", whitelabelHandler.HandleUpsertOwn)
			})
		})

		// Build the write-gate middleware once per subrouter. The
		// gate only fires on mutating HTTP methods; reads pass through
		// so a UI can still inspect state during a node outage. Each
		// subrouter composes a resolver chain appropriate to its URL
		// shape — admin + reseller use /accounts/{id}/... (and body
		// node_id on create); /account uses the implicit account id
		// from the JWT-populated context.
		adminGate, err := mw.NodeGate(mw.NodeGateConfig{
			Resolver: mw.ResolverChain(
				mw.NodeIDFromAccountURLOrSkip(deps.DB, "id"),
				mw.NodeIDFromBody("node_id"),
			),
			Health: repo.NewNodeHealthRepo(deps.DB),
			Window: deps.Config.HeartbeatStaleAfter,
		})
		if err != nil {
			panic("wire admin nodegate: " + err.Error())
		}
		resellerGate, err := mw.NodeGate(mw.NodeGateConfig{
			Resolver: mw.ResolverChain(
				mw.NodeIDFromAccountURLOrSkip(deps.DB, "id"),
				mw.NodeIDFromBody("node_id"),
			),
			Health: repo.NewNodeHealthRepo(deps.DB),
			Window: deps.Config.HeartbeatStaleAfter,
		})
		if err != nil {
			panic("wire reseller nodegate: " + err.Error())
		}
		accountGate, err := mw.NodeGate(mw.NodeGateConfig{
			Resolver: mw.NodeIDFromAccountCtx(deps.DB),
			Health:   repo.NewNodeHealthRepo(deps.DB),
			Window:   deps.Config.HeartbeatStaleAfter,
		})
		if err != nil {
			panic("wire account nodegate: " + err.Error())
		}

		// Admin — owner only.
		//
		// The mutation limit and the write gate sit in a group, so chi runs
		// them after routing: the gate reads {id} from the routed URL, and
		// before routing chi has not resolved it.
		//
		// The cPanel archive upload is mounted beside that group rather than
		// in it, here and on /reseller: one archive is thousands of slices,
		// and counting them as operator mutations stalls the upload after a
		// minute's worth. The per-IP limit and the job's single-upload lock
		// still bound them. The write gate is left out too: it cannot place a
		// migration job on a node, and its body resolver would refuse any
		// slice over its cap.
		r.Route("/admin", func(r chi.Router) {
			r.Use(authenticate)
			r.Use(mw.RequireRole(models.RoleOwner))
			adminHandler := admin.NewHandler(deps.DB, deps.Config, audit, events, deps.CA, deps.Providers).
				WithAgentBinary(deps.AgentBinaryPath).
				WithMirrors(deps.MirrorApt, deps.MirrorRPM).
				WithBackups(deps.BackupConfigs, deps.Backups, deps.BackupService, deps.BackupScheduler).
				WithJobs(deps.Jobs).
				WithRedis(deps.Redis)
			adminHandler.ArchiveRoutes(r)
			if deps.OnShutdown != nil {
				deps.OnShutdown.Add(adminHandler.Shutdown)
			}

			r.Group(func(r chi.Router) {
				r.Use(mw.AdminMutationRateLimit(deps.Redis))
				r.Use(adminGate)
				adminHandler.Routes(r)

				// System settings (installation-wide k/v store)
				r.Get("/settings", systemSettingsHandler.HandleGetSettings)
				r.Put("/settings", systemSettingsHandler.HandleUpdateSettings)
			})
		})

		// Reseller — owner + reseller
		r.Route("/reseller", func(r chi.Router) {
			r.Use(authenticate)
			r.Use(mw.RequireRole(models.RoleOwner, models.RoleReseller))
			resellerHandler := resellerAPI.NewHandler(deps.DB, deps.Config, audit, events).
				WithAgentDial(agentDialTLS).
				WithRedis(deps.Redis)
			resellerHandler.ArchiveRoutes(r)

			r.Group(func(r chi.Router) {
				r.Use(mw.AdminMutationRateLimit(deps.Redis))
				// Impersonation and the panel-side app settings write no
				// node, so a node outage must not refuse them.
				resellerHandler.PanelRoutes(r)
				r.Group(func(r chi.Router) {
					r.Use(resellerGate)
					resellerHandler.Routes(r)
				})
			})
		})

		// Account — tenant self-service; supports both JWT and API token auth.
		// This is the only route group that accepts API tokens. The
		// account handler registers every route with the token scopes it
		// requires and refuses tokens on anything undeclared.
		//
		// Restricted to RoleAccount only. Owner / reseller management of
		// tenant data goes through /api/admin and /api/reseller; letting
		// owner/reseller hit /api/account directly used to fall through
		// AccountScope with no account_id loaded, which produced confusing
		// "account not found" errors on every tenant-scoped endpoint.
		// Impersonation rotates the JWT to the impersonated account's
		// identity (role=account), so this gate doesn't block the
		// impersonation flow.
		tokenRepo := repo.NewAPITokenRepo(deps.DB)
		accountAuth := mw.APITokenAuthenticator(tokenRepo, userRepo, deps.Config.JWTSecrets(), deps.Redis)
		r.Route("/account", func(r chi.Router) {
			r.Use(accountAuth)
			r.Use(mw.RequireRole(models.RoleAccount))
			r.Use(mw.AccountScope(deps.DB))
			r.Use(accountGate)
			accountHandler := accountAPI.NewHandler(deps.DB, deps.Config, audit, events,
				service.NewApplyChangePusher(deps.DB, nil, agentDialTLS)).
				WithBackups(deps.Backups, deps.BackupService).
				WithJobs(deps.Jobs).
				WithRedis(deps.Redis).
				WithDelegation(deps.Delegation).
				WithStaticWake(deps.WakeStaticDeploys)
			accountHandler.Routes(r)
			if deps.OnShutdown != nil {
				deps.OnShutdown.Add(accountHandler.Shutdown)
			}
		})

		// Internal service-to-service endpoints, guarded by the shared
		// service token (not user JWT). Mounted only when a token is
		// configured; the middleware also fails closed on an empty token.
		// Used by the webmail app to read and write mail filters, reusing
		// the account-side validation and the EventEmailUpdated
		// reprovision path so the managed Sieve script regenerates.
		r.Route("/internal", func(r chi.Router) {
			r.Use(mw.ServiceTokenAuth(deps.Config.ServiceToken))
			internalFilters := accountAPI.NewInternalFilterHandler(repo.NewEmailAccountRepo(deps.DB), events)
			internalFilters.Routes(r)
		})

		// App callbacks. JWT only: mw.Authenticator does not accept API tokens.
		r.Route("/apps", func(r chi.Router) {
			r.Use(authenticate)
			r.Get("/ping", func(w http.ResponseWriter, r *http.Request) {
				httputil.RespondJSON(w, http.StatusOK, map[string]string{"status": "ok"})
			})
			// App<->core integration is served by
			// /api/account/apps/{app}/session (token, app URL,
			// preferences, credentials). The earlier planned per-app
			// bootstrap/preference callbacks here were superseded by it.
		})
	})

	return r
}

// firstNonEmpty returns the first non-blank entry in s. Used to pick
// a PanelGRPCAddr for the agent installer when the panel is configured
// with multiple PHPANEL_GRPC_SERVER_ADDRS values (HA round-robin).
func firstNonEmpty(s []string) string {
	for _, v := range s {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

// spaHandler serves the built SPA from staticDir, falling through to
// index.html for client-side routes.
//
// Every read is confined to staticDir by os.Root rather than by inspecting
// the request path: path.Clean only strips ".." from a path that already
// starts with "/", and a cleaned path says nothing about a symlink inside
// the directory that points out of it.
func spaHandler(staticDir string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			http.NotFound(w, r)
			return
		}
		if containsDotDotPathElement(r.URL.Path) {
			// ServeFile rejected dot segments before opening either the asset
			// or the SPA fallback. Keep that boundary now that ServeContent
			// handles the already-confined file descriptor.
			http.Error(w, "invalid URL path", http.StatusBadRequest)
			return
		}
		// ServeFile canonicalizes this path before opening the target. Keep the
		// redirect independent of whether a deployment is currently in place.
		if redirectCanonicalIndexPath(w, r) {
			return
		}
		// A deployment may replace staticDir atomically. Keep one root for the
		// complete response, but resolve it again so the next request sees the
		// replacement instead of an old directory held open indefinitely.
		root, err := os.OpenRoot(staticDir)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		// A close error on the read-only root cannot change the response.
		defer func() { _ = root.Close() }()

		requestPath := strings.TrimPrefix(path.Clean("/"+strings.TrimPrefix(r.URL.Path, "/")), "/")
		if requestPath == "." || requestPath == "" {
			requestPath = "index.html"
		}

		if serveConfinedFile(w, r, root, requestPath) {
			return
		}
		if serveConfinedFile(w, r, root, "index.html") {
			return
		}
		http.NotFound(w, r)
	}
}

// serveConfinedFile serves name from root when it resolves to a regular file
// inside it, and reports whether it did. Any resolution that would leave the
// root fails the open and is reported as "not served".
func serveConfinedFile(w http.ResponseWriter, r *http.Request, root *os.Root, name string) bool {
	f, err := root.Open(name)
	if err != nil {
		return false
	}
	// Read-only handle; a close error tells the caller nothing useful.
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	http.ServeContent(w, r, info.Name(), info.ModTime(), f)
	return true
}

// containsDotDotPathElement reports whether any path element is "..", for
// both separators so a Windows-style spelling cannot slip past.
func containsDotDotPathElement(name string) bool {
	for part := range strings.FieldsFuncSeq(name, func(r rune) bool { return r == '/' || r == '\\' }) {
		if part == ".." {
			return true
		}
	}
	return false
}

// redirectCanonicalIndexPath preserves ServeFile's relative redirect without
// giving it an unconfined filesystem path. The relative Location matters when
// the panel is mounted below a URL prefix.
func redirectCanonicalIndexPath(w http.ResponseWriter, r *http.Request) bool {
	if !strings.HasSuffix(r.URL.Path, "/index.html") {
		return false
	}
	if escapedPath := r.URL.EscapedPath(); strings.Contains(escapedPath, "%2f") || strings.Contains(escapedPath, "%2F") {
		http.NotFound(w, r)
		return true
	}
	location := "./"
	if r.URL.RawQuery != "" {
		// A canonical redirect can discard malformed pairs. Re-encoding the
		// rest keeps control bytes out of the Location header.
		if query := r.URL.Query().Encode(); query != "" {
			location += "?" + query
		}
	}
	w.Header().Set("Location", location)
	w.WriteHeader(http.StatusMovedPermanently)
	return true
}
