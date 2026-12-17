package cpanel

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"math/big"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

func htaccessRulesPlan(t *testing.T) *MigrationPlan {
	t.Helper()
	plan, err := Parse(bytes.NewReader(sampleArchive(t)))
	require.NoError(t, err)
	equivalent := func(domain string, rule *HtaccessRule) HtaccessFinding {
		return HtaccessFinding{Domain: domain, File: "public_html/.htaccess", Status: HtaccessEquivalent, Rule: rule}
	}
	plan.Htaccess = []HtaccessFinding{
		equivalent("example.com", &HtaccessRule{Kind: HtaccessRuleRedirect, Path: "/old.html", Value: "https://example.net/new", Status: 301}),
		equivalent("example.com", &HtaccessRule{Kind: HtaccessRuleRedirect, Path: "/old.html", Value: "https://example.net/other", Status: 301}),
		equivalent("example.com", &HtaccessRule{Kind: HtaccessRuleIPDeny, Hosts: []string{"192.0.2.1", "2001:db8::/32"}}),
		equivalent("example.com", &HtaccessRule{Kind: HtaccessRuleHeader, Path: "/*", Name: "X-Frame-Options", Value: "SAMEORIGIN"}),
		equivalent("example.com", &HtaccessRule{Kind: HtaccessRuleFrontController, Path: "/blog", Value: "/blog/index.php"}),
		equivalent("example.com", &HtaccessRule{Kind: HtaccessRuleCanonicalName, Value: models.CanonicalWWW}),
		equivalent("shop.example.com", &HtaccessRule{Kind: HtaccessRuleHeader, Path: "/*", Name: "X-A", Value: "b"}),
		{Domain: "example.com", Status: HtaccessManual, Feature: "headers"},
	}
	return plan
}

func TestImporter_DryRunListsEquivalentHtaccessRules(t *testing.T) {
	plan := htaccessRulesPlan(t)
	res := &ImportResult{Actions: []Action{}, Summary: map[string]int{}}
	planHtaccessRules(plan, res)
	assert.Equal(t, []Action{
		{Kind: "redirect", Name: "example.com /old.html", Status: "create", Detail: "redirect"},
		{Kind: "redirect", Name: "example.com /old.html", Status: "create", Detail: "redirect"},
		{Kind: "ip_rule", Name: "example.com 192.0.2.1 2001:db8::/32", Status: "create", Detail: "ip_deny"},
		{Kind: "site_rule", Name: "example.com /* X-Frame-Options", Status: "create", Detail: "header"},
		{Kind: "site_rule", Name: "example.com /blog", Status: "create", Detail: "front_controller"},
		{Kind: "site_setting", Name: "example.com canonical_name", Status: "create", Detail: "canonical_name"},
		{Kind: "site_rule", Name: "shop.example.com /* X-A", Status: "skip", Detail: "not a main or addon domain"},
	}, res.Actions)
}

func TestImporter_ApplyCreatesEquivalentHtaccessRules(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openImportTestDB(t)
	t.Cleanup(func() { db.Close() }) //nolint:errcheck
	cleanupJdoe(t, db)
	ownerID, nodeID, cleanup := seedImportOwnerAndNode(t, db)
	t.Cleanup(cleanup)

	plan := htaccessRulesPlan(t)
	events := service.NewEventDispatcher()
	var updated []string
	events.On(service.EventDomainUpdated, func(_ context.Context, e service.Event) {
		updated = append(updated, e.Domain.Name)
	})
	res, err := NewImporter(db, events, service.NewDomainNamePolicy(db, nil)).Import(t.Context(), plan,
		ImportOptions{ResellerID: ownerID, NodeID: &nodeID, Apply: true})
	require.NoError(t, err)
	require.NotNil(t, res.AccountID)

	var got []Action
	for _, a := range res.Actions {
		switch a.Kind {
		case "redirect", "ip_rule", "site_rule", "site_setting":
			got = append(got, a)
		}
	}
	assert.Equal(t, []Action{
		{Kind: "redirect", Name: "example.com /old.html", Status: "create", Detail: "301 https://example.net/new"},
		{Kind: "redirect", Name: "example.com /old.html", Status: "skip", Detail: "already exists"},
		{Kind: "ip_rule", Name: "example.com 192.0.2.1 2001:db8::/32", Status: "create", Detail: "deny 192.0.2.1 2001:db8::/32"},
		{Kind: "site_rule", Name: "example.com /* X-Frame-Options", Status: "create", Detail: "X-Frame-Options: SAMEORIGIN"},
		{Kind: "site_rule", Name: "example.com /blog", Status: "create", Detail: "/blog/index.php"},
		{Kind: "site_setting", Name: "example.com canonical_name", Status: "create", Detail: "www"},
		{Kind: "site_rule", Name: "shop.example.com /* X-A", Status: "skip", Detail: "not a main or addon domain"},
	}, got)
	assert.Equal(t, []string{"example.com"}, updated, "one push for the domain")

	domain, err := repo.NewDomainRepo(db).FindActiveByName(t.Context(), "example.com")
	require.NoError(t, err)
	require.NotNil(t, domain)
	rules, err := repo.NewDomainSiteRuleRepo(db).ListByDomain(t.Context(), domain.ID)
	require.NoError(t, err)
	assert.Len(t, rules, 3)
	ipRules, err := repo.NewDomainIPRuleRepo(db).ListByDomain(t.Context(), domain.ID)
	require.NoError(t, err)
	assert.Len(t, ipRules, 2)
	redirects, err := repo.NewDomainRedirectRepo(db).ListByDomain(t.Context(), domain.ID)
	require.NoError(t, err)
	require.Len(t, redirects, 1)
	assert.Equal(t, "https://example.net/new", redirects[0].TargetURL)
}

