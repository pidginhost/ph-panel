package cpanel

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/auth"
	"github.com/pidginhost/ph-panel/core/internal/crypto"
	"github.com/pidginhost/ph-panel/core/internal/dbident"
	"github.com/pidginhost/ph-panel/core/internal/domainname"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// importedUserEngine is the engine of every migrated database user: cPanel
// backups carry MySQL grants only (mysql.sql).
const importedUserEngine = "mysql"

// Importer provisions the panel-side resources described by a parsed
// MigrationPlan: the account, its addon/parked domains, subdomains,
// databases, mailboxes, and forwarders. It mutates the panel database
// and emits the same events the account API handlers do, so the
// AgentPushHooks wired on the dispatcher propagate each resource to the
// owning node's agent.
//
// It does NOT move data (files, SQL dumps, Maildirs) — that is a
// separate transfer step. Passwords cannot be migrated from cPanel's
// hashes, so the importer generates fresh credentials and returns them
// once in the ImportResult.
type Importer struct {
	nodes      *repo.NodeRepo
	accounts   *repo.AccountRepo
	users      *repo.UserRepo
	domains    *repo.DomainRepo
	subdomains *repo.SubdomainRepo
	databases  *repo.DatabaseRepo
	dbUsers    *repo.DatabaseUserRepo
	emails     *repo.EmailAccountRepo
	forwarders *repo.EmailForwarderRepo
	dnsZones   *repo.DnsZoneRepo
	dnsRecords *repo.DnsRecordRepo
	db         *sql.DB
	keyring    *crypto.Keyring
	// zoneCreator is the only path that creates zones.
	zoneCreator *service.ZoneCreator
	caa         *service.CAAService
	accountSvc  *service.AccountService
	limits      *service.LimitChecker
	events      *service.EventDispatcher
	names       *service.DomainNamePolicy

	genPassword func() (string, error)
	credentials []Credential
}

// NewImporter wires the importer against a live panel database. events
// must already have the AgentPushHooks registered (and the account
// service is constructed with the standard node-provision dependency)
// so an --apply run reaches the agent the same way the SPA does. names
// admits the backup's domains by the same rules as the domain API.
func NewImporter(db *sql.DB, events *service.EventDispatcher, names *service.DomainNamePolicy) *Importer {
	return &Importer{
		nodes:       repo.NewNodeRepo(db),
		accounts:    repo.NewAccountRepo(db),
		users:       repo.NewUserRepo(db),
		domains:     repo.NewDomainRepo(db),
		subdomains:  repo.NewSubdomainRepo(db),
		databases:   repo.NewDatabaseRepo(db),
		dbUsers:     repo.NewDatabaseUserRepo(db),
		emails:      repo.NewEmailAccountRepo(db),
		forwarders:  repo.NewEmailForwarderRepo(db),
		dnsZones:    repo.NewDnsZoneRepo(db),
		dnsRecords:  repo.NewDnsRecordRepo(db),
		db:          db,
		zoneCreator: service.NewZoneCreator(db),
		caa:         service.NewCAAService(db, events),
		accountSvc:  service.NewAccountService(db, service.NewNodeProvisionService(db), events),
		events:      events,
		names:       names,
		limits:      service.NewLimitChecker(db),
		genPassword: generatePassword,
	}
}

// ImportOptions parameterizes one import run.
type ImportOptions struct {
	// ResellerID owns the new account (the operator/reseller under
	// whom the tenant is created). Required.
	ResellerID uuid.UUID
	// AccountID pins the new account's id. The migration service sets it
	// because the destination node's staging slot is labelled with the tenant
	// id phases before the account exists, and the node refuses to apply an
	// archive to any other tenant. nil lets the database generate one, which
	// is what the archive-only CLI path does.
	AccountID *uuid.UUID
	// AllowedNodeIDs restricts placement to a reseller's node allocation.
	// Empty means unrestricted.
	AllowedNodeIDs []uuid.UUID
	// Credentials are sealed by the job before provisioning starts. Reclaims
	// reuse them so a crash cannot lose or rotate an already installed login.
	Credentials []Credential
	// NodeID pins the hosting node. nil lets the account service pick
	// an eligible node.
	NodeID *uuid.UUID
	// PlanID assigns a PH Panel plan. nil leaves the account planless.
	PlanID *uuid.UUID
	// Apply switches from dry-run (the default — nothing is written)
	// to actually creating resources and emitting agent push events.
	Apply bool
	// TrustDomains marks the domains the import creates as verified: the
	// owner ran it. Otherwise each domain's mail waits for its own
	// verification.
	TrustDomains bool
}

// Action records what the importer did (or would do) for one resource.
type Action struct {
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	Status string `json:"status"` // "create", "update", "skip", "error"
	Detail string `json:"detail,omitempty"`
}

// Credential is a freshly generated secret the operator must capture —
// cPanel password hashes are not portable, so every account, database,
// and mailbox gets a new password on apply.
type Credential struct {
	Kind     string `json:"kind"`
	Identity string `json:"identity"`
	Password string `json:"password"`
}

// ImportResult is the outcome of an import run.
type ImportResult struct {
	Apply       bool           `json:"apply"`
	AccountID   *uuid.UUID     `json:"account_id,omitempty"`
	Actions     []Action       `json:"actions"`
	Credentials []Credential   `json:"credentials,omitempty"`
	Warnings    []string       `json:"warnings"`
	Summary     map[string]int `json:"summary"`
}

func (r *ImportResult) record(kind, name, status, detail string) {
	r.Actions = append(r.Actions, Action{Kind: kind, Name: name, Status: status, Detail: detail})
	r.Summary[status]++
}

func (r *ImportResult) warn(msg string) { r.Warnings = append(r.Warnings, msg) }

// WithKeyring lets the import read an uploaded certificate before it sets a
// preferred name.
func (im *Importer) WithKeyring(k *crypto.Keyring) *Importer {
	im.keyring = k
	return im
}

