package models

import (
	"fmt"
	"regexp"
	"strconv"
	"time"

	"github.com/google/uuid"
)

// DNS identity states. The agent's cluster states are stored by name;
// unavailable and invalid_identity are the panel's own.
const (
	DNSIdentityStateUnavailable          = "unavailable"
	DNSIdentityStateInvalid              = "invalid_identity"
	DNSIdentityStateStandalone           = "standalone"
	DNSIdentityStatePrerequisitesMissing = "prerequisites_missing"
	DNSIdentityStateConfiguring          = "configuring"
	DNSIdentityStateReady                = "ready"
	DNSIdentityStateDegraded             = "degraded"
	DNSIdentityStateBlocked              = "blocked"
)

// DNSClusterCapability is the heartbeat capability of an agent that
// supports the DNS cluster RPCs. It says nothing about readiness.
const DNSClusterCapability = "dns_cluster_v1"

// NodeDNSIdentity is a node's DNS transfer identity and cluster status as
// last reported on its heartbeat, plus the panel-side pin approval.
// Everything but the pins and approval is replaced on every beat.
type NodeDNSIdentity struct {
	NodeID uuid.UUID `json:"node_id"`
	// ReportedPin is the pin on the latest beat; nil when none or invalid.
	ReportedPin []byte `json:"reported_pin"`
	// ApprovedPin is the pin peers trust. PendingPin is a different pin
	// the node reported since, waiting for an operator.
	ApprovedPin        []byte     `json:"approved_pin"`
	PendingPin         []byte     `json:"pending_pin"`
	KnotVersion        string     `json:"knot_version"`
	KnotTLS            bool       `json:"knot_tls"`
	CSMTCPInAllow      bool       `json:"csm_tcp_in_allow"`
	CSMFirewallActive  bool       `json:"csm_firewall_active"`
	CSMIPv6Filtering   bool       `json:"csm_ipv6_filtering"`
	State              string     `json:"state"`
	Reason             string     `json:"reason"`
	DesiredGeneration  int64      `json:"desired_generation"`
	AppliedGeneration  int64      `json:"applied_generation"`
	TLSListenAddresses []string   `json:"tls_listen_addresses"`
	CSMWarnings        []string   `json:"csm_warnings"`
	ReportedAt         time.Time  `json:"reported_at"`
	PinApprovedAt      *time.Time `json:"pin_approved_at"`
	// PinApprovedBy is nil for the first pin, enrolled over the node's
	// authenticated channel, and for an approver since deleted.
	PinApprovedBy *uuid.UUID `json:"pin_approved_by"`
}

// PrerequisitesMet reports whether the node meets the static DNS cluster
// prerequisites, and every reason it does not. The agent's own reason is
// passed through verbatim when it reports missing prerequisites, so
// operators see the exact fix it asks for. Apply states (configuring,
// ready, degraded, blocked) never fail it: the reconciler must keep
// sending snapshots so the agent can repair or revoke access, and those
// states gate activation instead.
func (i *NodeDNSIdentity) PrerequisitesMet(n *Node, health *NodeHealth, now time.Time, staleAfter time.Duration) (bool, []string) {
	reasons := []string{}
	if !health.HasCapability(DNSClusterCapability) {
		reasons = append(reasons, "agent does not report "+DNSClusterCapability)
	}
	if health.IsStale(now, staleAfter) {
		reasons = append(reasons, "heartbeat is stale")
	}
	reasons = append(reasons, nodeAddressReasons(n)...)
	if i == nil || i.State == DNSIdentityStateUnavailable {
		return false, append(reasons, "no DNS cluster identity reported")
	}

	switch i.State {
	case DNSIdentityStateInvalid:
		reasons = append(reasons, "invalid identity: "+i.Reason)
	case DNSIdentityStatePrerequisitesMissing:
		if i.Reason == "" {
			reasons = append(reasons, "agent reports "+i.State)
		} else {
			reasons = append(reasons, i.Reason)
		}
	}
	if now.Sub(i.ReportedAt) > staleAfter {
		reasons = append(reasons, "DNS identity report is stale")
	}
	if !i.KnotTLS || !knotVersionAtLeast(i.KnotVersion, 3, 4) {
		reasons = append(reasons, fmt.Sprintf("Knot 3.4 or newer with TLS support is required (reported %q)", i.KnotVersion))
	}
	if len(i.ReportedPin) != 32 {
		reasons = append(reasons, "no transfer identity reported")
	}
	if len(i.ApprovedPin) != 32 {
		reasons = append(reasons, "no approved transfer identity")
	}
	if len(i.PendingPin) != 0 {
		reasons = append(reasons, "a new transfer identity is waiting for approval")
	}
	if !i.CSMTCPInAllow {
		reasons = append(reasons, "CSM with firewall.tcp_in_allow.v1 is not installed")
	}
	if !i.CSMFirewallActive {
		reasons = append(reasons, "CSM firewall is not enabled")
	}
	if n != nil && n.IPv6Address != "" && !i.CSMIPv6Filtering {
		reasons = append(reasons, "CSM IPv6 filtering is off but the node has an IPv6 address")
	}
	return len(reasons) == 0, reasons
}

// nodeAddressReasons checks that the node has at least one usable
// operator-entered address and that every entered address is usable.
func nodeAddressReasons(n *Node) []string {
	if n == nil {
		return []string{"node not found"}
	}
	var reasons []string
	v4, err4 := ValidateNodeIPv4(n.IPAddress)
	if err4 != nil {
		reasons = append(reasons, fmt.Sprintf("node IPv4 address %q is not a usable IPv4 literal", n.IPAddress))
	}
	v6, err6 := ValidateNodeIPv6(n.IPv6Address)
	if err6 != nil {
		reasons = append(reasons, fmt.Sprintf("node IPv6 address %q is not a usable IPv6 literal", n.IPv6Address))
	}
	if err4 == nil && err6 == nil && v4 == "" && v6 == "" {
		reasons = append(reasons, "node has no IPv4 or IPv6 address")
	}
	return reasons
}

var knotVersionRE = regexp.MustCompile(`^(\d+)\.(\d+)(?:\.\d+)*$`)

// knotVersionAtLeast matches the agent's check: a plain dotted version
// of major.minor or newer. Anything else is false.
func knotVersionAtLeast(v string, major, minor int) bool {
	m := knotVersionRE.FindStringSubmatch(v)
	if m == nil {
		return false
	}
	gotMajor, err1 := strconv.Atoi(m[1])
	gotMinor, err2 := strconv.Atoi(m[2])
	if err1 != nil || err2 != nil {
		return false
	}
	return gotMajor > major || gotMajor == major && gotMinor >= minor
}
