package service

// This file is a copy of the agent's internal/dnscluster/validate.go (Go
// internal-package rules forbid importing it from the panel module). Only
// identifiers are renamed so they cannot clash with panel code; the checks
// are unchanged. Snapshot tests run every built request through
// agentValidate, so a builder change the agent would reject fails here.
// Refresh it whenever the agent validator changes.

import (
	"bytes"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strings"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"
)

// agentMaxSnapshotBytes is the largest encoded ApplyDNSClusterRequest accepted.
const agentMaxSnapshotBytes = 3145728

// errAgentInvalidSnapshot wraps every Validate rejection. Messages name the field
// and index, never secret or pin bytes.
var errAgentInvalidSnapshot = errors.New("invalid dns cluster snapshot")

var (
	agentUUIDRe     = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	agentTSIGNameRe = regexp.MustCompile(`^phc-([0-9a-f]{32})-g[1-9][0-9]*$`)
	agentLabelRe    = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
)

// agentSnapshot is a validated ApplyDNSClusterRequest. It owns its byte slices.
type agentSnapshot struct {
	NodeID         string
	Generation     uint64
	Digest         [32]byte
	Keys           map[string][]byte // TSIG key name to 32-byte secret
	Peers          map[string]agentPeer
	Primary        *agentPrimaryRole
	Upstreams      map[string]string // primary node id to TSIG key name
	Secondaries    map[string]string // zone to primary node id
	PublisherAddrs []netip.Addr      // sorted
	LocalAddrs     []netip.Addr      // sorted
}

// agentPeer is another node this one transfers zones with. Addrs and Pins are sorted.
type agentPeer struct {
	NodeID string
	Addrs  []netip.Addr
	Pins   [][]byte
}

// agentPrimaryRole is this node's primary role: its TSIG key and the sorted
// publisher node ids allowed to transfer from it.
type agentPrimaryRole struct {
	Key        string
	Publishers []string
}

func agentInvalid(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{errAgentInvalidSnapshot}, args...)...)
}