// Import provisions (or, in dry-run, plans) the account and its
// resources. A pinned account can resume only when its identity and ownership
// match the job. Archive-only CLI runs still refuse an existing username.
func (im *Importer) Import(ctx context.Context, plan *MigrationPlan, opts ImportOptions) (_ *ImportResult, retErr error) {
	if opts.AccountID != nil {
		var pushErrors func() error
		ctx, pushErrors = service.SynchronousAgentPushes(ctx)
		defer func() { retErr = errors.Join(retErr, pushErrors()) }()
	}
	// Importers may be shared; credentials belong to this attempt alone.
	local := *im
	local.credentials = opts.Credentials
	im = &local
	if plan == nil {
		return nil, fmt.Errorf("plan is required")
	}
	res := &ImportResult{Apply: opts.Apply, Actions: []Action{}, Warnings: []string{}, Summary: map[string]int{}}
	res.Warnings = append(res.Warnings, plan.Warnings...)

	if opts.ResellerID == uuid.Nil {
		return nil, fmt.Errorf("reseller id is required")
	}
	if strings.TrimSpace(plan.Username) == "" || strings.TrimSpace(plan.MainDomain) == "" {
		return nil, fmt.Errorf("plan is missing a username or main domain; cannot import")
	}
	// The tenant takes the cPanel account's name; refuse one the agent would
	// reject before the dry run reports a plan that can never apply.
	if err := service.ValidateTenantUsername(plan.Username); err != nil {
		return nil, fmt.Errorf("cannot import cPanel account %q: %w", plan.Username, err)
	}
	if opts.PlanID != nil {
		kind, err := im.nodes.PlanKind(ctx, opts.PlanID)
		if err != nil {
			return res, fmt.Errorf("read cPanel plan: %w", err)
		}
		if kind != models.KindHosting {
			return res, models.ErrPlanKindMismatch
		}
	}
	// Filter on a copy. A resume compares the original archive identity.
	canonicalPlan := *plan
	plan = &canonicalPlan
	if err := im.validateDomainNames(ctx, plan, res); err != nil {
		res.record("domain", "*", "error", err.Error())
		return res, err
	}

	plan.MainDomain = domainKey(plan.MainDomain)

	existing, err := im.users.FindByUsername(ctx, plan.Username)
	if err != nil {
		return nil, fmt.Errorf("look up username %q: %w", plan.Username, err)
	}
	if existing != nil {
		if opts.AccountID == nil || *opts.AccountID == uuid.Nil {
			return nil, fmt.Errorf("account %q already exists; delete it before re-importing", plan.Username)
		}
		account, err := im.accounts.FindByID(ctx, *opts.AccountID)
		if err != nil {
			return nil, fmt.Errorf("look up import account: %w", err)
		}
		if account == nil || account.UserID != existing.ID || account.ResellerID != opts.ResellerID ||
			domainKey(account.MainDomain) != plan.MainDomain || account.Status != models.StatusActive ||
			account.NodeID == nil || opts.NodeID == nil || *account.NodeID != *opts.NodeID {
			return nil, fmt.Errorf("account %q does not belong to this import", plan.Username)
		}
	}
	if opts.Apply {
		if err := im.ensureHostedDomainsAvailable(ctx, plan, opts.AccountID); err != nil {
			res.record("domain", "*", "error", err.Error())
			return res, err
		}
	}

	// domainIDs maps a hosted domain name to its panel ID so mailboxes,
	// forwarders, and subdomains can attach to the right domain.
	domainIDs := map[string]uuid.UUID{}

	accountID, err := im.importAccount(ctx, plan, opts, res, domainIDs)
	if err != nil {
		return res, err
	}

	if opts.Apply && accountID != uuid.Nil {
		im.importDomains(ctx, plan, accountID, res, domainIDs, ownershipVia(opts))
		im.importSubdomains(ctx, plan, accountID, res, domainIDs)
		im.importDatabases(ctx, plan, accountID, res)
		im.importMailboxes(ctx, plan, accountID, res, domainIDs)
		im.importForwarders(ctx, plan, accountID, res, domainIDs)
		im.importDNS(ctx, plan, accountID, res, domainIDs)
		im.importHtaccessRules(ctx, plan, accountID, res, domainIDs)
	} else {
		im.planResources(plan, res)
	}

	if opts.Apply {
		res.warn("cPanel passwords are not portable: account, database, and mailbox passwords were regenerated (see credentials)")
	} else {
		res.warn("cPanel passwords are not portable: account, database, and mailbox passwords will be regenerated on apply")
	}
	res.warn("file, SQL-dump, and Maildir data are not transferred by this step; copy them per the migration guide")
	if res.Summary["error"] > 0 {
		return res, fmt.Errorf("import completed with %d resource error(s)", res.Summary["error"])
	}
	return res, nil
}

// ownershipVia is how the domains an import creates are verified: by the
// import itself when the owner runs it, otherwise not yet.
func ownershipVia(opts ImportOptions) string {
	if opts.TrustDomains {
		return models.OwnershipViaImport
	}
	return ""
}

// ownerRun reports whether userID, who created an import job, is the owner.
func (im *Importer) ownerRun(ctx context.Context, userID uuid.UUID) (bool, error) {
	user, err := im.users.FindByID(ctx, userID)
	if err != nil {
		return false, fmt.Errorf("look up import creator %s: %w", userID, err)
	}
	return user != nil && user.Role == models.RoleOwner, nil
}

// A public suffix cannot identify the account. Report and skip extra
// suffixes, retaining the existing fail-closed checks for all other names.
func (im *Importer) validateDomainNames(ctx context.Context, plan *MigrationPlan, res *ImportResult) error {
	names := append([]DomainEntry{{Name: plan.MainDomain, Type: DomainMain}}, plan.Domains...)
	accepted := make([]DomainEntry, 0, len(plan.Domains))
	for i, entry := range names {
		canonical, err := im.names.Validate(ctx, entry.Name)
		if i > 0 && errors.Is(err, service.ErrPublicSuffix) {
			res.record("domain", entry.Name, "skip", "public_suffix")
			res.warn(fmt.Sprintf("domain %q skipped: public_suffix", entry.Name))
			continue
		}
		if err == nil && entry.Type != DomainSubdomain {
			err = domainname.CheckZoneName(canonical)
		}
		if err != nil {
			return fmt.Errorf("domain %q: %w", entry.Name, err)
		}
		if i > 0 {
			accepted = append(accepted, entry)
		}
	}
	plan.Domains = accepted
	return nil
}

