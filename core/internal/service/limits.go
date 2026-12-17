package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/domainname"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// LimitChecker enforces plan limits on account resources.
// It resolves effective limits by checking override values first, then plan defaults.
type LimitChecker struct {
	db       *sql.DB
	accounts *repo.AccountRepo
	plans    *repo.PlanRepo
	// zones checks that a new domain's zone fits the DNS cluster.
	zones *ClusterSnapshotBuilder
}

func NewLimitChecker(db *sql.DB) *LimitChecker {
	return &LimitChecker{
		db:       db,
		accounts: repo.NewAccountRepo(db),
		plans:    repo.NewPlanRepo(db),
		zones:    NewClusterSnapshotBuilder(nil),
	}
}

// ErrLimitGuard marks a failure of the transaction that enforces a count
// limit around an insert: locking the account, reading its limits, counting,
// or committing. Errors from the insert itself are returned unwrapped so
// callers keep their own mapping for them.
var ErrLimitGuard = errors.New("plan limit guard failed")

// LimitError reports that an account already holds as many of a resource as
// its plan allows.
type LimitError struct {
	Resource string
	Count    int
	Limit    int
}

func (e *LimitError) Error() string {
	return fmt.Sprintf("%s limit reached (%d/%d)", e.Resource, e.Count, e.Limit)
}

// countLimit pairs a limit key with the label used in its LimitError and
// the count it caps, read inside the guarding transaction.
type countLimit struct {
	key   string
	label string
	count func(ctx context.Context, tx *sql.Tx, accountID uuid.UUID) (int, error)
}

var (
	siteLimit = countLimit{"max_domains", "site", func(ctx context.Context, tx *sql.Tx, id uuid.UUID) (int, error) {
		var count int
		err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM domains WHERE account_id=$1 AND type <> 'parked' AND status <> 'deleted'", id).Scan(&count)
		return count, err
	}}
	domainLimit = countLimit{"max_domains", "domain", func(ctx context.Context, tx *sql.Tx, id uuid.UUID) (int, error) {
		return repo.NewDomainRepo(tx).CountByAccount(ctx, id)
	}}
	parkedDomainLimit = countLimit{"max_parked_domains", "parked domain", func(ctx context.Context, tx *sql.Tx, id uuid.UUID) (int, error) {
		return repo.NewDomainRepo(tx).CountByAccountAndType(ctx, id, models.DomainTypeParked)
	}}
	subdomainLimit = countLimit{"max_subdomains", "subdomain", func(ctx context.Context, tx *sql.Tx, id uuid.UUID) (int, error) {
		return repo.NewSubdomainRepo(tx).CountByAccount(ctx, id)
	}}
	emailAccountLimit = countLimit{"max_email_accounts", "email account", func(ctx context.Context, tx *sql.Tx, id uuid.UUID) (int, error) {
		return repo.NewEmailAccountRepo(tx).CountByAccount(ctx, id)
	}}
	emailForwarderLimit = countLimit{"max_email_forwarders", "email forwarder", func(ctx context.Context, tx *sql.Tx, id uuid.UUID) (int, error) {
		return repo.NewEmailForwarderRepo(tx).CountByAccount(ctx, id)
	}}
	databaseLimit = countLimit{"max_databases", "database", func(ctx context.Context, tx *sql.Tx, id uuid.UUID) (int, error) {
		return repo.NewDatabaseRepo(tx).CountByAccount(ctx, id)
	}}
	databaseUserLimit = countLimit{"max_database_users", "database user", func(ctx context.Context, tx *sql.Tx, id uuid.UUID) (int, error) {
		return repo.NewDatabaseUserRepo(tx).CountByAccount(ctx, id)
	}}
)

