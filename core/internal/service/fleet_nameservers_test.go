package service

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

type fakeNSSettings struct {
	mu             sync.Mutex
	values         map[string]string
	settingCreates int
}

func (f *fakeNSSettings) Get(_ context.Context, key string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.values[key], nil
}

func (f *fakeNSSettings) CreateAll(_ context.Context, pairs map[string]string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for k := range pairs {
		if _, ok := f.values[k]; ok {
			return false, nil
		}
	}
	for k, v := range pairs {
		f.values[k] = v
	}
	if _, ok := pairs[FleetNameserversKey]; ok {
		f.settingCreates++
	}
	return true, nil
}

func (f *fakeNSSettings) UpdateIfJSONRevision(_ context.Context, key string, revision int64, value string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cur, ok := f.values[key]
	if !ok {
		return false, nil
	}
	var stored struct {
		Revision int64 `json:"revision"`
	}
	if err := json.Unmarshal([]byte(cur), &stored); err != nil {
		return false, err
	}
	if stored.Revision != revision {
		return false, nil
	}
	f.values[key] = value
	return true, nil
}

type fakeNSNodes struct {
	nodes map[uuid.UUID]models.Node
}

func (f *fakeNSNodes) FindByID(_ context.Context, id uuid.UUID) (*models.Node, error) {
	n, ok := f.nodes[id]
	if !ok {
		return nil, nil
	}
	return &n, nil
}

func (f *fakeNSNodes) ListDNSEnabled(_ context.Context) ([]models.Node, error) {
	var out []models.Node
	for _, n := range f.nodes {
		if n.DNSEnabled && n.Status == models.NodeStatusActive {
			out = append(out, n)
		}
	}
	return out, nil
}

func (f *fakeNSNodes) add(id uuid.UUID, hostname string, status string, dns bool) uuid.UUID {
	f.nodes[id] = models.Node{ID: id, Name: "node-" + id.String()[:8], Hostname: hostname, Status: status, DNSEnabled: dns}
	return id
}

func newTestFleetNS() (*FleetNameserverService, *fakeNSSettings, *fakeNSNodes) {
	settings := &fakeNSSettings{values: map[string]string{}}
	nodes := &fakeNSNodes{nodes: map[uuid.UUID]models.Node{}}
	return &FleetNameserverService{
		settings: settings,
		nodes:    nodes,
		logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
	}, settings, nodes
}

func nodeID(n int) uuid.UUID {
	return uuid.MustParse(fmt.Sprintf("00000000-0000-0000-0000-%012d", n))
}

func TestNormalizeNameserverName(t *testing.T) {
	ok := map[string]string{
		"NS1.Example.COM.":       "ns1.example.com",
		"ns1.example.com":        "ns1.example.com",
		" ns-2.phpanel.example ": "ns-2.phpanel.example",
		"xn--bcher-kva.example":  "xn--bcher-kva.example",
	}
	for in, want := range ok {
		got, err := NormalizeNameserverName(in)
		require.NoErrorf(t, err, "input %q", in)
		assert.Equalf(t, want, got, "input %q", in)
	}

	bad := []string{
		"",
		".",
		"192.0.2.1",
		"192.0.2.1.",
		"2001:db8::1",
		"*.example.com",
		"ns1..example.com",
		".example.com",
		strings.Repeat("a", 64) + ".example.com",
		strings.Repeat(strings.Repeat("a", 63)+".", 4) + "com",
		"ns1.bücher.example",
		"localhost",
		"ns1_x.example.com",
		"-ns1.example.com",
	}
	for _, in := range bad {
		_, err := NormalizeNameserverName(in)
		assert.ErrorIsf(t, err, ErrInvalidFleetNameservers, "input %q", in)
	}
}