func (im *Importer) ensureHostedDomainsAvailable(ctx context.Context, plan *MigrationPlan, accountID *uuid.UUID) error {
	seen := map[string]struct{}{}
	check := func(name string) error {
		key := domainKey(name)
		if key == "" {
			return nil
		}
		if _, ok := seen[key]; ok {
			return nil
		}
		seen[key] = struct{}{}
		existing, err := im.domains.FindActiveByNames(ctx, []string{key})
		if err != nil {
			return fmt.Errorf("look up domain %q: %w", key, err)
		}
		for _, domain := range existing {
			if accountID == nil || domain.AccountID != *accountID {
				return fmt.Errorf("domain %q already belongs to account %s; remove it before importing", key, domain.AccountID)
			}
		}
		owner := uuid.Nil
		if accountID != nil {
			owner = *accountID
		}
		if err := im.names.CheckForeignParents(ctx, owner, key); err != nil {
			return fmt.Errorf("domain %q: %w", key, err)
		}
		return nil
	}
	if err := check(plan.MainDomain); err != nil {
		return err
	}
	for _, d := range plan.Domains {
		if err := check(d.Name); err != nil {
			return err
		}
	}
	return nil
}

func (im *Importer) importAccount(ctx context.Context, plan *MigrationPlan, opts ImportOptions, res *ImportResult, domainIDs map[string]uuid.UUID) (uuid.UUID, error) {
	if !opts.Apply {
		res.record("account", plan.Username, "create", "main domain "+plan.MainDomain)
		return uuid.Nil, nil
	}
	if opts.AccountID != nil {
		account, err := im.accounts.FindByID(ctx, *opts.AccountID)
		if err != nil {
			return uuid.Nil, fmt.Errorf("load import account: %w", err)
		}
		if account != nil {
			user, err := im.users.FindByID(ctx, account.UserID)
			if err != nil {
				return uuid.Nil, fmt.Errorf("load import user: %w", err)
			}
			if user == nil || user.Username != plan.Username || user.Status != models.StatusActive || user.Role != models.RoleAccount ||
				account.ResellerID != opts.ResellerID || domainKey(account.MainDomain) != plan.MainDomain || account.Status != models.StatusActive ||
				account.NodeID == nil || opts.NodeID == nil || *account.NodeID != *opts.NodeID {
				return uuid.Nil, fmt.Errorf("pinned account does not belong to this import")
			}
			if err := im.loadDomainIDs(ctx, account.ID, domainIDs); err != nil {
				return uuid.Nil, err
			}
			mainID, ok := domainIDs[domainKey(plan.MainDomain)]
			if !ok {
				return uuid.Nil, fmt.Errorf("import account has no main domain")
			}
			mainDomain, err := im.domains.FindByID(ctx, mainID)
			if err != nil {
				return uuid.Nil, err
			}
			if err := im.accountSvc.ProvisionAccount(ctx, account, user, mainDomain); err != nil {
				return uuid.Nil, err
			}
			res.AccountID = &account.ID
			res.record("account", plan.Username, "skip", "resumed this import's account")
			return account.ID, nil
		}
	}

	password, err := im.password("account", plan.Username)
	if err != nil {
		return uuid.Nil, fmt.Errorf("generate account password: %w", err)
	}
	account, user, err := im.accountSvc.CreateAccount(ctx, service.CreateAccountInput{
		AccountID:          opts.AccountID,
		Username:           plan.Username,
		Email:              firstNonEmpty(plan.ContactEmail, plan.Username+"@"+plan.MainDomain),
		Password:           password,
		DisplayName:        plan.Username,
		PlanID:             opts.PlanID,
		NodeID:             opts.NodeID,
		ResellerID:         opts.ResellerID,
		MainDomain:         plan.MainDomain,
		MainDomainVerified: ownershipVia(opts),
		AllowedNodeIDs:     opts.AllowedNodeIDs,
		NodeLocalDatabases: opts.AccountID != nil,
	})
	if err != nil {
		res.record("account", plan.Username, "error", err.Error())
		return uuid.Nil, fmt.Errorf("create account: %w", err)
	}
	res.AccountID = &account.ID
	res.record("account", plan.Username, "create", "main domain "+plan.MainDomain)
	res.Credentials = append(res.Credentials, Credential{Kind: "account", Identity: user.Username, Password: password})

	// CreateAccount also created the main domain; load it so mailboxes
	// on the apex resolve.
	if err := im.loadDomainIDs(ctx, account.ID, domainIDs); err != nil {
		res.record("domain", plan.MainDomain, "error", err.Error())
		return uuid.Nil, fmt.Errorf("load domains for account %s: %w", account.ID, err)
	}
	if _, ok := domainIDs[domainKey(plan.MainDomain)]; !ok {
		res.record("domain", plan.MainDomain, "error", "main domain was not created")
		return uuid.Nil, fmt.Errorf("main domain %q was not created", plan.MainDomain)
	}
	return account.ID, nil
}

func (im *Importer) importDomains(ctx context.Context, plan *MigrationPlan, accountID uuid.UUID, res *ImportResult, domainIDs map[string]uuid.UUID, verifiedVia string) {
	homePrefix := "/home/" + plan.Username
	for _, d := range plan.Domains {
		if d.Type == DomainMain {
			continue // created with the account
		}
		if d.Type == DomainSubdomain {
			continue // handled separately
		}
		key := domainKey(d.Name)
		if key == "" {
			res.record("domain", d.Name, "error", "empty domain name")
			continue
		}
		if id, ok := domainIDs[key]; ok {
			if im.credentials != nil {
				domain, err := im.domains.FindByID(ctx, id)
				if err != nil {
					res.record("domain", d.Name, "error", err.Error())
					continue
				}
				im.events.Emit(ctx, service.Event{Type: service.EventDomainCreated, AccountID: accountID, Domain: domain})
			}
			res.record("domain", d.Name, "skip", "already exists")
			continue
		}
		existing, err := im.domains.FindActiveByName(ctx, key)
		if err != nil {
			res.record("domain", d.Name, "error", err.Error())
			continue
		}
		if existing != nil {
			if existing.AccountID != accountID {
				res.record("domain", d.Name, "error", fmt.Sprintf("already belongs to account %s", existing.AccountID))
				continue
			}
			domainIDs[key] = existing.ID
			res.record("domain", d.Name, "skip", "already exists")
			continue
		}
		dom := &models.Domain{
			AccountID:    accountID,
			Name:         key,
			Type:         d.Type,
			DocumentRoot: docRootAbs(homePrefix, d.DocumentRoot),
			Status:       models.StatusActive,
			SSLEnabled:   true,
			// Recorded with the row, before its creation is pushed.
			OwnershipVerifiedVia: verifiedVia,
		}
		if err := im.limits.AddDomain(ctx, dom); err != nil {
			res.record("domain", d.Name, "error", err.Error())
			continue
		}
		domainIDs[key] = dom.ID
		im.events.Emit(ctx, service.Event{Type: service.EventDomainCreated, AccountID: accountID, Domain: dom})
		res.record("domain", d.Name, "create", string(d.Type))
	}
	// Linked once all domains exist, so a parked domain listed before its
	// site still finds it.
	if _, err := im.domains.LinkParkedByFolder(ctx, accountID); err != nil {
		res.record("domain", "*", "error", "link parked domains: "+err.Error())
	}
}

