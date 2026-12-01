package service

import (
	"net/netip"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/prototext"
	"google.golang.org/protobuf/proto"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"
	"github.com/pidginhost/phpanel/core/internal/repo"
)

var (
	snapH = uuid.MustParse("00000000-0000-4000-8000-0000000000a1") // hosting publisher (ns1)
	snapD = uuid.MustParse("00000000-0000-4000-8000-0000000000d2") // DNS-only publisher (ns2)
	snapX = uuid.MustParse("00000000-0000-4000-8000-0000000000e3") // hidden primary
	snapW = uuid.MustParse("00000000-0000-4000-8000-0000000000f4") // former participant
)

func snapNode(id uuid.UUID, pin byte, addrs ...string) ClusterNode {
	n := ClusterNode{ID: id, Pin: seqBytes(pin)}
	for _, a := range addrs {
		n.Addrs = append(n.Addrs, netip.MustParseAddr(a))
	}
	return n
}

func snapKey(t *testing.T, id uuid.UUID, gen int, secret byte) repo.TSIGKey {
	t.Helper()
	name, err := repo.TSIGKeyName(id, gen)
	require.NoError(t, err)
	return repo.TSIGKey{Name: name, Secret: seqBytes(secret)}
}

// topologyAView is cluster8 (snapH) hosting and publishing ns1 and a
// DNS-only VM (snapD) publishing ns2.
func topologyAView(t *testing.T) *ClusterView {
	return &ClusterView{
		Membership: ClusterMembership{Revision: 3, Active: []uuid.UUID{snapH, snapD}},
		Nodes: map[uuid.UUID]ClusterNode{
			snapH: snapNode(snapH, 0x10, "192.0.2.1", "2001:db8::1"),
			snapD: snapNode(snapD, 0x20, "198.51.100.2", "2001:db8::2"),
		},
		Zones: []ClusterZone{
			{Name: "b.example.com", PrimaryNodeID: snapH, Confirmed: true, Verified: true},
			{Name: "a.example.com", PrimaryNodeID: snapH, Confirmed: true, Verified: true},
		},
		Keys: map[uuid.UUID]repo.TSIGKey{snapH: snapKey(t, snapH, 1, 0x80)},
	}
}

func withDigest(t *testing.T, req *agentv1.ApplyDNSClusterRequest) *agentv1.ApplyDNSClusterRequest {
	t.Helper()
	sum, err := ClusterDigest(req)
	require.NoError(t, err)
	req.Digest = sum[:]
	return req
}

// buildValid builds nodeID's snapshot and runs it through the agent's
// validator, as the agent would on receipt.
func buildValid(t *testing.T, v *ClusterView, nodeID uuid.UUID) *agentv1.ApplyDNSClusterRequest {
	t.Helper()
	req, participates, err := BuildNodeSnapshot(v, nodeID)
	require.NoError(t, err)
	require.True(t, participates)
	sent := proto.CloneOf(req)
	sent.Generation = 1
	_, err = agentValidate(sent, nodeID.String())
	require.NoError(t, err, "agent would reject the snapshot for %s", nodeID)
	return req
}

func assertSnapshot(t *testing.T, want, got *agentv1.ApplyDNSClusterRequest) {
	t.Helper()
	assert.Equal(t, prototext.Format(withDigest(t, want)), prototext.Format(got))
}