// agentValidate checks a full cluster snapshot for this node before anything is
// stored or applied, and returns it in resolved form. The whole request is
// rejected on any invalid entry.
func agentValidate(req *agentv1.ApplyDNSClusterRequest, selfNodeID string) (*agentSnapshot, error) {
	if size := proto.Size(req); size > agentMaxSnapshotBytes {
		return nil, agentInvalid("request is %d bytes, limit %d", size, agentMaxSnapshotBytes)
	}
	if agentHasUnknownFields(req.ProtoReflect()) {
		return nil, agentInvalid("request carries unknown fields")
	}
	if req.GetGeneration() == 0 {
		return nil, agentInvalid("generation must be greater than zero")
	}
	if !agentUUIDRe.MatchString(req.GetNodeId()) || req.GetNodeId() != selfNodeID {
		return nil, agentInvalid("node_id does not name this node")
	}
	sum, err := ClusterDigest(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errAgentInvalidSnapshot, err)
	}
	if !bytes.Equal(req.GetDigest(), sum[:]) {
		return nil, agentInvalid("digest does not match the snapshot content")
	}
	selfHex := strings.ReplaceAll(selfNodeID, "-", "")
	s := &agentSnapshot{
		NodeID: selfNodeID, Generation: req.GetGeneration(), Digest: sum,
		Keys: map[string][]byte{}, Peers: map[string]agentPeer{}, Upstreams: map[string]string{}, Secondaries: map[string]string{},
	}

	keyOwner := map[string]string{} // key name to owning node id hex
	for i, k := range req.GetTsigKeys() {
		// The accepted spelling is one DNS label, including the generation.
		if len(k.GetName()) > 63 {
			return nil, agentInvalid("tsig_keys[%d].name exceeds one DNS label", i)
		}
		m := agentTSIGNameRe.FindStringSubmatch(k.GetName())
		if m == nil {
			return nil, agentInvalid("tsig_keys[%d].name is not phc-<node hex>-g<generation>", i)
		}
		if _, dup := s.Keys[k.GetName()]; dup {
			return nil, agentInvalid("tsig_keys[%d] duplicates key %s", i, k.GetName())
		}
		if len(k.GetSecret()) != 32 {
			return nil, agentInvalid("tsig_keys[%d].secret is %d bytes, want 32", i, len(k.GetSecret()))
		}
		s.Keys[k.GetName()] = bytes.Clone(k.GetSecret())
		keyOwner[k.GetName()] = m[1]
	}
	referenced := map[string]bool{}

	seenAddr := map[netip.Addr]bool{}
	for i, p := range req.GetPeers() {
		id := p.GetNodeId()
		if !agentUUIDRe.MatchString(id) {
			return nil, agentInvalid("peers[%d].node_id is not a lowercase UUID", i)
		}
		if id == selfNodeID {
			return nil, agentInvalid("peers[%d] is this node", i)
		}
		if _, dup := s.Peers[id]; dup {
			return nil, agentInvalid("peers[%d] duplicates peer %s", i, id)
		}
		if len(p.GetAddresses()) == 0 {
			return nil, agentInvalid("peers[%d].addresses is empty", i)
		}
		if len(p.GetPins()) == 0 {
			return nil, agentInvalid("peers[%d].pins is empty", i)
		}
		peer := agentPeer{NodeID: id}
		for j, a := range p.GetAddresses() {
			addr, err := agentParseUnicast(a)
			if err != nil {
				return nil, agentInvalid("peers[%d].addresses[%d] %v", i, j, err)
			}
			if seenAddr[addr] {
				return nil, agentInvalid("peers[%d].addresses[%d] duplicates an address", i, j)
			}
			seenAddr[addr] = true
			peer.Addrs = append(peer.Addrs, addr)
		}
		seenPins := make(map[[32]byte]bool, len(p.GetPins()))
		for j, pin := range p.GetPins() {
			if len(pin) != 32 {
				return nil, agentInvalid("peers[%d].pins[%d] is %d bytes, want 32", i, j, len(pin))
			}
			if seenPins[[32]byte(pin)] {
				return nil, agentInvalid("peers[%d].pins[%d] duplicates a pin", i, j)
			}
			seenPins[[32]byte(pin)] = true
			peer.Pins = append(peer.Pins, bytes.Clone(pin))
		}
		slices.SortFunc(peer.Addrs, netip.Addr.Compare)
		slices.SortFunc(peer.Pins, bytes.Compare)
		s.Peers[id] = peer
	}
	peerUsed := map[string]bool{}

	if pr := req.GetPrimary(); pr != nil {
		key := pr.GetTsigKey()
		if _, ok := s.Keys[key]; !ok || keyOwner[key] != selfHex {
			return nil, agentInvalid("primary.tsig_key is not a key of this node in tsig_keys")
		}
		referenced[key] = true
		role := &agentPrimaryRole{Key: key}
		for i, id := range pr.GetPublisherNodeIds() {
			if _, ok := s.Peers[id]; !ok {
				return nil, agentInvalid("primary.publisher_node_ids[%d] is not a peer", i)
			}
			if peerUsed[id] {
				return nil, agentInvalid("primary.publisher_node_ids[%d] duplicates publisher %s", i, id)
			}
			role.Publishers = append(role.Publishers, id)
			peerUsed[id] = true
		}
		slices.Sort(role.Publishers)
		s.Primary = role
	}

	for i, u := range req.GetUpstreams() {
		id := u.GetPrimaryNodeId()
		if _, ok := s.Peers[id]; !ok {
			return nil, agentInvalid("upstreams[%d].primary_node_id is not a peer", i)
		}
		if _, dup := s.Upstreams[id]; dup {
			return nil, agentInvalid("upstreams[%d] duplicates upstream %s", i, id)
		}
		key := u.GetTsigKey()
		if _, ok := s.Keys[key]; !ok || keyOwner[key] != strings.ReplaceAll(id, "-", "") {
			return nil, agentInvalid("upstreams[%d].tsig_key is not a key of primary %s in tsig_keys", i, id)
		}
		referenced[key] = true
		s.Upstreams[id] = key
		peerUsed[id] = true
	}

	// An upstream may have no secondary zone yet: a publisher is staged with
	// every primary before that primary's zones are confirmed.
	for i, z := range req.GetSecondaries() {
		if err := agentCheckZone(z.GetZone()); err != nil {
			return nil, agentInvalid("secondaries[%d].zone %v", i, err)
		}
		if _, dup := s.Secondaries[z.GetZone()]; dup {
			return nil, agentInvalid("secondaries[%d] duplicates zone %s", i, z.GetZone())
		}
		id := z.GetPrimaryNodeId()
		if _, ok := s.Upstreams[id]; !ok {
			return nil, agentInvalid("secondaries[%d].primary_node_id has no upstream", i)
		}
		s.Secondaries[z.GetZone()] = id
	}

	for i, k := range req.GetTsigKeys() {
		if !referenced[k.GetName()] {
			return nil, agentInvalid("tsig_keys[%d] %s is not referenced by the primary role or an upstream", i, k.GetName())
		}
	}
	for i, p := range req.GetPeers() {
		if !peerUsed[p.GetNodeId()] {
			return nil, agentInvalid("peers[%d] %s is not referenced by the primary role or an upstream", i, p.GetNodeId())
		}
	}
	if s.PublisherAddrs, err = agentParseAddrList("publisher_addresses", req.GetPublisherAddresses()); err != nil {
		return nil, err
	}
	if s.LocalAddrs, err = agentParseAddrList("local_addresses", req.GetLocalAddresses()); err != nil {
		return nil, err
	}
	if len(s.LocalAddrs) == 0 && agentParticipating(req) {
		return nil, agentInvalid("local_addresses is empty")
	}
	return s, nil
}

