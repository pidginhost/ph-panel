package service

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/netip"
	"regexp"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"google.golang.org/protobuf/proto"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"
	"github.com/pidginhost/phpanel/core/internal/crypto"
	"github.com/pidginhost/phpanel/core/internal/models"
	"github.com/pidginhost/phpanel/core/internal/repo"
)

// MaxClusterSnapshotBytes is the largest encoded ApplyDNSClusterRequest
// the agent accepts.
const MaxClusterSnapshotBytes = 3145728

var (
	// ErrDNSClusterCapacity refuses a change whose snapshots would not fit.
	ErrDNSClusterCapacity = errors.New("DNS cluster snapshot capacity exceeded; reduce the proposed change")
	// ErrDNSClusterKeyMissing means a participating primary has no transfer
	// key yet: provision it with ProvisionKeys and read the view again.
	ErrDNSClusterKeyMissing = errors.New("DNS cluster primary has no transfer key yet")
	// ErrDNSClusterPrimaryBlocked names a zone primary that is left out of
	// the cluster until it qualifies; its zones are not copied meanwhile.
	ErrDNSClusterPrimaryBlocked = errors.New("DNS cluster zone primary is left out")
)

// clusterZoneLabelRe is the agent's zone label rule: lowercase LDH, no
// trailing dot.
var clusterZoneLabelRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// ClusterMembership is the publisher set a snapshot is built for. Active
// publishers serve a fleet nameserver name; candidates are being staged
// and receive every zone but are never named or used for ACME checks.
type ClusterMembership struct {
	Revision  int64
	Active    []uuid.UUID
	Candidate []uuid.UUID
}

// publishers returns Active union Candidate, sorted and without repeats.
func (m ClusterMembership) publishers() []uuid.UUID {
	return sortedNodeIDs(append(slices.Clone(m.Active), m.Candidate...))
}

// ClusterNode is what peers need to know about a node. Problem is set when
// the node cannot take part (no usable address, no approved pin); it only
// matters if the node participates.
type ClusterNode struct {
	ID    uuid.UUID
	Addrs []netip.Addr
	Pin   []byte
	// Problem completes "DNS cluster node <id> ...", empty when usable.
	Problem string
	// AgentProblem completes the same sentence when the node's agent cannot
	// take part: it lacks the cluster capability or is marked incompatible.
	// Like Problem, it keeps a zone primary out (see blockedPrimary).
	AgentProblem string
	// Enrolled is set when the node holds cluster state from an earlier
	// snapshot, so it needs a cleanup snapshot once it stops participating.
	Enrolled bool
}

// ClusterZone is one managed zone and its primary. Confirmed is sticky:
// once the primary was seen serving the zone, publishers copy it. Verified
// says the latest desired revision was also confirmed on the current
// primary; false means convergence is pending.
type ClusterZone struct {
	Name          string
	PrimaryNodeID uuid.UUID
	Confirmed     bool
	Verified      bool
	Revision      int64
}

// ClusterView is one consistent read of everything snapshots depend on.
type ClusterView struct {
	Membership ClusterMembership
	Nodes      map[uuid.UUID]ClusterNode
	Zones      []ClusterZone
	Keys       map[uuid.UUID]repo.TSIGKey // current key of each primary
}

// clustered reports whether a cluster exists: two distinct publishers.
func (v *ClusterView) clustered() bool { return len(v.Membership.publishers()) >= 2 }

// primaries lists every zone primary, eligible or not. Activation and
// health judge all of them.
func (v *ClusterView) primaries() map[uuid.UUID]bool {
	out := map[uuid.UUID]bool{}
	for _, z := range v.Zones {
		out[z.PrimaryNodeID] = true
	}
	return out
}

// eligiblePrimaries lists the zone primaries that take part: the
// publishers pull from them and they get the primary role.
func (v *ClusterView) eligiblePrimaries() map[uuid.UUID]bool {
	out := v.primaries()
	for id := range out {
		if v.blockedPrimary(id) != "" {
			delete(out, id)
		}
	}
	return out
}

