package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/auth"
	"github.com/pidginhost/ph-panel/core/internal/domainname"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

var (
	ErrPlanKindMismatch  = models.ErrPlanKindMismatch
	ErrManagedAccount    = errors.New("account managed by billing")
	ErrAccountNotFound   = errors.New("account not found")
	ErrPlanNotFound      = errors.New("plan not found")
	ErrPlanNotAssignable = errors.New("plan not owned by reseller")
	// ErrSuspensionNotOwned is a reseller trying to lift a suspension the
	// owner, the system or the bandwidth enforcer set.
	ErrSuspensionNotOwned = errors.New("suspension not set by the reseller")
	// ErrAccountBusy is a change to an account that a running restore or
	// migration holds.
	ErrAccountBusy = errors.New("account is held by a running restore or migration")
)

type AccountService struct {
	db            *sql.DB
	users         *repo.UserRepo
	domains       *repo.DomainRepo
	nodeProvision *NodeProvisionService
	events        *EventDispatcher
	placer        *Placer
	dbClusters    *repo.DbClusterRepo
}

func NewAccountService(db *sql.DB, nodeProvision *NodeProvisionService, events *EventDispatcher) *AccountService {
	return &AccountService{
		db:            db,
		users:         repo.NewUserRepo(db),
		domains:       repo.NewDomainRepo(db),
		nodeProvision: nodeProvision,
		events:        events,
		placer:        NewPlacer(db, 0),
		dbClusters:    repo.NewDbClusterRepo(db),
	}
}

type CreateAccountInput struct {
	Contact models.AccountContact
	// AccountID pins the new account's id. Left nil the database generates
	// one; the cPanel import sets it because the destination node's staging
	// slot is labelled with the tenant id before the account exists.
	AccountID   *uuid.UUID
	Username    string
	Email       string
	Password    string
	DisplayName string
	PlanID      *uuid.UUID
	NodeID      *uuid.UUID
	// DbClusterID, when set, places the account's databases on a Patroni
	// HA cluster. Left nil by callers; CreateAccount auto-assigns an
	// available PostgreSQL cluster when one exists.
	DbClusterID *uuid.UUID
	// NodeLocalDatabases keeps archive imports on the node holding the dumps.
	NodeLocalDatabases bool
	ResellerID         uuid.UUID
	MainDomain         string
	// MainDomainVerified, when set, is how the creator already verified
	// that the account owns MainDomain (models.OwnershipViaImport for an
	// owner-run import). Empty leaves the domain to verify itself.
	MainDomainVerified string
	// AllowedNodeIDs, when non-empty, restricts placement to this set of
	// nodes. Set by the reseller create path from the reseller's
	// allowed_node_ids allocation; empty means unrestricted (owner/admin).
	AllowedNodeIDs []uuid.UUID
	// BeforeCommit persists a service reference and its initial limits atomically.
	// When set, the durable service worker owns provisioning.
	BeforeCommit func(context.Context, *sql.Tx, *models.Account) error `json:"-"`
}