// agentParticipating reports whether the snapshot gives this node any cluster
// role. A snapshot that does not only withdraws earlier participation.
func agentParticipating(req *agentv1.ApplyDNSClusterRequest) bool {
	return req.GetPrimary() != nil || len(req.GetTsigKeys()) > 0 || len(req.GetPeers()) > 0 ||
		len(req.GetUpstreams()) > 0 || len(req.GetSecondaries()) > 0
}

func agentParseAddrList(field string, in []string) ([]netip.Addr, error) {
	out := make([]netip.Addr, 0, len(in))
	seen := make(map[netip.Addr]bool, len(in))
	for i, a := range in {
		addr, err := agentParseUnicast(a)
		if err != nil {
			return nil, agentInvalid("%s[%d] %v", field, i, err)
		}
		if seen[addr] {
			return nil, agentInvalid("%s[%d] duplicates an address", field, i)
		}
		seen[addr] = true
		out = append(out, addr)
	}
	slices.SortFunc(out, netip.Addr.Compare)
	return out, nil
}

// agentParseUnicast accepts only a canonical literal global unicast address
// (private ranges included): no prefix, port, zone or IPv4-mapped form.
// Requiring the canonical spelling keeps one address from having two keys.
func agentParseUnicast(s string) (netip.Addr, error) {
	addr, err := netip.ParseAddr(s)
	switch {
	case err != nil:
		return netip.Addr{}, errors.New("is not a literal IP address")
	case addr.Zone() != "" || addr.Is4In6():
		return netip.Addr{}, errors.New("has a zone or IPv4-mapped form")
	case !addr.IsGlobalUnicast():
		return netip.Addr{}, errors.New("is not a unicast address")
	case addr.String() != s:
		return netip.Addr{}, errors.New("is not in canonical form")
	}
	return addr, nil
}

// agentCheckZone accepts a canonical zone name: lowercase LDH labels, no trailing
// dot, at most 253 bytes. Knot item syntax cannot carry anything else safely.
func agentCheckZone(zone string) error {
	if len(zone) == 0 || len(zone) > 253 {
		return fmt.Errorf("is %d bytes, want 1 to 253", len(zone))
	}
	for _, label := range strings.Split(zone, ".") {
		if !agentLabelRe.MatchString(label) {
			return errors.New("is not a lowercase name without a trailing dot")
		}
	}
	return nil
}

// agentHasUnknownFields reports unknown fields on m or any message below it.
func agentHasUnknownFields(m protoreflect.Message) bool {
	if len(m.GetUnknown()) > 0 {
		return true
	}
	found := false
	m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		switch {
		case fd.IsMap():
			if fd.MapValue().Message() != nil {
				v.Map().Range(func(_ protoreflect.MapKey, mv protoreflect.Value) bool {
					found = agentHasUnknownFields(mv.Message())
					return !found
				})
			}
		case fd.IsList():
			if fd.Message() != nil {
				for i, l := 0, v.List(); i < l.Len() && !found; i++ {
					found = agentHasUnknownFields(l.Get(i).Message())
				}
			}
		case fd.Message() != nil:
			found = agentHasUnknownFields(v.Message())
		}
		return !found
	})
	return found
}
