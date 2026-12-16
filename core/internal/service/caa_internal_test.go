package service

import (
	"context"
	"database/sql"
	"sort"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func TestPlanCAARecords(t *testing.T) {
	issuers := []string{"letsencrypt.org", "sectigo.com"}
	managed := func(name, content string) models.DnsRecord {
		return models.DnsRecord{ID: uuid.New(), Type: "CAA", Name: name, Content: content, Managed: true}
	}
	contents := func(recs []models.DnsRecord) []string {
		out := []string{}
		for _, r := range recs {
			out = append(out, r.Content)
		}
		return out
	}

	t.Run("empty zone gets one row per issuer", func(t *testing.T) {
		create, remove := planCAARecords("example.com", nil, issuers)
		assert.Equal(t, []string{`0 issue "letsencrypt.org"`, `0 issue "sectigo.com"`}, contents(create))
		assert.Empty(t, remove)
		for _, r := range create {
			assert.Equal(t, "@", r.Name)
			assert.Equal(t, "CAA", r.Type)
			assert.True(t, r.Managed)
		}
	})
	t.Run("rows in place are kept and a stale one removed", func(t *testing.T) {
		le := managed("@", `0 issue "letsencrypt.org"`)
		old := managed("example.com.", `0 issue "old.example"`)
		create, remove := planCAARecords("example.com", []models.DnsRecord{le, old}, issuers)
		assert.Equal(t, []string{`0 issue "sectigo.com"`}, contents(create))
		assert.Equal(t, []models.DnsRecord{old}, remove)
	})
	t.Run("off removes the panel rows", func(t *testing.T) {
		le := managed("@", `0 issue "letsencrypt.org"`)
		create, remove := planCAARecords("example.com", []models.DnsRecord{le}, nil)
		assert.Empty(t, create)
		assert.Equal(t, []models.DnsRecord{le}, remove)
	})
	t.Run("a tenant apex CAA replaces the panel rows", func(t *testing.T) {
		le := managed("@", `0 issue "letsencrypt.org"`)
		own := models.DnsRecord{ID: uuid.New(), Type: "caa", Name: "EXAMPLE.com.", Content: `0 issue "digicert.com"`}
		create, remove := planCAARecords("example.com", []models.DnsRecord{le, own}, issuers)
		assert.Empty(t, create)
		assert.Equal(t, []models.DnsRecord{le}, remove, "the tenant row stays")
	})
	t.Run("a tenant CAA below the apex does not count", func(t *testing.T) {
		sub := models.DnsRecord{ID: uuid.New(), Type: "CAA", Name: "shop", Content: `0 issue "digicert.com"`}
		create, remove := planCAARecords("example.com", []models.DnsRecord{sub}, issuers)
		assert.Len(t, create, 2)
		assert.Empty(t, remove)
	})
}

// memSettings is an in-memory system_settings, so these tests never touch
// the installation-wide keys other packages' tests read.
type memSettings struct {
	mu sync.Mutex
	m  map[string]string
}

func (s *memSettings) Get(_ context.Context, key string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.m[key], nil
}

func (s *memSettings) Set(_ context.Context, key, value string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.m[key] = value
	return nil
}

type caaTestEnv struct {
	db     *sql.DB
	svc    *CAAService
	zones  []uuid.UUID
	pushed map[uuid.UUID]int
}

// newCAATestEnv builds a CAA service whose ReconcileAll walks only the
// zones this test adds.
func newCAATestEnv(t *testing.T) *caaTestEnv {
	t.Helper()
	db := clusterTestDB(t)
	env := &caaTestEnv{db: db, pushed: map[uuid.UUID]int{}}
	events := NewEventDispatcher()
	events.On(EventDomainDnsChanged, func(_ context.Context, e Event) { env.pushed[e.Domain.ID]++ })
	env.svc = NewCAAService(db, events)
	env.svc.settings = &memSettings{m: map[string]string{}}
	env.svc.listZones = func(context.Context) ([]uuid.UUID, error) { return env.zones, nil }
	return env
}

// domain adds an unplaced account with one domain and its zone.
func (e *caaTestEnv) domain(t *testing.T) (uuid.UUID, uuid.UUID) {
	t.Helper()
	user, account, domain := uuid.New(), uuid.New(), uuid.New()
	name := uniqueZoneName("caa")
	_, err := e.db.Exec(`INSERT INTO users (id, username, email, password_hash, role) VALUES ($1, $2, $2, 'x', 'account')`, user, user.String())
	require.NoError(t, err)
	_, err = e.db.Exec(`INSERT INTO accounts (id, user_id, reseller_id, main_domain, home_dir, status)
		VALUES ($1, $2, $2, $3, '/home/test', 'active')`, account, user, name)
	require.NoError(t, err)
	_, err = e.db.Exec(`INSERT INTO domains (id, account_id, name, document_root) VALUES ($1, $2, $3, '/home/test/public_html')`, domain, account, name)
	require.NoError(t, err)
	var zone uuid.UUID
	require.NoError(t, e.db.QueryRow(`INSERT INTO dns_zones (domain_id) VALUES ($1) RETURNING id`, domain).Scan(&zone))
	t.Cleanup(func() {
		_, _ = e.db.Exec(`DELETE FROM dns_zones WHERE id = $1`, zone)
		_, _ = e.db.Exec(`DELETE FROM domains WHERE id = $1`, domain)
		_, _ = e.db.Exec(`DELETE FROM accounts WHERE id = $1`, account)
		_, _ = e.db.Exec(`DELETE FROM users WHERE id = $1`, user)
	})
	e.zones = append(e.zones, zone)
	return domain, zone
}

func (e *caaTestEnv) caa(t *testing.T, zone uuid.UUID) []string {
	t.Helper()
	records, err := repo.NewDnsRecordRepo(e.db).ListByZone(t.Context(), zone)
	require.NoError(t, err)
	out := []string{}
	for _, r := range records {
		if r.Type == "CAA" {
			owner := "tenant"
			if r.Managed {
				owner = "panel"
			}
			out = append(out, owner+" "+r.Name+" "+r.Content)
		}
	}
	sort.Strings(out)
	return out
}

func (e *caaTestEnv) serial(t *testing.T, zone uuid.UUID) int64 {
	t.Helper()
	var serial int64
	require.NoError(t, e.db.QueryRow(`SELECT serial FROM dns_zones WHERE id = $1`, zone).Scan(&serial))
	return serial
}

var panelCAA = []string{`panel @ 0 issue "letsencrypt.org"`, `panel @ 0 issue "sectigo.com"`}

// Existing domains get the rows once, except a domain whose tenant already
// publishes an apex CAA. Every changed zone is pushed.
func TestCAABackfillOnce(t *testing.T) {
	env := newCAATestEnv(t)
	plain, plainZone := env.domain(t)
	own, ownZone := env.domain(t)
	require.NoError(t, repo.NewDnsRecordRepo(env.db).Create(t.Context(), &models.DnsRecord{
		ZoneID: ownZone, Type: "CAA", Name: "@", Content: `0 issue "digicert.com"`, TTL: 300,
	}))
	before := env.serial(t, plainZone)

	require.NoError(t, env.svc.BackfillOnce(t.Context()))
	assert.Equal(t, panelCAA, env.caa(t, plainZone))
	assert.Equal(t, []string{`tenant @ 0 issue "digicert.com"`}, env.caa(t, ownZone))
	assert.Greater(t, env.serial(t, plainZone), before)
	assert.Equal(t, 1, env.pushed[plain])
	assert.Zero(t, env.pushed[own], "an untouched zone is not pushed")

	// Once done, a later start does nothing, even for a zone that lost its rows.
	_, err := env.db.Exec(`DELETE FROM dns_records WHERE zone_id = $1 AND type = 'CAA'`, plainZone)
	require.NoError(t, err)
	require.NoError(t, env.svc.BackfillOnce(t.Context()))
	assert.Empty(t, env.caa(t, plainZone))
	assert.Equal(t, 1, env.pushed[plain])
}

// The operator's extra issuers are published on every domain with the
// setting on, and removing one takes its row away again.
func TestCAAExtraIssuers(t *testing.T) {
	env := newCAATestEnv(t)
	on, onZone := env.domain(t)
	off, offZone := env.domain(t)
	require.NoError(t, repo.NewDomainRepo(env.db).SetCAAEnabled(t.Context(), off, false))

	saved, err := env.svc.SetExtraIssuers(t.Context(), []string{" CA.Example.NET. ", "sectigo.com", "ca.example.net"})
	require.NoError(t, err)
	assert.Equal(t, []string{"ca.example.net"}, saved, "normalized, defaults and duplicates dropped")
	require.NoError(t, env.svc.ReconcileAll(t.Context()))
	assert.Equal(t, append([]string{`panel @ 0 issue "ca.example.net"`}, panelCAA...), env.caa(t, onZone))
	assert.Empty(t, env.caa(t, offZone))
	assert.Equal(t, 1, env.pushed[on])
	assert.Zero(t, env.pushed[off])

	_, err = env.svc.SetExtraIssuers(t.Context(), nil)
	require.NoError(t, err)
	require.NoError(t, env.svc.ReconcileAll(t.Context()))
	assert.Equal(t, panelCAA, env.caa(t, onZone))
	assert.Equal(t, 2, env.pushed[on])

	extra, err := env.svc.ExtraIssuers(t.Context())
	require.NoError(t, err)
	assert.Empty(t, extra)
}

func TestNormalizeCAAIssuersRefusesNonDomains(t *testing.T) {
	for _, v := range []string{"", "localhost", "https://ca.example", "ca.example.net;x", `ca"x.example`, "192.0.2.1", "*.example.net"} {
		_, err := NormalizeCAAIssuers([]string{v})
		assert.ErrorIs(t, err, ErrInvalidCAAIssuers, v)
	}
	many := make([]string, CAAMaxExtraIssuers+1)
	for i := range many {
		many[i] = uuid.NewString()[:8] + ".example.net"
	}
	_, err := NormalizeCAAIssuers(many)
	assert.ErrorIs(t, err, ErrInvalidCAAIssuers)
}