// CreateAccount creates a user (role=account) and an associated account record.
func (s *AccountService) CreateAccount(ctx context.Context, input CreateAccountInput) (*models.Account, *models.User, error) {
	// Every creation path (admin, reseller, cPanel import, phpanelctl) lands
	// here, so the agent's username rules are enforced once for all of them.
	if err := ValidateTenantUsername(input.Username); err != nil {
		return nil, nil, err
	}
	if input.MainDomain != "" {
		input.MainDomain = domainname.LookupNames([]string{input.MainDomain})[0]
		if err := domainname.CheckZoneName(input.MainDomain); err != nil {
			return nil, nil, err
		}
	}

	// Auto-pick a node when the caller didn't specify one. Used by
	// the SPA's "auto" SelectItem and by the public-API form when
	// the operator doesn't care which node hosts the new tenant.
	// A nil result returns ErrNoEligibleNode upward, which the
	// admin handler translates into a 422 — the operator sees a
	// clear "fleet at capacity" message instead of a downstream
	// null-NodeID failure.
	// Enforce a reseller's node allocation. An explicitly pinned node must be
	// within the allowed set; auto-placement below is likewise restricted so a
	// reseller cannot escape their allocation by omitting node_id.
	if len(input.AllowedNodeIDs) > 0 && input.NodeID != nil {
		allowed := false
		for _, id := range input.AllowedNodeIDs {
			if id == *input.NodeID {
				allowed = true
				break
			}
		}
		if !allowed {
			return nil, nil, ErrNodeNotAllowed
		}
	}
	kind, err := repo.NewNodeRepo(s.db).PlanKind(ctx, input.PlanID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, ErrPlanNotFound
	}
	if err != nil {
		return nil, nil, fmt.Errorf("account plan: %w", err)
	}
	if input.NodeID != nil {
		node, err := repo.NewNodeRepo(s.db).FindByID(ctx, *input.NodeID)
		if err != nil {
			return nil, nil, fmt.Errorf("load node: %w", err)
		}
		if err := CheckPlacement(ctx, s.db, node, kind); err != nil {
			return nil, nil, err
		}
	}

	if input.NodeID == nil && s.placer != nil {
		picked, err := s.placer.PickNodeAllowed(ctx, input.PlanID, input.AllowedNodeIDs)
		if errors.Is(err, ErrNoDedicatedIPAvailable) {
			return nil, nil, ErrNoDedicatedIPAvailable
		}
		if err != nil {
			return nil, nil, err
		}
		if picked != nil {
			pickedID := picked.ID
			input.NodeID = &pickedID
		}
	}

	// Auto-place databases on a PostgreSQL HA cluster when a member-backed
	// cluster is available and the caller didn't pin one. Engine-gated
	// routing at the push boundary means a non-PostgreSQL database on this
	// account still falls back to node_id, so assigning the pointer is safe
	// even for accounts that never use PostgreSQL. NULL keeps legacy
	// node-local placement when no cluster is ready.
	if kind == models.KindStatic && input.DbClusterID != nil {
		return nil, nil, ErrNotOnStatic
	}
	if kind != models.KindStatic && input.DbClusterID == nil && !input.NodeLocalDatabases && s.dbClusters != nil {
		cluster, err := s.dbClusters.PickWithCapacity(ctx, models.DbClusterEnginePostgreSQL)
		if err != nil {
			return nil, nil, fmt.Errorf("pick db cluster: %w", err)
		}
		if cluster != nil {
			input.DbClusterID = &cluster.ID
		}
	}

	// Hash password
	hash, err := auth.HashPassword(input.Password)
	if err != nil {
		return nil, nil, fmt.Errorf("hash password: %w", err)
	}

	// Create user
	user := &models.User{
		Email:        input.Email,
		Username:     input.Username,
		PasswordHash: hash,
		Role:         models.RoleAccount,
		ParentID:     &input.ResellerID,
		DisplayName:  input.DisplayName,
		Status:       models.StatusActive,
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("begin account creation: %w", err)
	}
	defer func() {
		if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
			slog.ErrorContext(ctx, "roll back account creation", "error", err)
		}
	}()
	if kind == models.KindStatic {
		if input.NodeID == nil {
			return nil, nil, ErrNoEligibleNode
		}
		if err := ReserveStaticSlot(ctx, tx, *input.NodeID); err != nil {
			return nil, nil, err
		}
	}
	if err := repo.NewUserRepo(tx).Create(ctx, user); err != nil {
		return nil, nil, fmt.Errorf("create user: %w", err)
	}

	// Create account
	homeDir := fmt.Sprintf("/home/%s", input.Username)
	account := &models.Account{
		Kind:        models.AccountKind(kind),
		UserID:      user.ID,
		ResellerID:  input.ResellerID,
		PlanID:      input.PlanID,
		NodeID:      input.NodeID,
		DbClusterID: input.DbClusterID,
		MainDomain:  input.MainDomain,
		HomeDir:     homeDir,
		Status:      models.StatusActive,
	}
	if input.AccountID != nil {
		account.ID = *input.AccountID
	}

	if err := repo.NewAccountRepo(tx).Create(ctx, account); err != nil {
		if errors.Is(err, models.ErrNodeKindMismatch) || errors.Is(err, models.ErrPlanKindMismatch) {
			return nil, nil, err
		}
		return nil, nil, fmt.Errorf("create account: %w", err)
	}
	if input.Contact != (models.AccountContact{}) {
		if err := repo.NewAccountRepo(tx).SetContact(ctx, account.ID, input.Contact); err != nil {
			return nil, nil, err
		}
	}
	if _, err := SyncDedicatedIPs(ctx, tx, account, true); err != nil {
		return nil, nil, err
	}

	// The login, account and main domain commit together. A failed domain or
	// pinned-id collision must not leave a login that blocks the next attempt.
	var initialDomain *models.Domain
	if input.MainDomain != "" {
		initialDomain = &models.Domain{
			AccountID:    account.ID,
			Name:         input.MainDomain,
			Type:         "addon",
			DocumentRoot: fmt.Sprintf("%s/public_html", homeDir),
			Status:       models.StatusActive,
			// HTTPS-by-default. Mirrors the per-domain create
			// handler — see account/domains.go and #17 in fleet
			// roadmap. Tenants can opt out post-create.
			SSLEnabled:           true,
			OwnershipVerifiedVia: input.MainDomainVerified,
		}
		if kind == models.KindStatic {
			if err := insertStaticDomain(ctx, tx, initialDomain, models.StaticSPAModeAuto); err != nil {
				return nil, nil, err
			}
		} else if err := repo.NewDomainRepo(tx).Create(ctx, initialDomain); err != nil {
			return nil, nil, fmt.Errorf("create initial domain: %w", err)
		}
	}
	if input.BeforeCommit != nil {
		if err := input.BeforeCommit(ctx, tx, account); err != nil {
			return nil, nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, nil, fmt.Errorf("commit account creation: %w", err)
	}
	if input.BeforeCommit != nil {
		return account, user, nil
	}
	if err := s.ProvisionAccount(ctx, account, user, initialDomain); err != nil {
		return nil, nil, err
	}
	return account, user, nil
}