func (im *Importer) importSubdomains(ctx context.Context, plan *MigrationPlan, accountID uuid.UUID, res *ImportResult, domainIDs map[string]uuid.UUID) {
	homePrefix := "/home/" + plan.Username
	for _, d := range plan.Domains {
		if d.Type != DomainSubdomain {
			continue
		}
		fqdn := domainKey(d.Name)
		if fqdn == "" {
			res.record("subdomain", d.Name, "error", "empty subdomain name")
			continue
		}
		existingDomain, err := im.domains.FindActiveByName(ctx, fqdn)
		if err != nil {
			res.record("subdomain", d.Name, "error", err.Error())
			continue
		}
		if existingDomain != nil {
			if existingDomain.AccountID != accountID {
				res.record("subdomain", d.Name, "error", fmt.Sprintf("already belongs to account %s as a hosted domain", existingDomain.AccountID))
				continue
			}
			res.record("subdomain", d.Name, "skip", "already exists as hosted domain")
			continue
		}
		parent, prefix := matchParentDomain(fqdn, domainIDs)
		if parent == uuid.Nil {
			res.record("subdomain", d.Name, "error", "no parent domain found")
			continue
		}
		subs, err := im.subdomains.ListByDomain(ctx, parent)
		if err != nil {
			res.record("subdomain", d.Name, "error", err.Error())
			continue
		}
		already := false
		for _, s := range subs {
			if strings.EqualFold(s.Prefix, prefix) {
				if im.credentials != nil {
					im.events.Emit(ctx, service.Event{Type: service.EventSubdomainCreated, AccountID: accountID, Subdomain: &s})
				}
				already = true
				break
			}
		}
		if already {
			res.record("subdomain", d.Name, "skip", "already exists")
			continue
		}
		sub := &models.Subdomain{
			DomainID:     parent,
			AccountID:    accountID,
			Prefix:       prefix,
			DocumentRoot: docRootAbs(homePrefix, d.DocumentRoot),
			Status:       models.StatusActive,
		}
		if err := im.limits.AddSubdomain(ctx, sub); err != nil {
			res.record("subdomain", d.Name, "error", err.Error())
			continue
		}
		im.events.Emit(ctx, service.Event{Type: service.EventSubdomainCreated, AccountID: accountID, Subdomain: sub})
		res.record("subdomain", d.Name, "create", "")
	}
}

func (im *Importer) importDatabases(ctx context.Context, plan *MigrationPlan, accountID uuid.UUID, res *ImportResult) {
	existing, err := im.databases.ListByAccount(ctx, accountID)
	if err != nil {
		res.record("database", "*", "error", err.Error())
		return
	}
	have := map[string]bool{}
	ownerUsers := map[string]bool{}
	dbIDByName := map[string]uuid.UUID{}
	for _, db := range existing {
		have[db.Name] = true
		dbIDByName[db.Name] = db.ID
		if db.Username != "" {
			ownerUsers[db.Username] = true
		}
	}
	for _, d := range plan.Databases {
		if have[d.Name] {
			if im.credentials != nil {
				password, err := im.password("database", d.Name)
				if err != nil {
					res.record("database", d.Name, "error", err.Error())
					continue
				}
				for _, database := range existing {
					if database.Name == d.Name {
						im.events.Emit(ctx, service.Event{Type: service.EventDatabaseCreated, AccountID: accountID, Database: &database, DatabasePassword: password})
					}
				}
			}
			res.record("database", d.Name, "skip", "already exists")
			continue
		}
		if err := dbident.Validate(d.Engine, d.Name); err != nil {
			res.record("database", d.Name, "error", "invalid database name: "+err.Error())
			continue
		}
		password, err := im.password("database", d.Name)
		if err != nil {
			res.record("database", d.Name, "error", err.Error())
			continue
		}
		db := &models.Database{AccountID: accountID, Name: d.Name, Engine: d.Engine, Username: d.Name}
		if err := im.limits.AddDatabase(ctx, db); err != nil {
			res.record("database", d.Name, "error", err.Error())
			continue
		}
		have[d.Name] = true
		dbIDByName[d.Name] = db.ID
		ownerUsers[db.Username] = true
		im.events.Emit(ctx, service.Event{Type: service.EventDatabaseCreated, AccountID: accountID, Database: db, DatabasePassword: password})
		res.record("database", d.Name, "create", d.Engine)
		res.Credentials = append(res.Credentials, Credential{Kind: "database", Identity: d.Name, Password: password})
	}

	existingUsers, err := im.dbUsers.ListByAccount(ctx, accountID)
	if err != nil {
		res.record("database_user", "*", "error", err.Error())
		return
	}
	// userIDByName tracks separate database-user rows (not database
	// owners) so grants can attach to the right user id.
	userIDByName := map[string]uuid.UUID{}
	for _, u := range existingUsers {
		userIDByName[u.Username] = u.ID
	}
	for _, entry := range plan.DatabaseUsers {
		name := entry.Username
		if _, ok := userIDByName[name]; ok {
			if im.credentials != nil {
				password, err := im.password("database_user", name)
				if err != nil {
					res.record("database_user", name, "error", err.Error())
					continue
				}
				for _, user := range existingUsers {
					if user.Username == name {
						im.events.Emit(ctx, service.Event{Type: service.EventDatabaseUserCreated, AccountID: accountID, DatabaseUser: &user, DatabaseUserPassword: password})
					}
				}
			}
			res.record("database_user", name, "skip", "already exists")
			continue
		}
		if ownerUsers[name] {
			res.record("database_user", name, "skip", "already exists as database owner")
			continue
		}
		if err := dbident.Validate(importedUserEngine, name); err != nil {
			res.record("database_user", name, "error", "invalid database user name: "+err.Error())
			continue
		}
		password, err := im.password("database_user", name)
		if err != nil {
			res.record("database_user", name, "error", err.Error())
			continue
		}
		user := &models.DatabaseUser{AccountID: accountID, Engine: importedUserEngine, Username: name}
		if err := im.limits.AddDatabaseUser(ctx, user); err != nil {
			res.record("database_user", name, "error", err.Error())
			continue
		}
		userIDByName[name] = user.ID
		im.events.Emit(ctx, service.Event{Type: service.EventDatabaseUserCreated, AccountID: accountID, DatabaseUser: user, DatabaseUserPassword: password})
		res.record("database_user", name, "create", "")
		res.Credentials = append(res.Credentials, Credential{Kind: "database_user", Identity: name, Password: password})
	}

	im.applyDatabaseGrants(ctx, plan, accountID, dbIDByName, userIDByName, ownerUsers, res)
}