func TestFleetNameserversSaveRejectsInvalidLists(t *testing.T) {
	svc, settings, nodes := newTestFleetNS()
	a := nodes.add(nodeID(1), "a.example.com", models.NodeStatusActive, true)
	b := nodes.add(nodeID(2), "b.example.com", models.NodeStatusActive, true)
	c := nodes.add(nodeID(3), "c.example.com", models.NodeStatusActive, true)
	d := nodes.add(nodeID(4), "d.example.com", models.NodeStatusActive, true)
	e := nodes.add(nodeID(5), "e.example.com", models.NodeStatusActive, true)
	inactive := nodes.add(nodeID(6), "f.example.com", models.NodeStatusDisabled, true)
	noDNS := nodes.add(nodeID(7), "g.example.com", models.NodeStatusActive, false)

	cases := map[string][]FleetNameserver{
		"empty": nil,
		"five entries": {
			{Name: "ns1.example.com", NodeID: a}, {Name: "ns2.example.com", NodeID: b},
			{Name: "ns3.example.com", NodeID: c}, {Name: "ns4.example.com", NodeID: d},
			{Name: "ns5.example.com", NodeID: e},
		},
		"duplicate after normalization": {
			{Name: "ns1.example.com", NodeID: a}, {Name: "NS1.Example.com.", NodeID: b},
		},
		"same node twice": {
			{Name: "ns1.example.com", NodeID: a}, {Name: "ns2.example.com", NodeID: a},
		},
		"inactive node":    {{Name: "ns1.example.com", NodeID: inactive}},
		"dns disabled":     {{Name: "ns1.example.com", NodeID: noDNS}},
		"unknown node":     {{Name: "ns1.example.com", NodeID: nodeID(99)}},
		"invalid name":     {{Name: "*.example.com", NodeID: a}},
		"ip literal name":  {{Name: "192.0.2.1", NodeID: a}},
		"missing node id":  {{Name: "ns1.example.com"}},
		"single label":     {{Name: "ns1", NodeID: a}},
		"empty label name": {{Name: "ns1..example.com", NodeID: a}},
	}
	for name, entries := range cases {
		t.Run(name, func(t *testing.T) {
			_, _, err := svc.Save(t.Context(), entries)
			require.ErrorIs(t, err, ErrInvalidFleetNameservers)
			assert.Empty(t, settings.values, "a rejected save must not write")
		})
	}
}

func TestFleetNameserversSaveIncrementsRevision(t *testing.T) {
	svc, settings, nodes := newTestFleetNS()
	a := nodes.add(nodeID(1), "a.example.com", models.NodeStatusActive, true)
	b := nodes.add(nodeID(2), "b.example.com", models.NodeStatusActive, true)

	_, err := svc.Load(t.Context())
	require.ErrorIs(t, err, ErrFleetNameserversUnset)

	got, _, err := svc.Save(t.Context(), []FleetNameserver{
		{Name: "NS1.Example.COM.", NodeID: a}, {Name: "ns2.example.com", NodeID: b},
	})
	require.NoError(t, err)
	assert.Equal(t, int64(1), got.Revision)
	assert.Equal(t, []FleetNameserver{{Name: "ns1.example.com", NodeID: a}, {Name: "ns2.example.com", NodeID: b}}, got.Entries)
	assert.JSONEq(t, `{"version":1,"revision":1,"entries":[
		{"name":"ns1.example.com","node_id":"`+a.String()+`"},
		{"name":"ns2.example.com","node_id":"`+b.String()+`"}]}`, settings.values[FleetNameserversKey])

	got, _, err = svc.Save(t.Context(), []FleetNameserver{{Name: "ns9.example.com", NodeID: b}})
	require.NoError(t, err)
	assert.Equal(t, int64(2), got.Revision)

	loaded, err := svc.Load(t.Context())
	require.NoError(t, err)
	assert.Equal(t, got, loaded)
	assert.Equal(t, []string{"ns9.example.com."}, loaded.AbsoluteNames())
}

func TestFleetNameserversSaveAtRevisionRejectsStale(t *testing.T) {
	svc, _, nodes := newTestFleetNS()
	a := nodes.add(nodeID(1), "a.example.com", models.NodeStatusActive, true)
	entries := []FleetNameserver{{Name: "ns1.example.com", NodeID: a}}

	_, _, err := svc.SaveAtRevision(t.Context(), 1, entries)
	require.ErrorIs(t, err, ErrFleetNameserversConflict, "revision 1 does not exist yet")

	first, _, err := svc.SaveAtRevision(t.Context(), 0, entries)
	require.NoError(t, err)
	assert.Equal(t, int64(1), first.Revision)

	_, _, err = svc.SaveAtRevision(t.Context(), 0, entries)
	require.ErrorIs(t, err, ErrFleetNameserversConflict, "a second create must not overwrite")

	second, _, err := svc.SaveAtRevision(t.Context(), 1, entries)
	require.NoError(t, err)
	assert.Equal(t, int64(2), second.Revision)

	_, _, err = svc.SaveAtRevision(t.Context(), 1, entries)
	require.ErrorIs(t, err, ErrFleetNameserversConflict, "stale revision")
}