// ProvisionAccount can be repeated after a restart between committing an
// account and delivering its provisioning events.
func (s *AccountService) ProvisionAccount(ctx context.Context, account *models.Account, user *models.User, initialDomain *models.Domain) error {
	// Emit once, regardless of whether a MainDomain was requested.
	// Subscribers that only care about domain side effects (DNSHooks)
	// already nil-check Event.Domain; subscribers that care about the
	// tenant itself (AgentPushHooks.onAccountCreated) need the event
	// even when no initial domain exists, otherwise an account
	// created without a MainDomain would never propagate to the agent.
	if s.events != nil {
		s.events.Emit(ctx, Event{
			Type: EventAccountCreated, AccountID: account.ID,
			Domain: initialDomain, Account: account, User: user, NodeID: account.NodeID,
		})
	}

	// Auto-provision app connections from node services
	if account.NodeID != nil && s.nodeProvision != nil {
		if err := s.nodeProvision.ProvisionAccountConnections(ctx, account.ID, *account.NodeID, user.Username, account.HomeDir); err != nil {
			return fmt.Errorf("provision connections: %w", err)
		}
	}

	return nil
}

// ChangeAccountPlan updates both the account and linked login user,
// then emits EventAccountUpdated so agent-side tenant limits converge.
func (s *AccountService) ChangeAccountPlan(ctx context.Context, accountID, planID uuid.UUID) (*models.Account, *models.User, *models.Plan, error) {
	var plan *models.Plan
	account, user, err := s.withAccountUpdate(ctx, accountID, LockAccountForChange, func(tx *sql.Tx, account *models.Account) ([]Event, error) {
		var addrs DedicatedIPChange
		var err error
		plan, addrs, err = changeAccountPlan(ctx, tx, account, planID, true)
		if err != nil {
			return nil, err
		}
		if addrs.Changed {
			return []Event{{Type: EventAccountUpdated}, {Type: EventAccountAddressChanged, PreviousIPs: addrs.Previous}}, nil
		}
		return []Event{{Type: EventAccountUpdated}}, nil
	})
	if err != nil {
		return nil, nil, nil, err
	}
	return account, user, plan, nil
}