func TestClusterSnapshotTopologyA(t *testing.T) {
	v := topologyAView(t)
	keyH := v.Keys[snapH]
	pubAddrs := []string{"192.0.2.1", "198.51.100.2", "2001:db8::1", "2001:db8::2"}

	assertSnapshot(t, &agentv1.ApplyDNSClusterRequest{
		NodeId:   snapH.String(),
		TsigKeys: []*agentv1.DNSClusterTSIGKey{{Name: keyH.Name, Secret: keyH.Secret}},
		Peers: []*agentv1.DNSClusterPeer{
			{NodeId: snapD.String(), Addresses: []string{"198.51.100.2", "2001:db8::2"}, Pins: [][]byte{seqBytes(0x20)}},
		},
		Primary:            &agentv1.DNSClusterPrimaryRole{TsigKey: keyH.Name, PublisherNodeIds: []string{snapD.String()}},
		PublisherAddresses: pubAddrs,
		LocalAddresses:     []string{"192.0.2.1", "2001:db8::1"},
	}, buildValid(t, v, snapH))

	assertSnapshot(t, &agentv1.ApplyDNSClusterRequest{
		NodeId:   snapD.String(),
		TsigKeys: []*agentv1.DNSClusterTSIGKey{{Name: keyH.Name, Secret: keyH.Secret}},
		Peers: []*agentv1.DNSClusterPeer{
			{NodeId: snapH.String(), Addresses: []string{"192.0.2.1", "2001:db8::1"}, Pins: [][]byte{seqBytes(0x10)}},
		},
		Upstreams: []*agentv1.DNSClusterUpstream{{PrimaryNodeId: snapH.String(), TsigKey: keyH.Name}},
		Secondaries: []*agentv1.DNSClusterSecondaryZone{
			{Zone: "a.example.com", PrimaryNodeId: snapH.String()},
			{Zone: "b.example.com", PrimaryNodeId: snapH.String()},
		},
		PublisherAddresses: pubAddrs,
		LocalAddresses:     []string{"198.51.100.2", "2001:db8::2"},
	}, buildValid(t, v, snapD))

	assert.Equal(t, []uuid.UUID{snapH, snapD}, v.Targets())
	assert.Empty(t, v.MissingKeys())
}

// The hidden primary snapX hosts zones but publishes no name; snapD also
// hosts one zone, so snapH and snapD each pull from the other with the
// other's key while serving their own zones under their own key.
func TestClusterSnapshotHiddenPrimary(t *testing.T) {
	v := topologyAView(t)
	v.Nodes[snapX] = snapNode(snapX, 0x30, "203.0.113.3")
	v.Keys[snapX] = snapKey(t, snapX, 2, 0x90)
	v.Keys[snapD] = snapKey(t, snapD, 1, 0xa0)
	v.Zones = append(v.Zones,
		ClusterZone{Name: "hidden.example.net", PrimaryNodeID: snapX, Confirmed: true},
		ClusterZone{Name: "dns.example.org", PrimaryNodeID: snapD, Confirmed: true},
	)
	keyH, keyD, keyX := v.Keys[snapH], v.Keys[snapD], v.Keys[snapX]
	peerH := &agentv1.DNSClusterPeer{NodeId: snapH.String(), Addresses: []string{"192.0.2.1", "2001:db8::1"}, Pins: [][]byte{seqBytes(0x10)}}
	peerD := &agentv1.DNSClusterPeer{NodeId: snapD.String(), Addresses: []string{"198.51.100.2", "2001:db8::2"}, Pins: [][]byte{seqBytes(0x20)}}
	peerX := &agentv1.DNSClusterPeer{NodeId: snapX.String(), Addresses: []string{"203.0.113.3"}, Pins: [][]byte{seqBytes(0x30)}}
	pubAddrs := []string{"192.0.2.1", "198.51.100.2", "2001:db8::1", "2001:db8::2"}

	assertSnapshot(t, &agentv1.ApplyDNSClusterRequest{
		NodeId: snapH.String(),
		TsigKeys: []*agentv1.DNSClusterTSIGKey{
			{Name: keyH.Name, Secret: keyH.Secret}, {Name: keyD.Name, Secret: keyD.Secret}, {Name: keyX.Name, Secret: keyX.Secret},
		},
		Peers:   []*agentv1.DNSClusterPeer{peerD, peerX},
		Primary: &agentv1.DNSClusterPrimaryRole{TsigKey: keyH.Name, PublisherNodeIds: []string{snapD.String()}},
		Upstreams: []*agentv1.DNSClusterUpstream{
			{PrimaryNodeId: snapD.String(), TsigKey: keyD.Name},
			{PrimaryNodeId: snapX.String(), TsigKey: keyX.Name},
		},
		Secondaries: []*agentv1.DNSClusterSecondaryZone{
			{Zone: "dns.example.org", PrimaryNodeId: snapD.String()},
			{Zone: "hidden.example.net", PrimaryNodeId: snapX.String()},
		},
		PublisherAddresses: pubAddrs,
		LocalAddresses:     []string{"192.0.2.1", "2001:db8::1"},
	}, buildValid(t, v, snapH))

	assertSnapshot(t, &agentv1.ApplyDNSClusterRequest{
		NodeId: snapD.String(),
		TsigKeys: []*agentv1.DNSClusterTSIGKey{
			{Name: keyH.Name, Secret: keyH.Secret}, {Name: keyD.Name, Secret: keyD.Secret}, {Name: keyX.Name, Secret: keyX.Secret},
		},
		Peers:   []*agentv1.DNSClusterPeer{peerH, peerX},
		Primary: &agentv1.DNSClusterPrimaryRole{TsigKey: keyD.Name, PublisherNodeIds: []string{snapH.String()}},
		Upstreams: []*agentv1.DNSClusterUpstream{
			{PrimaryNodeId: snapH.String(), TsigKey: keyH.Name},
			{PrimaryNodeId: snapX.String(), TsigKey: keyX.Name},
		},
		Secondaries: []*agentv1.DNSClusterSecondaryZone{
			{Zone: "a.example.com", PrimaryNodeId: snapH.String()},
			{Zone: "b.example.com", PrimaryNodeId: snapH.String()},
			{Zone: "hidden.example.net", PrimaryNodeId: snapX.String()},
		},
		PublisherAddresses: pubAddrs,
		LocalAddresses:     []string{"198.51.100.2", "2001:db8::2"},
	}, buildValid(t, v, snapD))

	// The hidden primary gets only its own key and only publishers as peers.
	assertSnapshot(t, &agentv1.ApplyDNSClusterRequest{
		NodeId:             snapX.String(),
		TsigKeys:           []*agentv1.DNSClusterTSIGKey{{Name: keyX.Name, Secret: keyX.Secret}},
		Peers:              []*agentv1.DNSClusterPeer{peerH, peerD},
		Primary:            &agentv1.DNSClusterPrimaryRole{TsigKey: keyX.Name, PublisherNodeIds: []string{snapH.String(), snapD.String()}},
		PublisherAddresses: pubAddrs,
		LocalAddresses:     []string{"203.0.113.3"},
	}, buildValid(t, v, snapX))

	assert.Equal(t, []uuid.UUID{snapH, snapD, snapX}, v.Targets())
}

