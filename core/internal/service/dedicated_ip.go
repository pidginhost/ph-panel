package service

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// ErrNoDedicatedIPAvailable reports an account on a dedicated-IP plan whose
// node has no free IPv4 address in its pool.
var ErrNoDedicatedIPAvailable = errors.New("no dedicated IP available on the node")

// SyncDedicatedIPs makes the addresses the account holds match the plan
// and node it has in tx: an account on a dedicated-IP plan holds one IPv4
// of its node, and one IPv6 when the pool has one; any other account holds
// none. strict refuses a missing IPv4 with ErrNoDedicatedIPAvailable;
// otherwise the account keeps the shared address until one is free. It
// reports whether the held set changed.
func SyncDedicatedIPs(ctx context.Context, tx repo.DBTX, account *models.Account, strict bool) (bool, error) {
	dedicated, err := planHasDedicatedIP(ctx, tx, account.PlanID)
	if err != nil {
		return false, err
	}
	dedicated = dedicated && account.NodeID != nil
	ips := repo.NewNodeIPRepo(tx)
	held, err := ips.ForAccount(ctx, account.ID, true)
	if err != nil {
		return false, err
	}
	changed := false
	have := map[int]bool{}
	for _, a := range held {
		if dedicated && a.NodeID == *account.NodeID {
			have[addressFamily(&a)] = true
			continue
		}
		if err := ips.Release(ctx, a.ID); err != nil {
			return false, err
		}
		changed = true
	}
	if !dedicated {
		return changed, nil
	}
	for _, family := range []int{4, 6} {
		if have[family] {
			continue
		}
		got, err := ips.Allocate(ctx, *account.NodeID, account.ID, family)
		if err != nil {
			return false, err
		}
		if got != nil {
			changed = true
		} else if family == 4 && strict {
			return false, ErrNoDedicatedIPAvailable
		}
	}
	return changed, nil
}

func planHasDedicatedIP(ctx context.Context, db repo.DBTX, planID *uuid.UUID) (bool, error) {
	if planID == nil {
		return false, nil
	}
	plan, err := repo.NewPlanRepo(db).FindByID(ctx, *planID)
	if err != nil {
		return false, fmt.Errorf("load account plan: %w", err)
	}
	return plan != nil && plan.DedicatedIP, nil
}

func addressFamily(a *models.NodeIPAddress) int {
	if a.IsIPv6() {
		return 6
	}
	return 4
}

// CheckDedicatedIPNode refuses moving the account to nodeID when its plan
// needs a dedicated IP and the node's pool has no free IPv4, with
// ErrNoDedicatedIPAvailable. An address the account already holds there
// counts.
func CheckDedicatedIPNode(ctx context.Context, db repo.DBTX, accountID uuid.UUID, planID *uuid.UUID, nodeID uuid.UUID) error {
	dedicated, err := planHasDedicatedIP(ctx, db, planID)
	if err != nil || !dedicated {
		return err
	}
	ips := repo.NewNodeIPRepo(db)
	held, err := ips.ForAccount(ctx, accountID, false)
	if err != nil {
		return err
	}
	for _, a := range held {
		if a.NodeID == nodeID && !a.IsIPv6() {
			return nil
		}
	}
	free, err := ips.HasFree(ctx, nodeID, 4)
	if err != nil {
		return err
	}
	if !free {
		return ErrNoDedicatedIPAvailable
	}
	return nil
}

// heldAddresses lists the addresses the account holds, for comparing
// before and after a change.
func heldAddresses(ctx context.Context, db repo.DBTX, accountID uuid.UUID) ([]string, error) {
	list, err := repo.NewNodeIPRepo(db).ForAccount(ctx, accountID, false)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(list))
	for _, a := range list {
		out = append(out, a.Address)
	}
	return out, nil
}

// tenantAddresses builds the dedicated addresses the agent serves the
// account from. It always returns a message, empty when the account holds
// none, so an update also withdraws released addresses. Mail announces
// the reverse DNS name of the IPv4 address, else of the IPv6 one.
func tenantAddresses(ctx context.Context, ips *repo.NodeIPRepo, account *models.Account) (*agentv1.TenantAddresses, error) {
	list, err := ips.ForAccount(ctx, account.ID, false)
	if err != nil {
		return nil, err
	}
	out := &agentv1.TenantAddresses{}
	if len(list) == 0 {
		return out, nil
	}
	out.DefaultDomain = account.MainDomain
	for _, a := range list {
		out.Ips = append(out.Ips, a.Address)
		if out.HeloName == "" {
			out.HeloName = a.Hostname
		}
	}
	return out, nil
}

func sameAddresses(a, b []string) bool {
	a, b = slices.Clone(a), slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b)
}