// applyDatabaseGrants grants each parsed database user ALL privileges on
// the databases the cPanel GRANT statements named, attaching them to the
// imported database-user row and pushing the change to the agent. Owners
// (whose privileges are implicit) and grants on databases that were not
// imported are skipped.
func (im *Importer) applyDatabaseGrants(ctx context.Context, plan *MigrationPlan, accountID uuid.UUID, dbIDByName, userIDByName map[string]uuid.UUID, ownerUsers map[string]bool, res *ImportResult) {
	for _, entry := range plan.DatabaseUsers {
		if ownerUsers[entry.Username] {
			continue
		}
		userID, ok := userIDByName[entry.Username]
		if !ok {
			continue
		}
		grants := make([]models.DatabaseGrant, 0, len(entry.Databases))
		for _, dbName := range entry.Databases {
			dbID, ok := dbIDByName[dbName]
			if !ok {
				res.warn(fmt.Sprintf("database user %q grant on %q skipped: database not imported", entry.Username, dbName))
				continue
			}
			grants = append(grants, models.DatabaseGrant{DatabaseID: dbID, DatabaseName: dbName, Privileges: []string{"ALL"}})
		}
		if len(grants) == 0 {
			continue
		}
		if err := im.dbUsers.SetGrants(ctx, userID, grants); err != nil {
			res.record("grant", entry.Username, "error", err.Error())
			continue
		}
		user := &models.DatabaseUser{ID: userID, AccountID: accountID, Engine: importedUserEngine, Username: entry.Username, Grants: grants}
		im.events.Emit(ctx, service.Event{Type: service.EventDatabaseUserUpdated, AccountID: accountID, DatabaseUser: user})
		res.record("grant", entry.Username, "create", grantSummary(grants))
	}
}

func grantSummary(grants []models.DatabaseGrant) string {
	names := make([]string, 0, len(grants))
	for _, g := range grants {
		names = append(names, g.DatabaseName)
	}
	return strings.Join(names, ", ")
}

func (im *Importer) importMailboxes(ctx context.Context, plan *MigrationPlan, accountID uuid.UUID, res *ImportResult, domainIDs map[string]uuid.UUID) {
	for _, e := range plan.EmailAccounts {
		local, domain, ok := importMailboxAddress(e.Address)
		if !ok {
			skipUnsupportedMailbox(res, e.Address)
			continue
		}
		domainID, ok := domainIDs[domain]
		if !ok {
			res.record("email", e.Address, "error", "domain "+domain+" not imported")
			continue
		}
		boxes, err := im.emails.ListByDomain(ctx, domainID)
		if err != nil {
			res.record("email", e.Address, "error", err.Error())
			continue
		}
		dup := false
		for _, b := range boxes {
			if strings.EqualFold(b.LocalPart, local) {
				if im.credentials != nil {
					im.events.Emit(ctx, service.Event{Type: service.EventEmailCreated, AccountID: accountID, Email: &b})
				}
				dup = true
				break
			}
		}
		if dup {
			res.record("email", e.Address, "skip", "already exists")
			continue
		}
		password, err := im.password("email", e.Address)
		if err != nil {
			res.record("email", e.Address, "error", err.Error())
			continue
		}
		hash, err := auth.HashPassword(password)
		if err != nil {
			res.record("email", e.Address, "error", err.Error())
			continue
		}
		box := &models.EmailAccount{
			AccountID:    accountID,
			DomainID:     domainID,
			LocalPart:    local,
			PasswordHash: hash,
			QuotaMB:      e.QuotaMB,
			Status:       models.StatusActive,
		}
		if err := im.limits.AddEmailAccount(ctx, box); err != nil {
			res.record("email", e.Address, "error", err.Error())
			continue
		}
		im.events.Emit(ctx, service.Event{Type: service.EventEmailCreated, AccountID: accountID, Email: box})
		res.record("email", e.Address, "create", "")
		res.Credentials = append(res.Credentials, Credential{Kind: "email", Identity: e.Address, Password: password})
	}
}

func (im *Importer) importForwarders(ctx context.Context, plan *MigrationPlan, accountID uuid.UUID, res *ImportResult, domainIDs map[string]uuid.UUID) {
	for _, f := range plan.Forwarders {
		source, domain, destinations, ok := checkImportForwarder(res, f)
		if !ok {
			continue
		}
		domainID, ok := domainIDs[domain]
		if !ok {
			res.record("forwarder", f.Source, "error", "domain "+domain+" not imported")
			continue
		}
		existing, err := im.forwarders.ListByDomain(ctx, domainID)
		if err != nil {
			res.record("forwarder", f.Source, "error", err.Error())
			continue
		}
		im.importForwarderDestinations(ctx, accountID, domainID, source, destinations, existing, res)
	}
}

