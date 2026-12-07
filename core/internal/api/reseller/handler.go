package reseller

import (
	"database/sql"

	"github.com/go-chi/chi/v5"

	"github.com/pidginhost/ph-panel/core/internal/api/cpanelmig"
	"github.com/pidginhost/ph-panel/core/internal/config"
	"github.com/pidginhost/ph-panel/core/internal/crypto"
	"github.com/pidginhost/ph-panel/core/internal/redis_store"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// Handler aggregates all reseller route handlers.
type Handler struct {
	db          *sql.DB
	accounts    *repo.AccountRepo
	users       *repo.UserRepo
	plans       *repo.PlanRepo
	appConns    *repo.AppConnectionRepo
	appRegistry *repo.AppRegistryRepo
	auditLogs   *repo.AuditLogRepo
	domains     *repo.DomainRepo
	emails      *repo.EmailAccountRepo
	accountSvc  *service.AccountService
	domainNames *service.DomainNamePolicy
	audit       *service.AuditLogger
	events      *service.EventDispatcher
	config      *config.Config
	encKeyring  *crypto.Keyring
	redis       *redis_store.Store // optional; nil disables impersonation handoff
	// cpanelMigrations serves the reseller half of the cPanel import API.
	// Rebuilt by WithAgentDial once the panel's mTLS config is known.
	cpanelMigrations *cpanelmig.Handler
}

// WithRedis attaches the Redis store so the reseller impersonation
// endpoint can mint a one-time cross-origin handoff code. Nil leaves
// impersonation disabled (the endpoint returns 503).
func (h *Handler) WithRedis(r *redis_store.Store) *Handler {
	h.redis = r
	return h
}

// NewHandler creates a new reseller handler.
func NewHandler(db *sql.DB, cfg *config.Config, audit *service.AuditLogger, events *service.EventDispatcher) *Handler {
	// Built once here; cfg.Validate already rejected an invalid pair at boot,
	// so an error would be a programming fault, not operator input.
	encKeyring, err := cfg.EncryptionKeyring()
	if err != nil {
		panic("reseller: build encryption keyring: " + err.Error())
	}
	h := &Handler{
		db:          db,
		accounts:    repo.NewAccountRepo(db),
		users:       repo.NewUserRepo(db),
		plans:       repo.NewPlanRepo(db),
		appConns:    repo.NewAppConnectionRepo(db),
		appRegistry: repo.NewAppRegistryRepo(db),
		auditLogs:   repo.NewAuditLogRepo(db),
		domains:     repo.NewDomainRepo(db),
		emails:      repo.NewEmailAccountRepo(db),
		accountSvc:  service.NewAccountService(db, service.NewNodeProvisionService(db), events),
		domainNames: service.NewDomainNamePolicy(db, cfg.PanelHostnames()),
		audit:       audit,
		events:      events,
		config:      cfg,
		encKeyring:  encKeyring,
	}
	// Without an mTLS config the migration routes still work; only the
	// staging-slot release on cancel or delete is unavailable, and
	// WithAgentDial supplies it when the deployment has a CA.
	h.cpanelMigrations = h.newCpanelMigrationHandler(nil)
	return h
}

// PanelRoutes mounts the account routes that change only panel state, never
// the account's node: impersonation, the app credential vault and the app
// registry. The router mounts them outside the node write gate, so an
// operator can still log in as a tenant and look around during a node outage.
func (h *Handler) PanelRoutes(r chi.Router) {
	r.Post("/accounts/{id}/impersonate", h.Impersonate)
	r.Put("/accounts/{id}/connections/{app}", h.SetConnection)
	r.Delete("/accounts/{id}/connections/{app}", h.DeleteConnection)
	r.Put("/accounts/{id}/apps/{app}", h.SetAppEnabled)
}

// Routes mounts the reseller routes behind the node write gate.
func (h *Handler) Routes(r chi.Router) {
	// Accounts
	r.Get("/accounts", h.ListAccounts)
	r.Post("/accounts", h.CreateAccount)
	r.Get("/accounts/{id}", h.GetAccount)
	r.Put("/accounts/{id}", h.UpdateAccount)
	r.Post("/accounts/{id}/suspend", h.SuspendAccount)
	r.Post("/accounts/{id}/activate", h.ActivateAccount)

	// Plan assignment
	r.Put("/accounts/{id}/plan", h.AssignPlan)

	// App connections and registry reads
	r.Get("/accounts/{id}/connections", h.ListConnections)
	r.Get("/accounts/{id}/apps", h.ListApps)

	// Domains & emails (across all reseller's accounts)
	r.Get("/domains", h.ListDomains)
	r.Get("/emails", h.ListEmails)

	// Plans (reseller's own plans)
	r.Get("/plans", h.ListPlans)
	r.Post("/plans", h.CreatePlan)
	r.Get("/plans/{id}", h.GetPlan)
	r.Put("/plans/{id}", h.UpdatePlan)
	r.Delete("/plans/{id}", h.DeletePlan)

	// Audit logs (scoped to reseller + their child users)
	r.Get("/audit-logs", h.ListAuditLogs)

	// cPanel account imports
	h.cpanelMigrationRoutes(r)
}