func TestClusterSnapshotCandidateExcludedFromACME(t *testing.T) {
	v := topologyAView(t)
	v.Membership = ClusterMembership{Revision: 4, Active: []uuid.UUID{snapH}, Candidate: []uuid.UUID{snapD}}

	h := buildValid(t, v, snapH)
	d := buildValid(t, v, snapD)
	// Active self is listed; the candidate never is, not even to itself.
	assert.Equal(t, []string{"192.0.2.1", "2001:db8::1"}, h.GetPublisherAddresses())
	assert.Equal(t, []string{"192.0.2.1", "2001:db8::1"}, d.GetPublisherAddresses())
	// The candidate still receives transfer permissions and every zone.
	assert.Equal(t, []string{snapD.String()}, h.GetPrimary().GetPublisherNodeIds())
	assert.Len(t, d.GetSecondaries(), 2)
}

func TestClusterSnapshotPendingPrimaryPermissions(t *testing.T) {
	v := topologyAView(t)
	v.Nodes[snapX] = snapNode(snapX, 0x30, "203.0.113.3")
	v.Keys[snapX] = snapKey(t, snapX, 1, 0x90)
	v.Zones = append(v.Zones, ClusterZone{Name: "new.example.net", PrimaryNodeID: snapX})

	// The pending primary already permits every publisher.
	x := buildValid(t, v, snapX)
	assert.Equal(t, v.Keys[snapX].Name, x.GetPrimary().GetTsigKey())
	assert.Equal(t, []string{snapH.String(), snapD.String()}, x.GetPrimary().GetPublisherNodeIds())

	// Publishers do not copy the unconfirmed zone, but already pull from the
	// pending primary: its key, peer and upstream are in place, so both ends
	// can probe each other before the first transfer.
	for _, id := range []uuid.UUID{snapH, snapD} {
		req := buildValid(t, v, id)
		for _, s := range req.GetSecondaries() {
			assert.NotEqual(t, "new.example.net", s.GetZone())
		}
		assert.True(t, slices.ContainsFunc(req.GetUpstreams(), func(u *agentv1.DNSClusterUpstream) bool {
			return proto.Equal(u, &agentv1.DNSClusterUpstream{PrimaryNodeId: snapX.String(), TsigKey: v.Keys[snapX].Name})
		}), "upstream of %s", id)
		assert.True(t, slices.ContainsFunc(req.GetTsigKeys(), func(k *agentv1.DNSClusterTSIGKey) bool {
			return proto.Equal(k, &agentv1.DNSClusterTSIGKey{Name: v.Keys[snapX].Name, Secret: v.Keys[snapX].Secret})
		}), "key of %s", id)
		assert.True(t, slices.ContainsFunc(req.GetPeers(), func(p *agentv1.DNSClusterPeer) bool {
			return proto.Equal(p, &agentv1.DNSClusterPeer{NodeId: snapX.String(), Addresses: []string{"203.0.113.3"}, Pins: [][]byte{seqBytes(0x30)}})
		}), "peer of %s", id)
	}
}