// SuspendAccount sets the account and its user to suspended. The
// suspension is the caller's from then on, even over a bandwidth
// suspension, so the bandwidth enforcer no longer lifts it.
func (s *AccountService) SuspendAccount(ctx context.Context, accountID uuid.UUID) error {
	return s.setStatus(ctx, accountID, models.StatusSuspended, LockAccountForChange)
}

// ActivateAccount sets the account and its user to active.
func (s *AccountService) ActivateAccount(ctx context.Context, accountID uuid.UUID) error {
	return s.setStatus(ctx, accountID, models.StatusActive, LockAccountForChange)
}

// suspendForJob and activateForJob are SuspendAccount and ActivateAccount
// for the restore or migration that holds the account's claim.
func (s *AccountService) suspendForJob(ctx context.Context, accountID uuid.UUID) error {
	return s.setStatus(ctx, accountID, models.StatusSuspended, lockAccount)
}

func (s *AccountService) activateForJob(ctx context.Context, accountID uuid.UUID) error {
	return s.setStatus(ctx, accountID, models.StatusActive, lockAccount)
}

// setStatus always emits the status change, even when the status is
// unchanged: jobs confirm through it that the agent applied the status.
func (s *AccountService) setStatus(ctx context.Context, accountID uuid.UUID, status string,
	lock func(context.Context, *sql.Tx, uuid.UUID) (*models.Account, error),
) error {
	_, _, err := s.withAccountUpdate(ctx, accountID, lock, func(tx *sql.Tx, account *models.Account) ([]Event, error) {
		if _, err := setAccountStatus(ctx, tx, account, status, true); err != nil {
			return nil, err
		}
		return []Event{{Type: EventTenantStatusChanged}}, nil
	})
	return err
}

// TerminateAccount tears down a tenant: agent deprovisions every
// piece of disk-side infrastructure (php-fpm, nginx vhost, DBs,
// Maildir, /home), then the panel hard-deletes the account row.
// Every child table that references accounts.id is ON DELETE CASCADE,
// so the single DELETE wipes domains, DNS zones/records, email
// accounts, email forwarders, subdomains, databases, database users,
// cron jobs, domain redirects, protected directories, backups, and
// app connections atomically. The audit_logs FK is ON DELETE SET NULL
// so the audit trail keeps the role + resource_id columns even after
// the actor row is gone.
//
// Suspended-then-terminate works the same as active-then-terminate
// — the agent's Deprovision is idempotent.
//
// Order matters:
//
//  1. Emit EventTenantDeleted FIRST so the agent push hook fires
//     while the panel still has the account row populated; the
//     hook reads account.NodeID to address the right agent.
//  2. THEN DELETE on the panel side. The agent push runs async in
//     a goroutine (AgentPushHooks.spawn), so the panel-side write
//     doesn't have to wait for the RPC to finish — but it must run
//     after the hook captures the row data it needs.
//
// Both run under the account row lock, so a restore or migration cannot
// claim the account between them. A running one refuses the terminate with
// ErrAccountBusy: once it has moved the pointer, the delete would reach only
// one of the two copies.
//
// No undo: this is the explicit "terminate" button. Once accounts
// rows are gone they stay gone; restore requires re-creating the
// tenant from scratch. The admin SPA shows a confirmation modal
// before invoking this endpoint.
func (s *AccountService) TerminateAccount(ctx context.Context, accountID uuid.UUID) error {
	return s.terminate(ctx, accountID, nil)
}

// TerminateRecords leaves the agent call to a durable worker with a saved tenant identity.
func (s *AccountService) TerminateRecords(ctx context.Context, accountID, nodeID uuid.UUID) error {
	return s.terminate(ctx, accountID, &nodeID)
}