func (im *Importer) importForwarderDestinations(ctx context.Context, accountID, domainID uuid.UUID, source string, destinations []string, existing []models.EmailForwarder, res *ImportResult) {
	var creates, duplicates []models.EmailForwarder
	for _, destination := range destinations {
		found := false
		for _, e := range existing {
			// Remote local parts can be case-sensitive; only domains fold case.
			if strings.EqualFold(e.Source, source) && canonicalAddressDomain(e.Destination) == destination {
				duplicates = append(duplicates, e)
				found = true
				break
			}
		}
		if !found {
			creates = append(creates, models.EmailForwarder{AccountID: accountID, DomainID: domainID, Source: source, Destination: destination})
		}
	}
	if len(creates) > 0 {
		if err := im.limits.AddEmailForwarders(ctx, accountID, creates); err != nil {
			res.record("forwarder", source+" -> "+strings.Join(destinations, ", "), "error", err.Error())
			return
		}
	}
	// Even retry pushes wait until every missing recipient has committed.
	for _, fwd := range duplicates {
		if im.credentials != nil {
			im.events.Emit(ctx, service.Event{Type: service.EventEmailForwarderCreated, AccountID: accountID, Forwarder: &fwd})
		}
		res.record("forwarder", source+" -> "+fwd.Destination, "skip", "already exists")
	}
	for _, fwd := range creates {
		im.events.Emit(ctx, service.Event{Type: service.EventEmailForwarderCreated, AccountID: accountID, Forwarder: &fwd})
		res.record("forwarder", source+" -> "+fwd.Destination, "create", "")
	}
}

// importDNS recreates the cPanel zone's records on the matching imported
// domain, skipping records the panel manages itself (SOA, apex NS, the
// mail stack's MX/SPF/DKIM/DMARC/mail.<domain>, and ACME challenges) so
// the migration does not fight the panel's own DNS automation.
func (im *Importer) importDNS(ctx context.Context, plan *MigrationPlan, accountID uuid.UUID, res *ImportResult, domainIDs map[string]uuid.UUID) {
	byZone := map[string][]DNSRecordEntry{}
	order := []string{}
	for _, rec := range plan.DNSRecords {
		key := domainKey(rec.Zone)
		if key == "" {
			continue
		}
		if _, seen := byZone[key]; !seen {
			order = append(order, key)
		}
		rec.Name = service.DNSOwnerName(rec.Name)
		rec.Zone = key
		byZone[key] = append(byZone[key], rec)
	}
	for _, zoneName := range order {
		domID, ok := domainIDs[zoneName]
		if !ok {
			res.record("dns_zone", zoneName, "skip", "domain not imported")
			continue
		}
		zone, err := im.zoneCreator.EnsureZone(ctx, &models.Domain{ID: domID, Name: zoneName})
		if err != nil {
			res.record("dns_zone", zoneName, "error", err.Error())
			continue
		}
		existing, err := im.dnsRecords.ListByZone(ctx, zone.ID)
		if err != nil {
			res.record("dns_zone", zoneName, "error", err.Error())
			continue
		}
		nameservers, err := service.FleetNameserverOwners(ctx, im.dnsRecords.Query(), zoneName)
		if err != nil {
			res.record("dns_zone", zoneName, "error", err.Error())
			continue
		}
		changed := false
		for _, rec := range byZone[zoneName] {
			label := rec.Type + " " + rec.Name
			if service.IsNameserverRecord(nameservers, rec.Name, zoneName) {
				res.record("dns", label, "skip", "nameserver address is panel-managed")
				continue
			}
			if reason, skip := skipImportedDNSRecord(rec); skip {
				res.record("dns", label, "skip", reason)
				continue
			}
			idx, exists := matchingDNSRecord(existing, rec)
			if strings.EqualFold(rec.Type, "CAA") && (!exists || existing[idx].Managed) {
				// An earlier apex record may have removed the matching panel row.
				// Claim it if still present, or insert the tenant's copy.
				row := models.DnsRecord{ZoneID: zone.ID, Type: "CAA", Name: rec.Name, Content: rec.Content, TTL: rec.TTL, Priority: rec.Priority}
				if err := im.caa.CreateTenantRecord(ctx, &row); err != nil {
					res.record("dns", label, "error", err.Error())
					continue
				}
				if exists {
					existing[idx] = row
				} else {
					existing = append(existing, row)
				}
				changed = true
				res.record("dns", label, "create", rec.Content)
				continue
			}
			if exists {
				if existing[idx].TTL == rec.TTL {
					res.record("dns", label, "skip", "already exists")
					continue
				}
				updated := existing[idx]
				updated.TTL = rec.TTL
				if err := im.dnsRecords.Update(ctx, &updated); err != nil {
					res.record("dns", label, "error", err.Error())
					continue
				}
				existing[idx] = updated
				changed = true
				res.record("dns", label, "update", fmt.Sprintf("ttl %d", rec.TTL))
				continue
			}
			row := &models.DnsRecord{ZoneID: zone.ID, Type: rec.Type, Name: rec.Name, Content: rec.Content, TTL: rec.TTL, Priority: rec.Priority}
			if err := im.dnsRecords.Create(ctx, row); err != nil {
				res.record("dns", label, "error", err.Error())
				continue
			}
			existing = append(existing, *row)
			changed = true
			res.record("dns", label, "create", rec.Content)
		}
		_, caaChanged, err := im.caa.Reconcile(ctx, zone.ID)
		if err != nil {
			res.record("dns_zone", zoneName, "error", err.Error())
			continue
		}
		if !changed && !caaChanged && im.credentials == nil {
			continue
		}
		if err := im.dnsZones.IncrementSerial(ctx, zone.ID); err != nil {
			res.warn("increment DNS serial for " + zoneName + ": " + err.Error())
		}
		if dom, err := im.domains.FindByID(ctx, domID); err == nil && dom != nil {
			im.events.Emit(ctx, service.Event{Type: service.EventDomainDnsChanged, AccountID: accountID, Domain: dom})
		}
	}
}

