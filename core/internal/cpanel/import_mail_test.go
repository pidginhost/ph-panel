package cpanel

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// The agent keeps one forwarder per source and destination, so a cPanel
// destination list imports as one row per address.
func TestImporterImportsEveryDestinationOfAList(t *testing.T) {
	res := &ImportResult{Summary: map[string]int{}}
	source, domain, destinations, ok := checkImportForwarder(res, ForwarderEntry{
		Source: "Sales@Example.com", Destination: "One@Team.Example, two@team.example",
	})
	require.True(t, ok)
	require.Equal(t, "sales@example.com", source)
	require.Equal(t, "example.com", domain)
	require.Equal(t, []string{"One@team.example", "two@team.example"}, destinations)
	require.Empty(t, actionsFor(res, "forwarder", "skip"))
	require.Empty(t, res.Warnings)
}

func TestImporterRejectsCanonicalForeignMailDomain(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openImportTestDB(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	ownerID, nodeID, cleanup := seedImportOwnerAndNode(t, db)
	t.Cleanup(cleanup)
	suffix := uuid.NewString()[:8]
	username := "mail-owner-" + suffix
	name := "owned-" + suffix + ".example"
	account, _, err := service.NewAccountService(db, nil, nil).CreateAccount(t.Context(), service.CreateAccountInput{
		Username: username, Email: username + "@example.net", Password: "mailpass",
		ResellerID: ownerID, MainDomain: name, NodeID: &nodeID,
	})
	require.NoError(t, err)
	t.Cleanup(func() { cleanupTestUser(t, db, username) })
	domains, err := repo.NewDomainRepo(db).ListByAccount(t.Context(), account.ID)
	require.NoError(t, err)
	require.Len(t, domains, 1)
	for _, spelling := range []string{strings.ToUpper(name), "\u00a0" + name + "\u3000"} {
		_, err := db.ExecContext(t.Context(), `UPDATE domains SET name=$1 WHERE id=$2`, spelling, domains[0].ID)
		require.NoError(t, err)
		plan := &MigrationPlan{Username: "mail-new-" + suffix, MainDomain: name,
			EmailAccounts: []EmailEntry{{Address: "admin@" + name}},
			Forwarders:    []ForwarderEntry{{Source: "@" + name, Destination: "ops@example.net"}},
		}
		res, err := NewImporter(db, service.NewEventDispatcher(), service.NewDomainNamePolicy(db, nil)).Import(t.Context(), plan, ImportOptions{
			ResellerID: ownerID, NodeID: &nodeID, Apply: true,
		})
		t.Cleanup(func() { cleanupTestUser(t, db, plan.Username) })
		require.ErrorContains(t, err, "already belongs to account")
		require.Nil(t, res.AccountID, "ownership must be checked before creating or pushing resources")
	}
	// A removed spelling no longer owns mail.
	_, err = db.ExecContext(t.Context(), `UPDATE domains SET status=$1 WHERE id=$2`, models.DomainStatusDeleted, domains[0].ID)
	require.NoError(t, err)
	require.NoError(t, NewImporter(db, service.NewEventDispatcher(), service.NewDomainNamePolicy(db, nil)).ensureHostedDomainsAvailable(t.Context(), &MigrationPlan{MainDomain: name}, nil))
}

// unsafeMailPlan carries mailboxes and forwarders a tenant-supplied archive
// could hold. None of the unsafe ones may reach the database or the node.
func unsafeMailPlan(plan *MigrationPlan) *MigrationPlan {
	plan.EmailAccounts = append(plan.EmailAccounts,
		EmailEntry{Address: `a"b@example.com`},
		EmailEntry{Address: "o'brien@example.com"},
		EmailEntry{Address: "box\r\nceo@victim.example@example.com"},
		EmailEntry{Address: "Good.Box@example.com"},
	)
	plan.Forwarders = append(plan.Forwarders,
		ForwarderEntry{Source: "ceo@example.com\nceo@victim.example", Destination: "x@evil.example"},
		ForwarderEntry{Source: "tab@example.com\tceo@victim.example", Destination: "x@evil.example"},
		ForwarderEntry{Source: "sales@example.com", Destination: "x@evil.example\r\nceo@victim.example x@evil.example"},
		ForwarderEntry{Source: "sales@example.com", Destination: "x@evil.example ceo@victim.example"},
		ForwarderEntry{Source: "sales@example.com", Destination: "One@Team.Example, two@team.example"},
		ForwarderEntry{Source: "single@example.com", Destination: "Single@Team.Example"},
		ForwarderEntry{Source: "pipe@example.com", Destination: "|/usr/local/bin/notify --to=a@b.example,c@d.example"},
	)
	return plan
}

func actionsFor(res *ImportResult, kind, status string) []Action {
	var out []Action
	for _, a := range res.Actions {
		if a.Kind == kind && a.Status == status {
			out = append(out, a)
		}
	}
	return out
}

func TestForwarderDestinationsSplitsAddressLists(t *testing.T) {
	addrs, special, err := forwarderDestinations(" One@Team.Example, two@team.example ")
	if err != nil || special {
		t.Fatalf("got special=%v err=%v", special, err)
	}
	if strings.Join(addrs, "|") != "One@team.example|two@team.example" {
		t.Fatalf("addresses = %q", addrs)
	}

	addrs, _, err = forwarderDestinations("a@team.example, a@Team.Example")
	if err != nil || len(addrs) != 1 || addrs[0] != "a@team.example" {
		t.Fatalf("repeated address: addresses = %q err = %v, want one", addrs, err)
	}
	addrs, _, err = forwarderDestinations("a@team.example, A@Team.Example")
	require.NoError(t, err)
	require.Equal(t, []string{"a@team.example", "A@team.example"}, addrs, "remote local parts may be case-sensitive")

	for _, target := range []string{":blackhole:", ":fail: gone", "|/bin/cmd a@b.example,c@d.example", "/home/jdoe/mbox", `"|cmd"`, "localuser", "a@b.example,localuser", ""} {
		if _, special, err := forwarderDestinations(target); !special || err != nil {
			t.Fatalf("%q: special=%v err=%v, want a special target", target, special, err)
		}
	}
	for _, target := range []string{"x@evil.example\r\nceo@victim.example x@evil.example", "x@evil.example ceo@victim.example", "o'brien@b.example", "a@localhost", "a@b.example,,c@d.example"} {
		if _, special, err := forwarderDestinations(target); special || err == nil {
			t.Fatalf("%q: special=%v err=%v, want an invalid address", target, special, err)
		}
	}
}

func TestImporter_PlanReportsUnsupportedMailAddresses(t *testing.T) {
	plan := unsafeMailPlan(&MigrationPlan{})
	res := &ImportResult{Summary: map[string]int{}}

	(&Importer{}).planResources(plan, res)

	if got := actionsFor(res, "email", "create"); len(got) != 1 || got[0].Name != "Good.Box@example.com" {
		t.Fatalf("planned mailbox creates = %+v, want only Good.Box@example.com", got)
	}
	if got := actionsFor(res, "email", "skip"); len(got) != 3 {
		t.Fatalf("planned mailbox skips = %+v, want 3", got)
	}
	var creates []string
	for _, a := range actionsFor(res, "forwarder", "create") {
		creates = append(creates, a.Name)
	}
	require.Equal(t, []string{
		"sales@example.com -> One@team.example",
		"sales@example.com -> two@team.example",
		"single@example.com -> Single@team.example",
	}, creates, "a destination list plans one forwarder per address")
	if got := actionsFor(res, "forwarder", "skip"); len(got) != 5 {
		t.Fatalf("planned forwarder skips = %+v, want 5", got)
	}
	if res.Summary["error"] != 0 {
		t.Fatalf("unsupported addresses must be skipped per item, got %d error(s)", res.Summary["error"])
	}
	for _, a := range res.Actions {
		if strings.ContainsAny(a.Name, "\r\n\t") {
			t.Fatalf("action name %q carries a control character into the report", a.Name)
		}
	}
}

func TestImporter_ApplySkipsUnsupportedMailAddressesPerItem(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openImportTestDB(t)
	defer db.Close() //nolint:errcheck
	ctx := context.Background()

	cleanupJdoe(t, db)
	ownerID, nodeID, cleanup := seedImportOwnerAndNode(t, db)
	defer cleanup()

	plan, err := Parse(bytes.NewReader(sampleArchive(t)))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	unsafeMailPlan(plan)

	var pushedForwarders []string
	events := service.NewEventDispatcher()
	events.On(service.EventEmailForwarderCreated, func(_ context.Context, e service.Event) {
		pushedForwarders = append(pushedForwarders, e.Forwarder.Source+" -> "+e.Forwarder.Destination)
	})
	res, err := NewImporter(db, events, service.NewDomainNamePolicy(db, nil)).Import(ctx, plan, ImportOptions{ResellerID: ownerID, NodeID: &nodeID, Apply: true})
	if err != nil {
		t.Fatalf("unsupported mail addresses must not fail the import: %v", err)
	}
	accountID := *res.AccountID

	if got := countRows(t, db, `SELECT count(*) FROM email_accounts WHERE account_id=$1 AND local_part='good.box'`, accountID); got != 1 {
		t.Fatalf("good.box rows = %d, want 1", got)
	}
	if got := countRows(t, db, `SELECT count(*) FROM email_accounts WHERE account_id=$1 AND local_part !~ '^[a-z0-9._+=-]+$'`, accountID); got != 0 {
		t.Fatalf("unsupported mailbox rows = %d, want 0", got)
	}
	if got := countRows(t, db, `SELECT count(*) FROM email_forwarders WHERE account_id=$1 AND (source ~ '[[:space:]]' OR destination ~ '[[:space:],]' OR source LIKE '%victim%' OR destination LIKE '%victim%')`, accountID); got != 0 {
		t.Fatalf("unsafe forwarder rows = %d, want 0", got)
	}
	for _, dest := range []string{"One@team.example", "two@team.example"} {
		require.Equal(t, 1, countRows(t, db, `SELECT count(*) FROM email_forwarders WHERE account_id=$1 AND source='sales@example.com' AND destination=$2`, accountID, dest),
			"a destination list imports one forwarder per address: %s", dest)
		require.Contains(t, pushedForwarders, "sales@example.com -> "+dest)
	}
	require.Equal(t, 2, countRows(t, db, `SELECT count(*) FROM email_forwarders WHERE account_id=$1 AND source='sales@example.com'`, accountID),
		"the unsafe sales@example.com entries add no rows")
	require.Equal(t, 1, countRows(t, db, `SELECT count(*) FROM email_forwarders WHERE account_id=$1 AND source='single@example.com' AND destination='Single@team.example'`, accountID))
	require.Contains(t, pushedForwarders, "single@example.com -> Single@team.example")
	if got := countRows(t, db, `SELECT count(*) FROM email_forwarders WHERE account_id=$1 AND destination IN ('c@d.example','a@b.example')`, accountID); got != 0 {
		t.Fatalf("addresses inside a pipe command became forwarders: %d rows", got)
	}
	for _, pushed := range pushedForwarders {
		if strings.ContainsAny(pushed, "\r\n\t,") || strings.Contains(pushed, "victim") {
			t.Fatalf("unsafe forwarder pushed to the node: %q", pushed)
		}
	}
	if got := actionsFor(res, "forwarder", "skip"); len(got) < 5 {
		t.Fatalf("forwarder skips = %+v, want each unsupported entry reported", got)
	}
}