func (s *AccountService) terminate(ctx context.Context, accountID uuid.UUID, expectedNode *uuid.UUID) error {
	notify := expectedNode == nil
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin account termination: %w", err)
	}
	defer func() {
		if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
			slog.ErrorContext(ctx, "roll back account termination", "account_id", accountID, "error", err)
		}
	}()
	// The zones' removal is recorded with the delete, under the DNS fleet
	// lock, which comes before the account row lock. So do the static sites,
	// which the delete reaches.
	if err := repo.LockDNSFleetActivation(ctx, tx); err != nil {
		return err
	}
	if err := repo.NewStaticSiteRepo(tx).LockOfAccount(ctx, accountID); err != nil {
		return err
	}
	account, err := LockAccountForChange(ctx, tx, accountID)
	if errors.Is(err, ErrAccountNotFound) {
		// Idempotent: re-terminate of an already deleted row is a no-op.
		return nil
	}
	if err != nil {
		return err
	}
	user, err := repo.NewUserRepo(tx).FindByID(ctx, account.UserID)
	if err != nil {
		return fmt.Errorf("load account user: %w", err)
	}

	if notify {
		managed, err := repo.NewAccountRepo(tx).BillingManaged(ctx, account)
		if err != nil {
			return err
		}
		if managed {
			return ErrManagedAccount
		}
	}
	if expectedNode != nil && (account.NodeID == nil || *account.NodeID != *expectedNode) {
		return ErrAccountBusy
	}
	// HardDelete refuses this too, but only after the event below has told
	// the node to wipe the account.
	if err := repo.CheckNameserverZones(ctx, tx, uuid.Nil, account.ID); err != nil {
		return err
	}
	if notify && s.events != nil {
		s.events.Emit(ctx, Event{
			Type: EventTenantDeleted, AccountID: account.ID,
			Account: account, User: user,
		})
	}

	if err := repo.NewAccountRepo(tx).HardDelete(ctx, account.ID); err != nil {
		return fmt.Errorf("delete account: %w", err)
	}
	if !notify && user != nil && user.Role == models.RoleAccount {
		if err := repo.NewUserRepo(tx).HardDelete(ctx, user.ID); err != nil {
			return fmt.Errorf("delete service login: %w", err)
		}
		user = nil
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit account termination: %w", err)
	}

	if user != nil && user.Role == models.RoleAccount {
		// The account-role user is a leaf: only this just-deleted
		// account referenced it, no resellers descend from it, and it
		// never authored plans. Deleting it cleans up api_tokens,
		// preferences, and whitelabel_settings via CASCADE while
		// audit_logs.user_id is SET NULL. A FK violation on a future
		// schema change (e.g. plans.created_by, parent_id) surfaces
		// as a warning rather than rolling back the account delete.
		if err := s.users.HardDelete(ctx, user.ID); err != nil {
			slog.Warn("terminate account: hard delete user failed",
				"account_id", account.ID, "user_id", user.ID, "error", err)
		}
	}
	return nil
}

// SuspendAccountAsReseller suspends an active account and records the
// suspension as the reseller's, the only kind ActivateAccountAsReseller
// lifts. An account that is already suspended keeps its suspension and its
// reason, so a reseller cannot take over an owner or bandwidth suspension
// and then lift it.
func (s *AccountService) SuspendAccountAsReseller(ctx context.Context, accountID uuid.UUID) error {
	return s.setStatusAsReseller(ctx, accountID, models.StatusSuspended)
}

// A reseller cannot lift a suspension while a restore or migration holds
// the account, even if the job claim was still committing when asked.
func (s *AccountService) ActivateAccountAsReseller(ctx context.Context, accountID uuid.UUID) error {
	return s.setStatusAsReseller(ctx, accountID, models.StatusActive)
}

func (s *AccountService) setStatusAsReseller(ctx context.Context, accountID uuid.UUID, status string) error {
	_, _, err := s.withAccountUpdate(ctx, accountID, LockAccountForChange, func(tx *sql.Tx, account *models.Account) ([]Event, error) {
		changed, err := setAccountStatus(ctx, tx, account, status, false)
		if err != nil {
			return nil, err
		}
		if !changed {
			return nil, nil
		}
		return []Event{{Type: EventTenantStatusChanged}}, nil
	})
	return err
}