// skipImportedDNSRecord reports records the panel generates itself, so
// the importer does not duplicate or fight the panel's DNS automation.
func skipImportedDNSRecord(rec DNSRecordEntry) (string, bool) {
	name := importedDNSRecordName(rec.Name, rec.Zone)
	if name == "_acme-challenge" || strings.HasPrefix(name, "_acme-challenge.") {
		return "ACME challenge is provisioner-managed", true
	}
	switch strings.ToUpper(strings.TrimSpace(rec.Type)) {
	case "SOA":
		return "zone SOA is panel-managed", true
	case "NS":
		if name == "@" {
			return "apex nameservers are panel-managed", true
		}
	case "MX":
		return "mail routing is panel-managed", true
	case "A", "AAAA":
		if name == "mail" {
			return "mail host is panel-managed", true
		}
	case "TXT":
		if name == "_dmarc" || strings.HasSuffix(name, "._domainkey") {
			return "mail policy record is panel-managed", true
		}
		if name == "@" && txtStartsWithSPF(rec.Content) {
			return "SPF is panel-managed", true
		}
	}
	// The node refuses a whole zone over one record it cannot read.
	row := models.DnsRecord{Type: rec.Type, Name: "@", Content: rec.Content, TTL: rec.TTL, Priority: rec.Priority}
	if name != "@" {
		row.Name = name + "." + rec.Zone + "."
	}
	if err := service.NormalizeDNSRecord(&row, rec.Zone); err != nil {
		return "invalid " + rec.Type + " record: " + err.Error(), true
	}
	return "", false
}

func importedDNSRecordName(name, zone string) string {
	name = service.DNSOwnerName(name)
	if !strings.HasSuffix(name, ".") {
		return name
	}
	name = strings.TrimSuffix(name, ".")
	zone = domainKey(zone)
	if zone == "" || name == "@" {
		return name
	}
	if name == zone {
		return "@"
	}
	if strings.HasSuffix(name, "."+zone) {
		return strings.TrimSuffix(name, "."+zone)
	}
	return name
}

func txtStartsWithSPF(content string) bool {
	value := strings.ToLower(strings.TrimSpace(content))
	value = strings.TrimLeft(value, `"`)
	value = strings.TrimSpace(value)
	if !strings.HasPrefix(value, "v=spf1") {
		return false
	}
	if len(value) == len("v=spf1") {
		return true
	}
	next := value[len("v=spf1")]
	return next == '"' || next == ' ' || next == '\t'
}

func matchingDNSRecord(existing []models.DnsRecord, rec DNSRecordEntry) (int, bool) {
	for i, e := range existing {
		if strings.EqualFold(e.Type, rec.Type) && importedDNSRecordName(e.Name, rec.Zone) == importedDNSRecordName(rec.Name, rec.Zone) &&
			e.Content == rec.Content && e.Priority == rec.Priority {
			return i, true
		}
	}
	return 0, false
}

// planResources records the create actions a dry-run would perform,
// without resolving domain IDs or mutating anything. Names the apply would
// refuse are reported as errors here too, and grants only name databases the
// apply would create.
func (im *Importer) planResources(plan *MigrationPlan, res *ImportResult) {
	for _, d := range plan.Domains {
		if d.Type == DomainMain {
			continue
		}
		kind := "domain"
		if d.Type == DomainSubdomain {
			kind = "subdomain"
		}
		res.record(kind, d.Name, "create", string(d.Type))
	}
	dbNames := make(map[string]bool, len(plan.Databases))
	for _, d := range plan.Databases {
		if err := dbident.Validate(d.Engine, d.Name); err != nil {
			res.record("database", d.Name, "error", "invalid database name: "+err.Error())
			continue
		}
		dbNames[d.Name] = true
		res.record("database", d.Name, "create", d.Engine)
	}
	for _, u := range plan.DatabaseUsers {
		if dbNames[u.Username] {
			res.record("database_user", u.Username, "skip", "already exists as database owner")
			continue
		}
		if err := dbident.Validate(importedUserEngine, u.Username); err != nil {
			res.record("database_user", u.Username, "error", "invalid database user name: "+err.Error())
			continue
		}
		res.record("database_user", u.Username, "create", "")
		grantedDatabases := importedGrantDatabases(u, dbNames, res)
		if len(grantedDatabases) > 0 {
			res.record("grant", u.Username, "create", strings.Join(grantedDatabases, ", "))
		}
	}
	for _, e := range plan.EmailAccounts {
		if _, _, ok := importMailboxAddress(e.Address); !ok {
			skipUnsupportedMailbox(res, e.Address)
			continue
		}
		res.record("email", e.Address, "create", "")
	}
	for _, f := range plan.Forwarders {
		source, _, destinations, ok := checkImportForwarder(res, f)
		if !ok {
			continue
		}
		for _, destination := range destinations {
			res.record("forwarder", source+" -> "+destination, "create", "")
		}
	}
	for _, rec := range plan.DNSRecords {
		if reason, skip := skipImportedDNSRecord(rec); skip {
			res.record("dns", rec.Type+" "+rec.Name, "skip", reason)
			continue
		}
		res.record("dns", rec.Type+" "+rec.Name, "create", rec.Content)
	}
	planHtaccessRules(plan, res)
}

func importedGrantDatabases(user DatabaseUserEntry, dbNames map[string]bool, res *ImportResult) []string {
	grantedDatabases := make([]string, 0, len(user.Databases))
	for _, dbName := range user.Databases {
		if !dbNames[dbName] {
			res.warn(fmt.Sprintf("database user %q grant on %q skipped: database not imported", user.Username, dbName))
			continue
		}
		grantedDatabases = append(grantedDatabases, dbName)
	}
	return grantedDatabases
}

func (im *Importer) loadDomainIDs(ctx context.Context, accountID uuid.UUID, domainIDs map[string]uuid.UUID) error {
	doms, err := im.domains.ListByAccount(ctx, accountID)
	if err != nil {
		return err
	}
	for _, d := range doms {
		domainIDs[domainKey(d.Name)] = d.ID
	}
	return nil
}