// AddDomain inserts d unless the account is at its domain limit, or at its
// parked-domain limit when d is parked. It also refuses, before anything
// commits, a name whose earlier zone removal is unconfirmed
// (ErrZoneDeletionPending), a zone that would not fit in the DNS
// cluster (ErrDNSClusterCapacity) and a name too long to serve as a zone
// (ErrDomainNameTooLong).
func (c *LimitChecker) AddDomain(ctx context.Context, d *models.Domain) error {
	d.Name = domainname.LookupNames([]string{d.Name})[0]
	if err := domainname.CheckZoneName(d.Name); err != nil {
		return err
	}
	limits := []countLimit{domainLimit}
	if d.Type == models.DomainTypeParked {
		limits = append(limits, parkedDomainLimit)
	}
	// The DNS fleet lock comes before the account row lock.
	return c.lockAccount(ctx, d.AccountID, true, func(tx *sql.Tx, account *models.Account) error {
		if account.Kind == models.KindStatic {
			return AddStaticSite(ctx, tx, account, d, models.StaticSPAModeAuto)
		}
		if err := checkCountLimits(ctx, tx, account, limits); err != nil {
			return err
		}
		if err := repo.NewDomainRepo(tx).Create(ctx, d); err != nil {
			return err
		}
		creator := NewZoneCreator(c.db)
		creator.snapshots = c.zones
		_, err := creator.ensureZoneTx(ctx, tx, d)
		// Domains may exist before the operator configures nameservers;
		// the fleet-setting hook backfills their zones later.
		if errors.Is(err, ErrFleetNameserversUnset) {
			return nil
		}
		return err
	})
}

// AddStaticSite admits a new site under the fleet and account locks. Aliases
// are counted separately by the name service.
func AddStaticSite(ctx context.Context, tx *sql.Tx, account *models.Account, d *models.Domain, mode string) error {
	if account.Kind != models.KindStatic || d.AccountID != account.ID {
		return ErrNotOnStatic
	}
	if err := checkCountLimits(ctx, tx, account, []countLimit{siteLimit}); err != nil {
		return err
	}
	if err := checkStaticUsage(account); err != nil {
		return err
	}
	return insertStaticDomain(ctx, tx, d, mode)
}

func checkStaticUsage(a *models.Account) error {
	if cap := a.OverrideDiskSpaceMB; cap != nil && *cap > 0 && a.DiskUsedMB > *cap {
		return &LimitError{Resource: "disk", Count: int(a.DiskUsedMB), Limit: int(*cap)}
	}
	if cap := a.OverrideBandwidthMB; cap != nil && *cap > 0 && a.BandwidthUsedMB > *cap {
		return &LimitError{Resource: "bandwidth", Count: int(a.BandwidthUsedMB), Limit: int(*cap)}
	}
	return nil
}

// CheckStaticDeployLimits runs under the account lock. A full plan still
// permits publishing to existing sites unless usage exceeds a lowered cap.
func CheckStaticDeployLimits(ctx context.Context, tx *sql.Tx, a *models.Account) error {
	if a.Kind != models.KindStatic {
		return nil
	}
	if err := checkStaticUsage(a); err != nil {
		return err
	}
	if cap := a.OverrideMaxDomains; cap != nil && *cap > 0 {
		n, err := siteLimit.count(ctx, tx, a.ID)
		if err != nil {
			return err
		}
		if n > *cap {
			return &LimitError{Resource: "site", Count: n, Limit: *cap}
		}
	}
	return nil
}

// AddSubdomain inserts s unless the account is at its subdomain limit.
func (c *LimitChecker) AddSubdomain(ctx context.Context, s *models.Subdomain) error {
	return c.createWithinLimits(ctx, s.AccountID, []countLimit{subdomainLimit}, func(tx *sql.Tx) error {
		return repo.NewSubdomainRepo(tx).Create(ctx, s)
	})
}

// AddEmailAccount inserts e unless the account is at its mailbox limit.
func (c *LimitChecker) AddEmailAccount(ctx context.Context, e *models.EmailAccount) error {
	return c.createWithinLimits(ctx, e.AccountID, []countLimit{emailAccountLimit}, func(tx *sql.Tx) error {
		return repo.NewEmailAccountRepo(tx).Create(ctx, e)
	})
}