func TestFleetNameserversEnsureSeeded(t *testing.T) {
	t.Run("seeds valid nodes ordered by node ID", func(t *testing.T) {
		svc, settings, nodes := newTestFleetNS()
		nodes.add(nodeID(3), "Node-C.Example.com.", models.NodeStatusActive, true)
		nodes.add(nodeID(1), "node-a.example.com", models.NodeStatusActive, true)
		nodes.add(nodeID(2), "node-b.example.com", models.NodeStatusActive, true)
		nodes.add(nodeID(4), "bad host", models.NodeStatusDisabled, true)
		nodes.add(nodeID(5), "bad host", models.NodeStatusActive, false)

		require.NoError(t, svc.EnsureSeeded(t.Context()))
		got, err := svc.Load(t.Context())
		require.NoError(t, err)
		assert.Equal(t, int64(1), got.Revision)
		assert.Equal(t, []FleetNameserver{
			{Name: "node-a.example.com", NodeID: nodeID(1)},
			{Name: "node-b.example.com", NodeID: nodeID(2)},
			{Name: "node-c.example.com", NodeID: nodeID(3)},
		}, got.Entries)
		assert.Equal(t, "seeded", settings.values[fleetNameserversSeededKey])
		assert.Len(t, settings.values, 2)
	})

	for name, tc := range map[string]struct {
		setup   func(*fakeNSNodes)
		outcome string
	}{
		"no nodes": {func(*fakeNSNodes) {}, "skipped_none"},
		"five nodes": {func(n *fakeNSNodes) {
			for i := 1; i <= 5; i++ {
				n.add(nodeID(i), fmt.Sprintf("n%d.example.com", i), models.NodeStatusActive, true)
			}
		}, "skipped_too_many"},
		"one invalid hostname": {func(n *fakeNSNodes) {
			n.add(nodeID(1), "a.example.com", models.NodeStatusActive, true)
			n.add(nodeID(2), "localhost", models.NodeStatusActive, true)
		}, "skipped_invalid"},
		"duplicate hostnames": {func(n *fakeNSNodes) {
			n.add(nodeID(1), "a.example.com", models.NodeStatusActive, true)
			n.add(nodeID(2), "A.example.com.", models.NodeStatusActive, true)
		}, "skipped_invalid"},
	} {
		t.Run("writes only the marker for "+name, func(t *testing.T) {
			svc, settings, nodes := newTestFleetNS()
			tc.setup(nodes)
			require.NoError(t, svc.EnsureSeeded(t.Context()))
			assert.Equal(t, map[string]string{fleetNameserversSeededKey: tc.outcome}, settings.values)
		})
	}

	t.Run("never overwrites an existing setting", func(t *testing.T) {
		svc, settings, nodes := newTestFleetNS()
		nodes.add(nodeID(1), "a.example.com", models.NodeStatusActive, true)
		existing := `{"version":1,"revision":7,"entries":[{"name":"ns1.example.net","node_id":"` + nodeID(1).String() + `"}]}`
		settings.values[FleetNameserversKey] = existing
		require.NoError(t, svc.EnsureSeeded(t.Context()))
		assert.Equal(t, existing, settings.values[FleetNameserversKey])
		assert.Equal(t, "existing", settings.values[fleetNameserversSeededKey])
	})

	t.Run("a skipped attempt is not retried once nodes become valid", func(t *testing.T) {
		svc, settings, nodes := newTestFleetNS()
		for i := 1; i <= 5; i++ {
			nodes.add(nodeID(i), fmt.Sprintf("n%d.example.com", i), models.NodeStatusActive, true)
		}
		require.NoError(t, svc.EnsureSeeded(t.Context()))
		delete(nodes.nodes, nodeID(5))

		require.NoError(t, svc.EnsureSeeded(t.Context()))
		_, err := svc.Load(t.Context())
		require.ErrorIs(t, err, ErrFleetNameserversUnset)
		assert.Equal(t, map[string]string{fleetNameserversSeededKey: "skipped_too_many"}, settings.values)
	})

	t.Run("concurrent starters write one marker and seed once", func(t *testing.T) {
		svc, settings, nodes := newTestFleetNS()
		nodes.add(nodeID(1), "a.example.com", models.NodeStatusActive, true)
		nodes.add(nodeID(2), "b.example.com", models.NodeStatusActive, true)
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() { assert.NoError(t, svc.EnsureSeeded(t.Context())) })
		}
		wg.Wait()
		assert.Equal(t, 1, settings.settingCreates)
		assert.Equal(t, "seeded", settings.values[fleetNameserversSeededKey])
		got, err := svc.Load(t.Context())
		require.NoError(t, err)
		assert.Equal(t, int64(1), got.Revision)
	})
}