// Staging a second publisher while the only primary has no confirmed zone
// yet: the candidate takes part at once with the primary as upstream and
// peer, and the primary lists it. Neither waits for the other to be ready.
func TestClusterSnapshotStagedCandidateBeforeConfirmedZone(t *testing.T) {
	v := topologyAView(t)
	v.Membership = ClusterMembership{Revision: 4, Active: []uuid.UUID{snapH}, Candidate: []uuid.UUID{snapD}}
	v.Zones = []ClusterZone{{Name: "a.example.com", PrimaryNodeID: snapH}}
	keyH := v.Keys[snapH]
	peerH := &agentv1.DNSClusterPeer{NodeId: snapH.String(), Addresses: []string{"192.0.2.1", "2001:db8::1"}, Pins: [][]byte{seqBytes(0x10)}}
	peerD := &agentv1.DNSClusterPeer{NodeId: snapD.String(), Addresses: []string{"198.51.100.2", "2001:db8::2"}, Pins: [][]byte{seqBytes(0x20)}}

	assertSnapshot(t, &agentv1.ApplyDNSClusterRequest{
		NodeId:             snapH.String(),
		TsigKeys:           []*agentv1.DNSClusterTSIGKey{{Name: keyH.Name, Secret: keyH.Secret}},
		Peers:              []*agentv1.DNSClusterPeer{peerD},
		Primary:            &agentv1.DNSClusterPrimaryRole{TsigKey: keyH.Name, PublisherNodeIds: []string{snapD.String()}},
		PublisherAddresses: []string{"192.0.2.1", "2001:db8::1"},
		LocalAddresses:     []string{"192.0.2.1", "2001:db8::1"},
	}, buildValid(t, v, snapH))

	assertSnapshot(t, &agentv1.ApplyDNSClusterRequest{
		NodeId:             snapD.String(),
		TsigKeys:           []*agentv1.DNSClusterTSIGKey{{Name: keyH.Name, Secret: keyH.Secret}},
		Peers:              []*agentv1.DNSClusterPeer{peerH},
		Upstreams:          []*agentv1.DNSClusterUpstream{{PrimaryNodeId: snapH.String(), TsigKey: keyH.Name}},
		PublisherAddresses: []string{"192.0.2.1", "2001:db8::1"},
		LocalAddresses:     []string{"198.51.100.2", "2001:db8::2"},
	}, buildValid(t, v, snapD))
	assert.Equal(t, []uuid.UUID{snapH, snapD}, v.Targets())

	// Confirmation adds only the secondary; the relationship is unchanged.
	v.Zones[0].Confirmed = true
	d := buildValid(t, v, snapD)
	require.Len(t, d.GetSecondaries(), 1)
	assert.True(t, proto.Equal(&agentv1.DNSClusterSecondaryZone{Zone: "a.example.com", PrimaryNodeId: snapH.String()}, d.GetSecondaries()[0]))
	require.Len(t, d.GetPeers(), 1)
	assert.True(t, proto.Equal(peerH, d.GetPeers()[0]))
	require.Len(t, d.GetUpstreams(), 1)
}

func TestClusterSnapshotSinglePublisherIsStandalone(t *testing.T) {
	v := topologyAView(t)
	v.Membership = ClusterMembership{Revision: 1, Active: []uuid.UUID{snapH}}
	for _, id := range []uuid.UUID{snapH, snapD} {
		req, participates, err := BuildNodeSnapshot(v, id)
		require.NoError(t, err)
		assert.False(t, participates)
		assert.Nil(t, req)
	}
	assert.Empty(t, v.Targets())

	// The same node listed twice is still one publisher.
	v.Membership = ClusterMembership{Revision: 2, Active: []uuid.UUID{snapH}, Candidate: []uuid.UUID{snapH}}
	_, participates, err := BuildNodeSnapshot(v, snapH)
	require.NoError(t, err)
	assert.False(t, participates)
}