func TestImporter_HtaccessResumeAndAtomicIPList(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openImportTestDB(t)
	t.Cleanup(func() { db.Close() }) //nolint:errcheck
	cleanupJdoe(t, db)
	ownerID, nodeID, cleanup := seedImportOwnerAndNode(t, db)
	t.Cleanup(cleanup)
	events := service.NewEventDispatcher()
	var updates int
	events.On(service.EventDomainUpdated, func(_ context.Context, e service.Event) { updates++ })
	im := NewImporter(db, events, service.NewDomainNamePolicy(db, nil))
	plan := htaccessRulesPlan(t)
	plan.Htaccess = append(plan.Htaccess,
		HtaccessFinding{Domain: "example.com", Status: HtaccessEquivalent},
		HtaccessFinding{Domain: "example.com", Status: HtaccessManual, Rule: &HtaccessRule{Kind: HtaccessRuleHeader, Path: "/*", Name: "X-No", Value: "no"}})
	res, err := im.Import(t.Context(), plan, ImportOptions{ResellerID: ownerID, NodeID: &nodeID, Apply: true})
	require.NoError(t, err)
	d, err := repo.NewDomainRepo(db).FindActiveByName(t.Context(), "example.com")
	require.NoError(t, err)
	require.NotNil(t, d)
	ids := map[string]uuid.UUID{"example.com": d.ID}
	result := &ImportResult{Summary: map[string]int{}}
	im.importHtaccessRules(t.Context(), plan, *res.AccountID, result, ids)
	assert.Equal(t, 1, updates)
	assert.Equal(t, 7, result.Summary["skip"])
	plan.Htaccess = []HtaccessFinding{
		{Domain: d.Name, Status: HtaccessEquivalent, Rule: &HtaccessRule{Kind: HtaccessRuleIPDeny, Hosts: []string{"192.0.2.2", "invalid"}}},
		{Domain: d.Name, Status: HtaccessEquivalent, Rule: &HtaccessRule{Kind: HtaccessRuleRedirect, Path: "/bad", Value: "https://example.net/:splat", Status: 301}},
	}
	im.importHtaccessRules(t.Context(), plan, *res.AccountID, result, ids)
	assert.Equal(t, 2, result.Summary["error"])
	assert.Equal(t, 1, updates)
	rows, err := repo.NewDomainIPRuleRepo(db).ListByDomain(t.Context(), d.ID)
	require.NoError(t, err)
	assert.Len(t, rows, 2)
}