// AddEmailForwarder inserts f unless the account is at its forwarder limit.
func (c *LimitChecker) AddEmailForwarder(ctx context.Context, f *models.EmailForwarder) error {
	return c.createWithinLimits(ctx, f.AccountID, []countLimit{emailForwarderLimit}, func(tx *sql.Tx) error {
		return repo.NewEmailForwarderRepo(tx).Create(ctx, f)
	})
}

// AddEmailForwarders inserts a destination list atomically under the account's
// count limit. A failed insert or limit check must not leave partial delivery.
// Every row belongs to accountID; generated fields are populated on success.
func (c *LimitChecker) AddEmailForwarders(ctx context.Context, accountID uuid.UUID, forwarders []models.EmailForwarder) error {
	return c.withAccountLock(ctx, accountID, func(tx *sql.Tx, account *models.Account) error {
		if account.Kind == models.KindStatic {
			return ErrNotOnStatic
		}
		for i := range forwarders {
			if err := checkCountLimits(ctx, tx, account, []countLimit{emailForwarderLimit}); err != nil {
				return err
			}
			forwarders[i].AccountID = accountID
			if err := repo.NewEmailForwarderRepo(tx).Create(ctx, &forwarders[i]); err != nil {
				return err
			}
		}
		return nil
	})
}

// AddDatabase inserts d unless the account is at its database limit. The
// database cluster capacity check runs in the same transaction.
func (c *LimitChecker) AddDatabase(ctx context.Context, d *models.Database) error {
	return c.createWithinLimits(ctx, d.AccountID, []countLimit{databaseLimit}, func(tx *sql.Tx) error {
		return repo.NewDatabaseRepo(tx).Create(ctx, d)
	})
}

// WithSharedDatabase reuses or creates the account's shared database and
// registers its install under one account lock. Holding the lock through use
// prevents a failed first install from removing a concurrent install's row.
func (c *LimitChecker) WithSharedDatabase(ctx context.Context, d *models.Database, use func(*sql.Tx) error) error {
	return c.withAccountLock(ctx, d.AccountID, func(tx *sql.Tx, account *models.Account) error {
		if account.Kind == models.KindStatic {
			return ErrNotOnStatic
		}
		databases := repo.NewDatabaseRepo(tx)
		rows, err := databases.ListByAccount(ctx, account.ID)
		if err != nil {
			return fmt.Errorf("look up shared database: %w", err)
		}
		for _, row := range rows {
			if row.InstallPath == "__shared__" {
				*d = row
				return use(tx)
			}
		}
		if err := checkCountLimits(ctx, tx, account, []countLimit{databaseLimit}); err != nil {
			return err
		}
		d.DomainID = nil
		d.InstallPath = "__shared__"
		if err := databases.Create(ctx, d); err != nil {
			return err
		}
		return use(tx)
	})
}

// ErrStaticSiteEnabled refuses an application on a domain with static
// hosting turned on: a deploy would move the domain's document root away
// from it.
var ErrStaticSiteEnabled = errors.New("static hosting is on for the domain")

// RefuseStaticSite returns ErrStaticSiteEnabled when domainID has static
// hosting turned on. An install calls it under the account lock in the
// transaction that inserts its row. Turning the feature on checks for
// installs and inserts its own row under the same lock, so the two cannot
// pass each other.
func RefuseStaticSite(ctx context.Context, db repo.DBTX, domainID uuid.UUID) error {
	site, err := repo.NewStaticSiteRepo(db).Find(ctx, domainID)
	if err != nil {
		return err
	}
	if site != nil {
		return ErrStaticSiteEnabled
	}
	return nil
}