func TestClusterSnapshotWithdrawingNodeGetsCleanup(t *testing.T) {
	v := topologyAView(t)
	w := snapNode(snapW, 0x40, "203.0.113.4")
	w.Enrolled = true
	v.Nodes[snapW] = w

	req, participates, err := BuildNodeSnapshot(v, snapW)
	require.NoError(t, err)
	require.True(t, participates)
	assertSnapshot(t, &agentv1.ApplyDNSClusterRequest{NodeId: snapW.String()}, req)
	sent := proto.CloneOf(req)
	sent.Generation = 1
	_, err = agentValidate(sent, snapW.String())
	require.NoError(t, err)
	assert.Contains(t, v.Targets(), snapW)

	// Back to one publisher: enrolled nodes are cleaned up, others left alone.
	v.Membership.Active = []uuid.UUID{snapH}
	req, participates, err = BuildNodeSnapshot(v, snapW)
	require.NoError(t, err)
	require.True(t, participates)
	assert.Empty(t, req.GetPeers())
	_, participates, err = BuildNodeSnapshot(v, snapD)
	require.NoError(t, err)
	assert.False(t, participates)
	assert.Equal(t, []uuid.UUID{snapW}, v.Targets())

	// A node never seen in the cluster needs nothing.
	req, participates, err = BuildNodeSnapshot(v, uuid.New())
	require.NoError(t, err)
	assert.False(t, participates)
	assert.Nil(t, req)
}

func TestClusterSnapshotInvalidParticipantBlocks(t *testing.T) {
	v := topologyAView(t)
	bad := v.Nodes[snapD]
	bad.Addrs, bad.Problem = nil, "has an invalid IPv4 address"
	v.Nodes[snapD] = bad
	for _, id := range []uuid.UUID{snapH, snapD} {
		_, _, err := BuildNodeSnapshot(v, id)
		require.Error(t, err)
		assert.Contains(t, err.Error(), snapD.String())
		assert.Contains(t, err.Error(), "invalid IPv4")
	}

	// A broken node outside the cluster does not matter.
	v = topologyAView(t)
	v.Nodes[snapW] = ClusterNode{ID: snapW, Problem: "has an invalid IPv4 address", Enrolled: true}
	buildValid(t, v, snapH)
	buildValid(t, v, snapD)
	req, participates, err := BuildNodeSnapshot(v, snapW)
	require.NoError(t, err)
	assert.True(t, participates)
	assert.Empty(t, req.GetLocalAddresses())

	// An unapproved publisher blocks just the same.
	v = topologyAView(t)
	unapproved := v.Nodes[snapD]
	unapproved.Pin, unapproved.Problem = nil, "has no approved DNS transfer identity"
	v.Nodes[snapD] = unapproved
	_, _, err = BuildNodeSnapshot(v, snapH)
	require.ErrorContains(t, err, "no approved DNS transfer identity")
}

func TestClusterSnapshotFailedUpdateKeepsSecondaries(t *testing.T) {
	v := topologyAView(t)
	// The latest push of a.example.com is unverified, but it was confirmed
	// before, so publishers keep copying it.
	v.Zones[1].Verified = false
	d := buildValid(t, v, snapD)
	assert.Len(t, d.GetSecondaries(), 2)
	assert.Equal(t, "a.example.com", d.GetSecondaries()[0].GetZone())
}

func TestClusterSnapshotMissingKey(t *testing.T) {
	v := topologyAView(t)
	delete(v.Keys, snapH)
	assert.Equal(t, []uuid.UUID{snapH}, v.MissingKeys())
	for _, id := range []uuid.UUID{snapH, snapD} {
		_, _, err := BuildNodeSnapshot(v, id)
		require.ErrorIs(t, err, ErrDNSClusterKeyMissing)
	}
	// A standalone node needs no key.
	v.Membership.Active = []uuid.UUID{snapH}
	assert.Empty(t, v.MissingKeys())
}

func TestClusterSnapshotMissingPublisherBlocks(t *testing.T) {
	v := topologyAView(t)
	delete(v.Nodes, snapD)
	_, _, err := BuildNodeSnapshot(v, snapH)
	require.ErrorContains(t, err, snapD.String()+" does not exist")
}