func TestImporter_HtaccessExistingSiteSettings(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openImportTestDB(t)
	t.Cleanup(func() { db.Close() }) //nolint:errcheck
	cleanupJdoe(t, db)
	ownerID, nodeID, cleanup := seedImportOwnerAndNode(t, db)
	t.Cleanup(cleanup)
	events := service.NewEventDispatcher()
	im := NewImporter(db, events, service.NewDomainNamePolicy(db, nil))
	plan := htaccessRulesPlan(t)
	plan.Htaccess = nil
	res, err := im.Import(t.Context(), plan, ImportOptions{ResellerID: ownerID, NodeID: &nodeID, Apply: true})
	require.NoError(t, err)
	d, err := repo.NewDomainRepo(db).FindActiveByName(t.Context(), "example.com")
	require.NoError(t, err)
	require.NotNil(t, d)
	ids := map[string]uuid.UUID{d.Name: d.ID}
	var updates int
	events.On(service.EventDomainUpdated, func(_ context.Context, e service.Event) { updates++ })
	apply := func(rule HtaccessRule) Action {
		t.Helper()
		plan.Htaccess = []HtaccessFinding{{Domain: d.Name, Status: HtaccessEquivalent, Rule: &rule}}
		result := &ImportResult{Summary: map[string]int{}}
		im.importHtaccessRules(t.Context(), plan, *res.AccountID, result, ids)
		require.Len(t, result.Actions, 1)
		return result.Actions[0]
	}
	assert.Equal(t, "error", apply(HtaccessRule{Kind: HtaccessRuleRedirect, Path: "/old", Status: 301, Value: "https://example.com/old"}).Status)
	require.NoError(t, repo.NewProtectedDirectoryRepo(db).Create(t.Context(), &models.ProtectedDirectory{
		AccountID: d.AccountID, DomainID: d.ID, Path: "/members", Realm: "Members",
	}, nil))
	assert.Equal(t, "skip", apply(HtaccessRule{Kind: HtaccessRuleRedirect, Path: "/members", Status: 301, Value: "https://example.net/new"}).Status)
	require.NoError(t, repo.NewDomainIPRuleRepo(db).Create(t.Context(), &models.DomainIPRule{
		AccountID: d.AccountID, DomainID: d.ID, Action: models.DomainIPRuleActionAllow, CIDR: "192.0.2.0/24",
	}))
	assert.Equal(t, "skip", apply(HtaccessRule{Kind: HtaccessRuleIPDeny, Hosts: []string{"192.0.2.10"}}).Status)
	require.NoError(t, repo.NewDomainIPRuleRepo(db).Create(t.Context(), &models.DomainIPRule{
		AccountID: d.AccountID, DomainID: d.ID, Action: models.DomainIPRuleActionDeny, CIDR: "2001:db8::1",
	}))
	assert.Equal(t, "skip", apply(HtaccessRule{Kind: HtaccessRuleIPDeny, Hosts: []string{"2001:db8:0::1/128"}}).Status)
	require.NoError(t, repo.NewStaticSiteRepo(db).Upsert(t.Context(), &models.StaticSite{DomainID: d.ID, SPAMode: "auto"}))
	assert.Equal(t, "skip", apply(HtaccessRule{Kind: HtaccessRuleRedirect, Path: "/old", Status: 301, Value: "https://example.net/new"}).Status)
	assert.Zero(t, updates)
	redirects, err := repo.NewDomainRedirectRepo(db).ListByDomain(t.Context(), d.ID)
	require.NoError(t, err)
	assert.Empty(t, redirects)

	require.NoError(t, repo.NewStaticSiteRepo(db).Delete(t.Context(), d.ID))
	keyring := testKeyring(t)
	im = NewMigrationRunnerService(db, keyring, nil, events, service.NewDomainNamePolicy(db, nil)).importer
	setCertificate := func(names ...string) {
		t.Helper()
		pub, priv, err := ed25519.GenerateKey(rand.Reader)
		require.NoError(t, err)
		leaf := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: names, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
		der, err := x509.CreateCertificate(rand.Reader, leaf, leaf, pub, priv)
		require.NoError(t, err)
		sealed, err := keyring.Encrypt(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
		require.NoError(t, err)
		key, err := keyring.Encrypt(priv)
		require.NoError(t, err)
		require.NoError(t, repo.NewDomainRepo(db).SetCustomSSL(t.Context(), d.ID, sealed, key, leaf.NotAfter, "", ""))
	}
	preferred := HtaccessRule{Kind: HtaccessRuleCanonicalName, Value: models.CanonicalApex}
	setCertificate(d.Name)
	assert.Equal(t, "skip", apply(preferred).Status)
	setCertificate(d.Name, "www."+d.Name)
	assert.Equal(t, "create", apply(preferred).Status)
	assert.Equal(t, 1, updates)
	action := apply(HtaccessRule{Kind: HtaccessRuleRedirect, Path: "/old", Status: 301, Value: "https://example.net/new?a=b"})
	assert.Equal(t, "create", action.Status)
	assert.Equal(t, "301 https://example.net/new", action.Detail)
	assert.Equal(t, 2, updates)

	addon, err := repo.NewDomainRepo(db).FindActiveByName(t.Context(), "blog.example.net")
	require.NoError(t, err)
	require.NotNil(t, addon)
	ids[addon.Name] = addon.ID
	plan.Htaccess = nil
	for _, name := range []string{addon.Name, d.Name, addon.Name, d.Name} {
		plan.Htaccess = append(plan.Htaccess, HtaccessFinding{Domain: name, Status: HtaccessEquivalent,
			Rule: &HtaccessRule{Kind: HtaccessRuleHeader, Path: "/*", Name: "X-Example", Value: "ok"}})
	}
	var pushed []uuid.UUID
	events.On(service.EventDomainUpdated, func(_ context.Context, e service.Event) { pushed = append(pushed, e.Domain.ID) })
	for range 2 {
		im.importHtaccessRules(t.Context(), plan, *res.AccountID, &ImportResult{Summary: map[string]int{}}, ids)
	}
	assert.Equal(t, []uuid.UUID{addon.ID, d.ID}, pushed)
}