// matchParentDomain finds the hosted domain that is the longest suffix
// of an FQDN and returns its ID plus the leading label(s) as the
// subdomain prefix. "shop.example.com" under "example.com" -> prefix
// "shop".
func matchParentDomain(fqdn string, domainIDs map[string]uuid.UUID) (uuid.UUID, string) {
	fqdn = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(fqdn), "."))
	parents := make([]string, 0, len(domainIDs))
	for name := range domainIDs {
		parents = append(parents, name)
	}
	// Longest parent first so shop.blog.example.com prefers blog.example.com.
	sort.Slice(parents, func(i, j int) bool { return len(parents[i]) > len(parents[j]) })
	for _, p := range parents {
		if fqdn == p {
			continue
		}
		if strings.HasSuffix(fqdn, "."+p) {
			return domainIDs[p], strings.TrimSuffix(fqdn, "."+p)
		}
	}
	return uuid.Nil, ""
}

func docRootAbs(homePrefix, rel string) string {
	rel = strings.TrimSpace(rel)
	if rel == "" {
		return homePrefix + "/public_html"
	}
	if strings.HasPrefix(rel, "/") {
		return rel
	}
	return homePrefix + "/" + rel
}

// Mailboxes and forwarders in a cPanel archive are written by whoever owned
// the source account. They are held to the same address rules as the
// account API; an entry that does not meet them is skipped and reported on
// its own, the way forwarders to pipes and :blackhole: are, so one entry
// neither fails the migration nor reaches the node.
const unsupportedAddressDetail = "unsupported address: the local part may use only letters, digits, and . _ - + =, and the domain must be a host name"

// importMailboxAddress returns the canonical local part and domain of a
// cPanel mailbox address.
func importMailboxAddress(addr string) (local, domain string, ok bool) {
	return models.ParseEmailAddress(strings.ToLower(canonicalAddressDomain(addr)))
}

// canonicalAddressDomain rewrites the address domain to the
// canonical form (A-labels, no trailing dot) before the address rules
// run. Preserve the local part's case for remote forwarder destinations.
func canonicalAddressDomain(addr string) string {
	addr = strings.TrimSpace(addr)
	at := strings.LastIndexByte(addr, '@')
	if at < 0 {
		return addr
	}
	return addr[:at+1] + domainKey(addr[at+1:])
}

func skipUnsupportedMailbox(res *ImportResult, addr string) {
	res.record("email", strconv.Quote(addr), "skip", unsupportedAddressDetail)
	res.warn(fmt.Sprintf("mailbox %q was skipped: %s", addr, unsupportedAddressDetail))
}

// checkImportForwarder validates one cPanel forwarder entry and returns its
// canonical source, the source domain, and the addresses it delivers to.
// An entry that cannot be imported is recorded before returning false.
func checkImportForwarder(res *ImportResult, f ForwarderEntry) (source, domain string, destinations []string, ok bool) {
	name := strconv.Quote(f.Source + " -> " + f.Destination)
	source, domain, ok = forwarderSourceDomain(f.Source)
	if !ok {
		res.record("forwarder", name, "skip", "source "+unsupportedAddressDetail)
		res.warn(fmt.Sprintf("forwarder %s was skipped: source %s", name, unsupportedAddressDetail))
		return "", "", nil, false
	}
	destinations, special, err := forwarderDestinations(f.Destination)
	if special {
		res.record("forwarder", name, "skip", "unsupported destination")
		res.warn("forwarder " + name + " was skipped: only email-address destinations are supported")
		return "", "", nil, false
	}
	if err != nil {
		res.record("forwarder", name, "skip", "destination "+err.Error())
		res.warn(fmt.Sprintf("forwarder %s was skipped: destination %s", name, err.Error()))
		return "", "", nil, false
	}
	// The agent keeps one forwarder per source and destination, so a list
	// becomes one row per address.
	return source, domain, destinations, true
}

// forwarderSourceDomain returns the canonical source of a cPanel forwarder,
// a full address or the "@domain" catch-all, and its domain.
func forwarderSourceDomain(source string) (normalized, domain string, ok bool) {
	source = strings.ToLower(canonicalAddressDomain(source))
	if domain, found := strings.CutPrefix(source, "@"); found {
		return source, domain, models.ValidEmailDomain(domain)
	}
	local, domain, ok := models.ParseEmailAddress(source)
	if !ok {
		return "", "", false
	}
	return local + "@" + domain, domain, true
}

// forwarderDestinations splits a cPanel forwarder target into the addresses
// it delivers to. cPanel keeps several destinations of one source as a
// comma-separated list. special reports a target that is not an address
// list, such as a pipe, a file, a local user, :blackhole:, or :fail:, which
// the panel cannot recreate; such a target is never split, so an address
// inside a command line cannot become a forwarder.
func forwarderDestinations(target string) (addresses []string, special bool, err error) {
	target = strings.TrimSpace(target)
	if target == "" || strings.ContainsAny(target[:1], `|:/"`) {
		return nil, true, nil
	}
	parts := strings.Split(target, ",")
	for _, part := range parts {
		if part = strings.TrimSpace(part); part != "" && !strings.Contains(part, "@") {
			return nil, true, nil
		}
	}
	seen := make(map[string]struct{}, len(parts))
	for _, part := range parts {
		part = canonicalAddressDomain(part)
		local, domain, ok := models.ParseEmailAddress(part)
		if !ok {
			return nil, false, errors.New(unsupportedAddressDetail)
		}
		key := local + "@" + domain
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		addresses = append(addresses, part)
	}
	return addresses, false, nil
}

// Transfer retries use names already owned by the destination tenant. New
// imports use dbident.Validate directly and retain the stricter creation rules.
func validSQLIdentifier(engine, name string) bool {
	return dbident.ValidateExistingDatabase(engine, name) == nil
}

// domainKey is the name a backup domain is stored and matched under: its
// canonical form (lower case, IDNA A-labels) when it has one.
func domainKey(name string) string {
	if canonical, err := domainname.Normalize(name); err == nil {
		return canonical
	}
	return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(name), "."))
}

func generatePassword() (string, error) {
	b := make([]byte, 18)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func (im *Importer) password(kind, identity string) (string, error) {
	if im.credentials == nil {
		return im.genPassword()
	}
	for _, credential := range im.credentials {
		if credential.Kind == kind && credential.Identity == identity && credential.Password != "" {
			return credential.Password, nil
		}
	}
	return "", fmt.Errorf("missing prepared %s credential for %q", kind, identity)
}