// AddSiteDatabase is AddDatabase for an install at the domain d.DomainID
// itself, not on one of its subdomains: it also refuses a domain with
// static hosting turned on.
func (c *LimitChecker) AddSiteDatabase(ctx context.Context, d *models.Database) error {
	return c.createWithinLimits(ctx, d.AccountID, []countLimit{databaseLimit}, func(tx *sql.Tx) error {
		if err := RefuseStaticSite(ctx, tx, *d.DomainID); err != nil {
			return err
		}
		return repo.NewDatabaseRepo(tx).Create(ctx, d)
	})
}

// AddDatabaseUser inserts u unless the account is at its database user limit.
func (c *LimitChecker) AddDatabaseUser(ctx context.Context, u *models.DatabaseUser) error {
	return c.createWithinLimits(ctx, u.AccountID, []countLimit{databaseUserLimit}, func(tx *sql.Tx) error {
		return repo.NewDatabaseUserRepo(tx).Create(ctx, u)
	})
}

// createWithinLimits runs create in a transaction that first locks the
// account row, then checks each limit against a count taken under that
// lock. A concurrent create for the same account waits on the lock until
// this one commits, and its count then includes this row, so a burst of
// requests can never insert past the limit.
func (c *LimitChecker) createWithinLimits(ctx context.Context, accountID uuid.UUID, limits []countLimit, create func(tx *sql.Tx) error) error {
	return c.withAccountLock(ctx, accountID, func(tx *sql.Tx, account *models.Account) error {
		if account.Kind == models.KindStatic {
			return ErrNotOnStatic
		}
		if err := checkCountLimits(ctx, tx, account, limits); err != nil {
			return err
		}
		return create(tx)
	})
}

func (c *LimitChecker) withAccountLock(ctx context.Context, accountID uuid.UUID, fn func(*sql.Tx, *models.Account) error) error {
	return c.lockAccount(ctx, accountID, false, fn)
}

// WithAccountLock runs fn in a transaction that holds the account row lock
// every plan-limited create takes, and commits when fn returns nil. fn's
// error comes back unwrapped. fn must use only tx: a query through another
// connection could wait for a pool that waiting holders have filled.
func (c *LimitChecker) WithAccountLock(ctx context.Context, accountID uuid.UUID, fn func(*sql.Tx, *models.Account) error) error {
	return c.withAccountLock(ctx, accountID, fn)
}

// lockAccount is withAccountLock; with fleet set it takes the DNS fleet
// lock first.
func (c *LimitChecker) lockAccount(ctx context.Context, accountID uuid.UUID, fleet bool, fn func(*sql.Tx, *models.Account) error) error {
	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("%w: begin: %w", ErrLimitGuard, err)
	}
	defer func() {
		if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
			slog.ErrorContext(ctx, "roll back plan-limited create", "account_id", accountID, "error", err)
		}
	}()

	if fleet {
		if err := repo.LockDNSFleetActivation(ctx, tx); err != nil {
			return fmt.Errorf("%w: %w", ErrLimitGuard, err)
		}
	}
	account, err := repo.NewAccountRepo(tx).FindByIDForUpdate(ctx, accountID)
	if err != nil {
		return fmt.Errorf("%w: lock account %s: %w", ErrLimitGuard, accountID, err)
	}
	if account == nil {
		return fmt.Errorf("%w: account %s not found", ErrLimitGuard, accountID)
	}
	if err := fn(tx, account); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("%w: commit: %w", ErrLimitGuard, err)
	}
	return nil
}

func checkCountLimits(ctx context.Context, tx *sql.Tx, account *models.Account, limits []countLimit) error {
	plan, err := accountPlan(ctx, repo.NewPlanRepo(tx), account)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrLimitGuard, err)
	}
	for _, l := range limits {
		limit := limitFor(account, plan, l.key)
		if limit == 0 {
			continue // 0 = unlimited
		}
		count, err := l.count(ctx, tx, account.ID)
		if err != nil {
			return fmt.Errorf("%w: count %ss: %w", ErrLimitGuard, l.label, err)
		}
		if count >= limit {
			return &LimitError{Resource: l.label, Count: count, Limit: limit}
		}
	}
	return nil
}