// blockedPrimary says why zone primary id is left out of the cluster, or
// "" when it takes part: an agent without the capability or marked
// incompatible, or no usable address or approved pin. A primary with a
// confirmed zone is never left out: the publishers already copy from it,
// and losing the capability must not take published zones off them.
func (v *ClusterView) blockedPrimary(id uuid.UUID) string {
	n, ok := v.Nodes[id]
	if !ok || slices.ContainsFunc(v.Zones, func(z ClusterZone) bool { return z.Confirmed && z.PrimaryNodeID == id }) {
		return ""
	}
	return cmp.Or(n.AgentProblem, n.Problem)
}

// Targets lists every node that needs a snapshot: participants, and
// enrolled nodes that need cleanup after leaving.
func (v *ClusterView) Targets() []uuid.UUID {
	var ids []uuid.UUID
	if v.clustered() {
		ids = v.Membership.publishers()
		for id := range v.primaries() {
			ids = append(ids, id)
		}
	}
	for id, n := range v.Nodes {
		if n.Enrolled {
			ids = append(ids, id)
		}
	}
	return sortedNodeIDs(ids)
}

// MissingKeys lists participating primaries without a transfer key. A
// primary left out gets its key once it qualifies.
func (v *ClusterView) MissingKeys() []uuid.UUID {
	if !v.clustered() {
		return nil
	}
	var ids []uuid.UUID
	for id := range v.eligiblePrimaries() {
		if _, ok := v.Keys[id]; !ok {
			ids = append(ids, id)
		}
	}
	return sortedNodeIDs(ids)
}

func sortedNodeIDs(ids []uuid.UUID) []uuid.UUID {
	slices.SortFunc(ids, func(a, b uuid.UUID) int { return strings.Compare(a.String(), b.String()) })
	return slices.Compact(ids)
}

// ClusterSnapshotBuilder reads cluster views and checks snapshot capacity.
type ClusterSnapshotBuilder struct {
	keyring  *crypto.Keyring
	maxBytes int // tests lower it; zero means MaxClusterSnapshotBytes
}

// NewClusterSnapshotBuilder builds a builder that opens transfer keys with
// keyring. Capacity checks never open keys and work with a nil keyring.
func NewClusterSnapshotBuilder(keyring *crypto.Keyring) *ClusterSnapshotBuilder {
	return &ClusterSnapshotBuilder{keyring: keyring}
}

func (b *ClusterSnapshotBuilder) limit() int {
	if b.maxBytes > 0 {
		return b.maxBytes
	}
	return MaxClusterSnapshotBytes
}

// LoadActiveMembership reads the committed fleet nameserver setting in tx
// as membership with every listed node active and no candidates. An unset
// list is an empty membership. LoadClusterMembership adds staged
// candidates; snapshots and capacity checks use that.
func LoadActiveMembership(ctx context.Context, tx *sql.Tx) (ClusterMembership, error) {
	fleet, err := loadFleetNameserversTx(ctx, tx)
	if errors.Is(err, ErrFleetNameserversUnset) {
		return ClusterMembership{}, nil
	}
	if err != nil {
		return ClusterMembership{}, err
	}
	return fleet.membership(), nil
}

// LoadView reads the cluster view through tx. For one consistent view the
// caller opens tx as REPEATABLE READ and commits it; a failed commit
// discards the view too. A READ COMMITTED caller (stage activation under
// the fleet lock) may read statements at different moments, so it acts on
// the result only after matching it against a view read consistently.
// A non-deleted domain's zone stays in the inventory while its primary
// serves DNS or the zone is confirmed, whatever its account's state. Any
// read, scan or decrypt failure returns no view at all.
func (b *ClusterSnapshotBuilder) LoadView(ctx context.Context, tx *sql.Tx, membership ClusterMembership) (*ClusterView, error) {
	return b.loadView(ctx, dbQuerier(tx), membership, nil, true)
}

