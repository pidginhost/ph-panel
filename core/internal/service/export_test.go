package service

import (
	"context"
	"database/sql"
	"fmt"
	"net/netip"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// UseReaderDB repoints one named reader at db. Tests pass a closed pool
// to fail that single read the way a dropped connection would.
func (h *AgentPushHooks) UseReaderDB(name string, db *sql.DB) {
	switch name {
	case "domains":
		h.domains = repo.NewDomainRepo(db)
	case "plans":
		h.plans = repo.NewPlanRepo(db)
	case "dns zones":
		h.dnsZones = repo.NewDnsZoneRepo(db)
	case "dns records":
		h.dnsRecords = repo.NewDnsRecordRepo(db)
	case "redirects":
		h.redirects = repo.NewDomainRedirectRepo(db)
	case "protected directories":
		h.protected = repo.NewProtectedDirectoryRepo(db)
	case "error pages":
		h.errorPages = repo.NewDomainErrorPageRepo(db)
	case "hotlink protection":
		h.hotlink = repo.NewDomainHotlinkRepo(db)
	case "ip rules":
		h.ipRules = repo.NewDomainIPRuleRepo(db)
	case "directory index rules":
		h.dirIndexRules = repo.NewDomainDirectoryIndexRuleRepo(db)
	case "static sites":
		h.staticSites = repo.NewStaticSiteRepo(db)
	case "site rules":
		h.siteRules = repo.NewDomainSiteRuleRepo(db)
	default:
		panic(fmt.Sprintf("unknown reader %q", name))
	}
}

// UseReaderDB repoints one named reader of the resync at db.
func (s *NodePushService) UseReaderDB(name string, db *sql.DB) {
	switch name {
	case "accounts":
		s.accounts = repo.NewAccountRepo(db)
	case "users":
		s.users = repo.NewUserRepo(db)
	case "plans":
		s.builders.plans = repo.NewPlanRepo(db)
	case "domains":
		s.domains = repo.NewDomainRepo(db)
		s.builders.domains = repo.NewDomainRepo(db)
	case "subdomains":
		s.subdomains = repo.NewSubdomainRepo(db)
	case "forwarders":
		s.forwarders = repo.NewEmailForwarderRepo(db)
	case "emails":
		s.emails = repo.NewEmailAccountRepo(db)
	case "cron jobs":
		s.cronJobs = repo.NewCronJobRepo(db)
	case "static sites":
		s.statics = repo.NewStaticSiteRepo(db)
		s.builders.UseReaderDB(name, db)
	default:
		s.builders.UseReaderDB(name, db)
	}
}

// LimitAccounts lowers the per-resync account bound so tests can cross it.
func (s *NodePushService) LimitAccounts(n int) { s.accountLimit = n }

// WithProbe replaces the DNS query the verify phase sends to each node.
func (s *NSApplyService) WithProbe(probe func(context.Context, netip.AddrPort, string) (string, []string, error)) *NSApplyService {
	s.probe = probe
	return s
}

// RunAtOnce makes r attempt every repair as soon as it is due, without the
// production delays.
func (r *AccountRepairer) RunAtOnce() {
	r.afterFunc = func(_ time.Duration, f func()) { go f() }
}

// PushNow runs one repair of accountID and returns its result.
func (r *AccountRepairer) PushNow(ctx context.Context, accountID uuid.UUID) error {
	return r.push(ctx, accountID)
}

// ShortenBackupCalls lowers the agent call limits of backups and forgets.
func ShortenBackupCalls(t *testing.T, limit time.Duration) {
	t.Helper()
	backup, forget := backupCallTimeout, forgetCallTimeout
	backupCallTimeout, forgetCallTimeout = limit, limit
	t.Cleanup(func() { backupCallTimeout, forgetCallTimeout = backup, forget })
}