// effectiveLimit resolves the effective limit for a resource by checking
// account overrides first, then falling back to the plan default.
func (c *LimitChecker) effectiveLimit(ctx context.Context, accountID uuid.UUID, resource string) (int, error) {
	account, err := c.accounts.FindByID(ctx, accountID)
	if err != nil {
		return 0, fmt.Errorf("account not found: %w", err)
	}
	if account == nil {
		return 0, fmt.Errorf("account not found")
	}
	plan, err := accountPlan(ctx, c.plans, account)
	if err != nil {
		return 0, err
	}
	return limitFor(account, plan, resource), nil
}

// accountPlan loads the account's plan, or returns nil when it has none.
func accountPlan(ctx context.Context, plans *repo.PlanRepo, account *models.Account) (*models.Plan, error) {
	if account.PlanID == nil {
		return nil, nil
	}
	plan, err := plans.FindByID(ctx, *account.PlanID)
	if err != nil {
		return nil, fmt.Errorf("load plan %s: %w", *account.PlanID, err)
	}
	return plan, nil
}

// limitFor resolves the effective limit for resource: the account override
// when one is set, otherwise the plan value. No plan means unlimited (0).
func limitFor(account *models.Account, plan *models.Plan, resource string) int {
	switch resource {
	case "max_domains":
		if account.OverrideMaxDomains != nil {
			return *account.OverrideMaxDomains
		}
	case "max_subdomains":
		if account.OverrideMaxSubdomains != nil {
			return *account.OverrideMaxSubdomains
		}
	case "max_email_accounts":
		if account.OverrideMaxEmailAccounts != nil {
			return *account.OverrideMaxEmailAccounts
		}
	case "max_databases":
		if account.OverrideMaxDatabases != nil {
			return *account.OverrideMaxDatabases
		}
	case "redis_max_memory_mb":
		if account.OverrideRedisMaxMemoryMB != nil {
			return *account.OverrideRedisMaxMemoryMB
		}
	}

	if plan == nil {
		return 0
	}
	switch resource {
	case "max_domains":
		return plan.MaxDomains
	case "max_parked_domains":
		return plan.MaxParkedDomains
	case "max_subdomains":
		return plan.MaxSubdomains
	case "max_email_accounts":
		return plan.MaxEmailAccounts
	case "max_email_forwarders":
		return plan.MaxEmailForwarders
	case "max_databases":
		return plan.MaxDatabases
	case "max_database_users":
		return plan.MaxDatabaseUsers
	case "email_quota_mb":
		return plan.EmailQuotaMB
	case "redis_max_memory_mb":
		return plan.RedisMaxMemoryMB
	}
	return 0
}

// EmailQuotaLimit returns the effective per-mailbox quota cap in MB for the
// account (0 means unlimited). Callers default an unspecified mailbox quota to
// this value and reject anything larger.
func (c *LimitChecker) EmailQuotaLimit(ctx context.Context, accountID uuid.UUID) (int, error) {
	return c.effectiveLimit(ctx, accountID, "email_quota_mb")
}

// RedisQuotaMB returns the effective per-tenant Redis memory ceiling in MB
// (override → plan). 0 means Redis is not available to this account.
func (c *LimitChecker) RedisQuotaMB(ctx context.Context, accountID uuid.UUID) (int, error) {
	return c.effectiveLimit(ctx, accountID, "redis_max_memory_mb")
}

// CanSetEmailQuota enforces the plan's per-mailbox quota cap. A quota of 0 on
// the plan means unlimited.
func (c *LimitChecker) CanSetEmailQuota(ctx context.Context, accountID uuid.UUID, quotaMB int) error {
	limit, err := c.EmailQuotaLimit(ctx, accountID)
	if err != nil {
		return err
	}
	if limit == 0 {
		return nil
	}
	if quotaMB > limit {
		return fmt.Errorf("mailbox quota %d MB exceeds plan limit of %d MB", quotaMB, limit)
	}
	return nil
}