// ProvisionKeys creates the first transfer key of each listed primary
// that has none, in tx. Run it in a write transaction of its own, then
// read the view again.
func (b *ClusterSnapshotBuilder) ProvisionKeys(ctx context.Context, tx *sql.Tx, primaries []uuid.UUID) error {
	keys := repo.NewDNSClusterTSIGRepo(b.keyring)
	for _, id := range primaries {
		if _, err := keys.EnsureCurrent(ctx, tx, id); err != nil {
			return err
		}
	}
	return nil
}

// viewRows and viewQuerier are the slice of database/sql the view reader
// uses, so tests can inject failures into any query.
type viewRows interface {
	Next() bool
	Scan(dest ...any) error
	Err() error
	Close() error
}

type viewQuerier func(ctx context.Context, query string, args ...any) (viewRows, error)

func dbQuerier(q repo.DBTX) viewQuerier {
	return func(ctx context.Context, query string, args ...any) (viewRows, error) {
		rows, err := q.QueryContext(ctx, query, args...)
		if err != nil {
			return nil, err
		}
		return rows, nil
	}
}

func eachRow(ctx context.Context, q viewQuerier, what, query string, args []any, fn func(viewRows) error) error {
	rows, err := q(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("read DNS cluster %s: %w", what, err)
	}
	defer rows.Close() //nolint:errcheck
	for rows.Next() {
		if err := fn(rows); err != nil {
			return fmt.Errorf("read DNS cluster %s: %w", what, err)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read DNS cluster %s: %w", what, err)
	}
	return nil
}

const (
	// Names stored before domain names were normalised keep their case;
	// the nameservers and the health samples use lowercase.
	clusterZonesQuery = `SELECT lower(d.name), a.node_id, z.primary_confirmed_at IS NOT NULL,
		       COALESCE(z.primary_confirmed_revision = z.serial AND z.primary_confirmed_node_id = a.node_id, false),
		       z.primary_confirmed_node_id, z.serial
		FROM dns_zones z
		JOIN domains d ON d.id = z.domain_id
		JOIN accounts a ON a.id = d.account_id
		LEFT JOIN nodes n ON n.id = a.node_id
		WHERE d.status <> 'deleted' AND (n.dns_enabled OR z.primary_confirmed_at IS NOT NULL)
		ORDER BY lower(d.name)`
	// A node is enrolled once it reported cluster generations or the panel
	// persisted a snapshot for it, even one it never acknowledged. Its
	// latest heartbeat's capability counts whether or not it is fresh.
	clusterNodesQuery = `SELECT n.id, n.ip_address, n.ipv6_address, i.approved_pin,
		       COALESCE(i.desired_generation > 0 OR i.applied_generation > 0, false) OR COALESCE(s.desired_generation > 0, false),
		       COALESCE($2 = ANY(h.capabilities), false), COALESCE(s.incompatible, false), COALESCE(s.incompatible_version, '')
		FROM nodes n LEFT JOIN node_dns_identity i ON i.node_id = n.id
		LEFT JOIN dns_cluster_node_state s ON s.node_id = n.id
		LEFT JOIN node_health h ON h.node_id = n.id
		WHERE n.id = ANY($1) OR i.desired_generation > 0 OR i.applied_generation > 0 OR s.desired_generation > 0`
	clusterKeysQuery = `SELECT DISTINCT ON (primary_node_id) primary_node_id, generation, secret_enc
		FROM dns_cluster_tsig_keys WHERE primary_node_id = ANY($1)
		ORDER BY primary_node_id, generation DESC`
	clusterKeyNamesQuery = `SELECT primary_node_id, max(generation), ''::bytea
		FROM dns_cluster_tsig_keys WHERE primary_node_id = ANY($1) GROUP BY primary_node_id`
)

// loadView reads the view, with extra added to the zones when set. With
// secrets false it reads key names only and leaves zeroed secrets, which
// is enough for sizing.
func (b *ClusterSnapshotBuilder) loadView(ctx context.Context, q viewQuerier, membership ClusterMembership, extra *ClusterZone, secrets bool) (*ClusterView, error) {
	v := &ClusterView{Membership: membership, Nodes: map[uuid.UUID]ClusterNode{}, Keys: map[uuid.UUID]repo.TSIGKey{}}
	err := eachRow(ctx, q, "zones", clusterZonesQuery, nil, func(r viewRows) error {
		var z ClusterZone
		var primary, confirmedPrimary uuid.NullUUID
		if err := r.Scan(&z.Name, &primary, &z.Confirmed, &z.Verified, &confirmedPrimary, &z.Revision); err != nil {
			return err
		}
		// Ownership changes need a transfer barrier. Until that exists, an
		// old confirmation cannot authorize removal or a different upstream.
		if z.Confirmed && (!primary.Valid || primary.UUID != confirmedPrimary.UUID) {
			return fmt.Errorf("DNS cluster zone %s no longer belongs to its confirmed primary %s", z.Name, confirmedPrimary.UUID)
		}
		z.PrimaryNodeID = primary.UUID
		v.Zones = append(v.Zones, z)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if extra != nil {
		v.Zones = append(v.Zones, *extra)
	}

	primaries := slices.Collect(maps.Keys(v.primaries()))
	ids := sortedNodeIDs(append(membership.publishers(), primaries...))
	err = eachRow(ctx, q, "nodes", clusterNodesQuery, []any{pq.Array(ids), models.DNSClusterCapability}, func(r viewRows) error {
		var (
			id                              uuid.UUID
			v4, v6, version                 string
			pin                             []byte
			enrolled, capable, incompatible bool
		)
		if err := r.Scan(&id, &v4, &v6, &pin, &enrolled, &capable, &incompatible, &version); err != nil {
			return err
		}
		n := clusterNode(id, v4, v6, pin, enrolled)
		switch {
		case !capable:
			n.AgentProblem = "does not report " + models.DNSClusterCapability
		case incompatible:
			n.AgentProblem = "runs agent " + cmp.Or(version, "unknown") + ", which does not implement DNS cluster configuration"
		}
		v.Nodes[id] = n
		return nil
	})
	if err != nil {
		return nil, err
	}
	keysQuery := clusterKeysQuery
	if !secrets {
		keysQuery = clusterKeyNamesQuery
	}
	err = eachRow(ctx, q, "transfer keys", keysQuery, []any{pq.Array(primaries)}, func(r viewRows) error {
		var (
			id     uuid.UUID
			gen    int
			sealed []byte
		)
		if err := r.Scan(&id, &gen, &sealed); err != nil {
			return err
		}
		name, err := repo.TSIGKeyName(id, gen)
		if err != nil {
			return err
		}
		secret := make([]byte, repo.TSIGSecretBytes)
		if secrets {
			if !b.keyring.Configured() {
				return repo.ErrTSIGEncryptionNotConfigured
			}
			if secret, err = b.keyring.Decrypt(sealed); err != nil {
				return fmt.Errorf("open dns transfer key %s: %w", name, err)
			}
			if len(secret) != repo.TSIGSecretBytes {
				return fmt.Errorf("dns transfer key %s has %d bytes, not %d", name, len(secret), repo.TSIGSecretBytes)
			}
		}
		v.Keys[id] = repo.TSIGKey{Name: name, Secret: secret}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return v, nil
}

// clusterNode validates a node's operator-entered addresses and approved
// pin. ip_address may hold a legacy hostname; that is a Problem, which
// only blocks if the node participates.
func clusterNode(id uuid.UUID, v4, v6 string, pin []byte, enrolled bool) ClusterNode {
	n := ClusterNode{ID: id, Pin: pin, Enrolled: enrolled}
	ip4, err4 := models.ValidateNodeIPv4(v4)
	ip6, err6 := models.ValidateNodeIPv6(v6)
	switch {
	case err4 != nil:
		n.Problem = "has an invalid IPv4 address"
	case err6 != nil:
		n.Problem = "has an invalid IPv6 address"
	case ip4 == "" && ip6 == "":
		n.Problem = "has no IPv4 or IPv6 address"
	case len(pin) != 32:
		n.Problem = "has no approved DNS transfer identity"
	}
	for _, a := range []string{ip4, ip6} {
		if a != "" && err4 == nil && err6 == nil {
			n.Addrs = append(n.Addrs, netip.MustParseAddr(a))
		}
	}
	return n
}

// BuildNodeSnapshot builds nodeID's full snapshot from v with its digest
// set; the reconciler assigns the generation. participates is false only
// for a node that has no cluster role and holds no cluster state; a node
// that only needs cleanup gets an empty snapshot. A participating node,
// or a peer it needs, without valid addresses or an approved pin is an
// error naming that node, as is a primary without a transfer key
// (ErrDNSClusterKeyMissing). The one exception is a zone primary that
// does not qualify yet (blockedPrimary): it is no publisher's upstream and
// has no primary role, and its own build fails with
// ErrDNSClusterPrimaryBlocked naming the cause.
func BuildNodeSnapshot(v *ClusterView, nodeID uuid.UUID) (*agentv1.ApplyDNSClusterRequest, bool, error) {
	req, participates, err := buildNodeSnapshot(v, nodeID, true)
	if err != nil || req == nil {
		return nil, participates, err
	}
	sum, err := ClusterDigest(req)
	if err != nil {
		return nil, false, err
	}
	req.Digest = sum[:]
	return req, true, nil
}

// buildNodeSnapshot builds nodeID's snapshot in canonical order without a
// digest. strict=false is for sizing only: unusable nodes, missing pins
// and keys get placeholders and nothing is validated.
func buildNodeSnapshot(v *ClusterView, nodeID uuid.UUID, strict bool) (*agentv1.ApplyDNSClusterRequest, bool, error) {
	publishers := v.Membership.publishers()
	primaries := v.eligiblePrimaries()
	isPublisher := slices.Contains(publishers, nodeID)
	if v.clustered() && !isPublisher && !primaries[nodeID] && v.primaries()[nodeID] {
		if !strict {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("%w: DNS cluster node %s %s; its zones are not copied to the other nameservers",
			ErrDNSClusterPrimaryBlocked, nodeID, v.blockedPrimary(nodeID))
	}
	if !v.clustered() || (!isPublisher && !primaries[nodeID]) {
		if v.Nodes[nodeID].Enrolled {
			return &agentv1.ApplyDNSClusterRequest{NodeId: nodeID.String()}, true, nil
		}
		return nil, false, nil
	}

	node := func(id uuid.UUID) (ClusterNode, error) {
		n, ok := v.Nodes[id]
		switch {
		case !strict:
			if len(n.Pin) != 32 {
				n.Pin = make([]byte, 32)
			}
			return n, nil
		case !ok:
			return ClusterNode{}, fmt.Errorf("DNS cluster node %s does not exist", id)
		case n.Problem != "" && n.AgentProblem != "":
			// An agent without cluster support reports no pin: name the cause first.
			return ClusterNode{}, fmt.Errorf("DNS cluster node %s %s and %s", id, n.AgentProblem, n.Problem)
		case n.Problem != "":
			return ClusterNode{}, fmt.Errorf("DNS cluster node %s %s", id, n.Problem)
		}
		return n, nil
	}
	key := func(id uuid.UUID) (repo.TSIGKey, error) {
		if k, ok := v.Keys[id]; ok {
			return k, nil
		}
		if strict {
			return repo.TSIGKey{}, fmt.Errorf("%w: node %s", ErrDNSClusterKeyMissing, id)
		}
		name, err := repo.TSIGKeyName(id, 1)
		return repo.TSIGKey{Name: name, Secret: make([]byte, 32)}, err
	}

	self, err := node(nodeID)
	if err != nil {
		return nil, false, err
	}
	req := &agentv1.ApplyDNSClusterRequest{NodeId: nodeID.String(), LocalAddresses: addrStrings(self.Addrs)}
	for _, id := range sortedNodeIDs(slices.Clone(v.Membership.Active)) {
		n, err := node(id)
		if err != nil {
			return nil, false, err
		}
		req.PublisherAddresses = append(req.PublisherAddresses, addrStrings(n.Addrs)...)
	}
	slices.Sort(req.PublisherAddresses)

	keys := map[string][]byte{}
	peers := map[uuid.UUID]bool{}
	if primaries[nodeID] {
		k, err := key(nodeID)
		if err != nil {
			return nil, false, err
		}
		keys[k.Name] = k.Secret
		req.Primary = &agentv1.DNSClusterPrimaryRole{TsigKey: k.Name}
		for _, id := range publishers {
			if id != nodeID {
				req.Primary.PublisherNodeIds = append(req.Primary.PublisherNodeIds, id.String())
				peers[id] = true
			}
		}
	}
	if isPublisher {
		// Every other eligible primary is an upstream from the first
		// snapshot, so both ends bring up their listeners and probe each
		// other before any zone is confirmed. Only confirmed zones are
		// copied.
		byPrimary := map[uuid.UUID][]string{}
		for _, z := range v.Zones {
			if z.Confirmed && z.PrimaryNodeID != nodeID {
				byPrimary[z.PrimaryNodeID] = append(byPrimary[z.PrimaryNodeID], z.Name)
			}
		}
		for _, id := range sortedNodeIDs(slices.Collect(maps.Keys(primaries))) {
			if id == nodeID {
				continue
			}
			k, err := key(id)
			if err != nil {
				return nil, false, err
			}
			keys[k.Name] = k.Secret
			peers[id] = true
			req.Upstreams = append(req.Upstreams, &agentv1.DNSClusterUpstream{PrimaryNodeId: id.String(), TsigKey: k.Name})
			for _, zone := range byPrimary[id] {
				req.Secondaries = append(req.Secondaries, &agentv1.DNSClusterSecondaryZone{Zone: zone, PrimaryNodeId: id.String()})
			}
		}
		slices.SortFunc(req.Secondaries, func(a, b *agentv1.DNSClusterSecondaryZone) int { return strings.Compare(a.Zone, b.Zone) })
	}
	for _, name := range slices.Sorted(maps.Keys(keys)) {
		req.TsigKeys = append(req.TsigKeys, &agentv1.DNSClusterTSIGKey{Name: name, Secret: keys[name]})
	}
	for _, id := range sortedNodeIDs(slices.Collect(maps.Keys(peers))) {
		n, err := node(id)
		if err != nil {
			return nil, false, err
		}
		req.Peers = append(req.Peers, &agentv1.DNSClusterPeer{NodeId: id.String(), Addresses: addrStrings(n.Addrs), Pins: [][]byte{n.Pin}})
	}
	if strict {
		if err := checkSnapshotNames(req); err != nil {
			return nil, false, err
		}
	}
	return req, true, nil
}

// checkSnapshotNames rejects what the agent would: a zone name it cannot
// carry, a zone listed twice, or one address on two peers or listed twice.
func checkSnapshotNames(req *agentv1.ApplyDNSClusterRequest) error {
	for i, s := range req.Secondaries {
		if !validClusterZoneName(s.Zone) {
			return fmt.Errorf("DNS cluster zone %q is not a lowercase name the nameservers accept", s.Zone)
		}
		if i > 0 && req.Secondaries[i-1].Zone == s.Zone {
			return fmt.Errorf("DNS cluster zone %s is listed twice", s.Zone)
		}
	}
	owner := map[string]string{}
	for _, p := range req.Peers {
		for _, a := range p.Addresses {
			if other, dup := owner[a]; dup {
				return fmt.Errorf("DNS cluster nodes %s and %s share address %s", other, p.NodeId, a)
			}
			owner[a] = p.NodeId
		}
	}
	for i := 1; i < len(req.PublisherAddresses); i++ {
		if req.PublisherAddresses[i] == req.PublisherAddresses[i-1] {
			return fmt.Errorf("DNS cluster publishers share address %s", req.PublisherAddresses[i])
		}
	}
	return nil
}

func validClusterZoneName(zone string) bool {
	if zone == "" || len(zone) > 253 {
		return false
	}
	for _, label := range strings.Split(zone, ".") {
		if !clusterZoneLabelRe.MatchString(label) {
			return false
		}
	}
	return true
}

func addrStrings(addrs []netip.Addr) []string {
	out := make([]string, 0, len(addrs))
	for _, a := range addrs {
		out = append(out, a.String())
	}
	slices.Sort(out)
	return out
}

// CheckCapacity refuses a change whose resulting snapshots might not fit:
// membership as proposed, plus extraZone on extraPrimary when extraZone is
// set. Every pending zone is counted as confirmed, every target node is
// sized, and each snapshot reserves the largest generation and a digest.
// Call it in the transaction that writes the change, under the DNS fleet
// activation lock, so concurrent reservations cannot jointly overflow.
func (b *ClusterSnapshotBuilder) CheckCapacity(ctx context.Context, tx *sql.Tx, membership ClusterMembership, extraZone string, extraPrimary uuid.UUID) error {
	if len(membership.publishers()) < 2 {
		return nil // standalone: no snapshots carry inventory
	}
	var extra *ClusterZone
	if extraZone != "" {
		extra = &ClusterZone{Name: extraZone, PrimaryNodeID: extraPrimary, Confirmed: true}
	}
	size, err := b.largestSnapshot(ctx, dbQuerier(tx), membership, extra)
	if err != nil {
		return err
	}
	if size > b.limit() {
		return ErrDNSClusterCapacity
	}
	return nil
}

// CheckNodeDNSUpdate runs after a node update in the same transaction.
// Enabling DNS adds its zones to inventory; address edits can grow every
// peer's snapshot. Both reserve capacity under the fleet activation lock.
func (b *ClusterSnapshotBuilder) CheckNodeDNSUpdate(ctx context.Context, tx *sql.Tx, before, after *models.Node) error {
	if (before.DNSEnabled || !after.DNSEnabled) && before.IPAddress == after.IPAddress && before.IPv6Address == after.IPv6Address {
		return nil
	}
	if err := repo.LockDNSFleetActivation(ctx, tx); err != nil {
		return err
	}
	membership, err := LoadClusterMembership(ctx, tx)
	if err != nil {
		return err
	}
	return b.CheckCapacity(ctx, tx, membership, "", uuid.Nil)
}

// largestSnapshot returns the largest reserved snapshot size of any target.
func (b *ClusterSnapshotBuilder) largestSnapshot(ctx context.Context, q viewQuerier, membership ClusterMembership, extra *ClusterZone) (int, error) {
	v, err := b.loadView(ctx, q, membership, extra, false)
	if err != nil {
		return 0, err
	}
	for i := range v.Zones {
		v.Zones[i].Confirmed = true
	}
	largest := 0
	for _, id := range v.Targets() {
		req, _, err := buildNodeSnapshot(v, id, false)
		if err != nil {
			return 0, err
		}
		if req == nil {
			continue
		}
		size, err := reservedSnapshotSize(req)
		if err != nil {
			return 0, err
		}
		largest = max(largest, size)
	}
	return largest, nil
}

// reservedSnapshotSize is req's encoded size at the largest generation
// with its digest set. It modifies req.
func reservedSnapshotSize(req *agentv1.ApplyDNSClusterRequest) (int, error) {
	req.Generation = math.MaxUint64
	sum, err := ClusterDigest(req)
	if err != nil {
		return 0, err
	}
	req.Digest = sum[:]
	return proto.Size(req), nil
}

func (b *ClusterSnapshotBuilder) checkReserved(req *agentv1.ApplyDNSClusterRequest) error {
	size, err := reservedSnapshotSize(req)
	if err != nil {
		return err
	}
	if size > b.limit() {
		return ErrDNSClusterCapacity
	}
	return nil
}

// CheckClusterSnapshotSize is the dispatch-time check of a finished
// request with its real generation and digest.
func CheckClusterSnapshotSize(req *agentv1.ApplyDNSClusterRequest) error {
	if size := proto.Size(req); size > MaxClusterSnapshotBytes {
		return fmt.Errorf("%w: snapshot for node %s is %d bytes, limit %d", ErrDNSClusterCapacity, req.GetNodeId(), size, MaxClusterSnapshotBytes)
	}
	return nil
}