func TestClusterSnapshotRejectsSharedPeerAddress(t *testing.T) {
	v := topologyAView(t)
	v.Nodes[snapX] = snapNode(snapX, 0x30, "198.51.100.2")
	v.Keys[snapX] = snapKey(t, snapX, 1, 0x90)
	v.Zones = append(v.Zones, ClusterZone{Name: "x.example.net", PrimaryNodeID: snapX, Confirmed: true})
	_, _, err := BuildNodeSnapshot(v, snapH)
	require.ErrorContains(t, err, "198.51.100.2")
}

func TestClusterSnapshotRejectsInvalidZoneName(t *testing.T) {
	v := topologyAView(t)
	v.Zones[0].Name = "Upper.Example.com"
	_, _, err := BuildNodeSnapshot(v, snapD)
	require.ErrorContains(t, err, "Upper.Example.com")
}

// A zone primary that cannot take part is no upstream of the publishers
// and gets no primary role: its agent lacks the capability or is marked
// incompatible, or it has no usable address or approved pin. Publishers
// build as if it held no zones, and its own build names the cause. Once it
// qualifies it is an upstream again from its first snapshot.
func TestClusterSnapshotIneligiblePrimaryLeftOut(t *testing.T) {
	for name, block := range map[string]func(n *ClusterNode){
		"incompatible": func(n *ClusterNode) {
			n.AgentProblem = "runs agent 1.1.0, which does not implement DNS cluster configuration"
		},
		"no capability":   func(n *ClusterNode) { n.AgentProblem = "does not report dns_cluster_v1" },
		"no approved pin": func(n *ClusterNode) { n.Pin, n.Problem = nil, "has no approved DNS transfer identity" },
	} {
		t.Run(name, func(t *testing.T) {
			v := topologyAView(t)
			x := snapNode(snapX, 0x30, "203.0.113.3")
			block(&x)
			v.Nodes[snapX] = x
			v.Zones = append(v.Zones, ClusterZone{Name: "new.example.net", PrimaryNodeID: snapX})
			assert.Empty(t, v.MissingKeys(), "a primary that cannot take part needs no transfer key yet")
			v.Keys[snapX] = snapKey(t, snapX, 1, 0x90)

			without := topologyAView(t)
			for _, id := range []uuid.UUID{snapH, snapD} {
				want, got := buildValid(t, without, id), buildValid(t, v, id)
				assert.True(t, proto.Equal(want, got), "%s builds as if the primary held no zones:\n%s", id, prototext.Format(got))
			}
			_, participates, err := BuildNodeSnapshot(v, snapX)
			require.ErrorIs(t, err, ErrDNSClusterPrimaryBlocked)
			assert.False(t, participates)
			assert.ErrorContains(t, err, snapX.String())
			assert.ErrorContains(t, err, x.Problem+x.AgentProblem)

			v.Nodes[snapX] = snapNode(snapX, 0x30, "203.0.113.3")
			for _, id := range []uuid.UUID{snapH, snapD} {
				req := buildValid(t, v, id)
				assert.True(t, slices.ContainsFunc(req.GetUpstreams(), func(u *agentv1.DNSClusterUpstream) bool {
					return u.GetPrimaryNodeId() == snapX.String()
				}), "an eligible primary is an upstream of %s before any zone is confirmed", id)
			}
			assert.Equal(t, v.Keys[snapX].Name, buildValid(t, v, snapX).GetPrimary().GetTsigKey())
		})
	}
}

// A primary the publishers already copy from keeps its place when its
// agent stops reporting support: capability loss never takes published
// zones off the nameservers.
func TestClusterSnapshotConfirmedPrimaryKeepsUpstream(t *testing.T) {
	v := topologyAView(t)
	x := snapNode(snapX, 0x30, "203.0.113.3")
	x.AgentProblem = "does not report dns_cluster_v1"
	v.Nodes[snapX] = x
	v.Keys[snapX] = snapKey(t, snapX, 1, 0x90)
	v.Zones = append(v.Zones, ClusterZone{Name: "hidden.example.net", PrimaryNodeID: snapX, Confirmed: true})
	d := buildValid(t, v, snapD)
	assert.True(t, slices.ContainsFunc(d.GetSecondaries(), func(s *agentv1.DNSClusterSecondaryZone) bool {
		return s.GetZone() == "hidden.example.net"
	}))
	assert.NotNil(t, buildValid(t, v, snapX).GetPrimary())
}
