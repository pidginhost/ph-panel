package models

import (
	"bytes"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func readyDNSIdentityFixture(now time.Time) (*NodeDNSIdentity, *Node, *NodeHealth) {
	pin := bytes.Repeat([]byte{7}, 32)
	id := &NodeDNSIdentity{
		ReportedPin:       pin,
		ApprovedPin:       pin,
		KnotVersion:       "3.4.6",
		KnotTLS:           true,
		CSMTCPInAllow:     true,
		CSMFirewallActive: true,
		CSMIPv6Filtering:  true,
		State:             DNSIdentityStateStandalone,
		ReportedAt:        now.Add(-5 * time.Second),
	}
	n := &Node{IPAddress: "192.0.2.10", IPv6Address: "2001:db8::10"}
	h := &NodeHealth{ReceivedAt: now.Add(-5 * time.Second), Capabilities: []string{"dns_cluster_v1", "waf"}}
	return id, n, h
}

func TestDNSIdentityPrerequisitesMet(t *testing.T) {
	now := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	const stale = 30 * time.Second

	id, n, h := readyDNSIdentityFixture(now)
	ok, reasons := id.PrerequisitesMet(n, h, now, stale)
	assert.True(t, ok, "reasons: %v", reasons)
	assert.Empty(t, reasons)

	cases := []struct {
		name   string
		mutate func(*NodeDNSIdentity, *Node, *NodeHealth)
		reason string
	}{
		{"knot too old", func(i *NodeDNSIdentity, _ *Node, _ *NodeHealth) { i.KnotVersion = "3.3.9" }, "Knot 3.4"},
		{"knot version garbage", func(i *NodeDNSIdentity, _ *Node, _ *NodeHealth) { i.KnotVersion = "3.4-dev" }, "Knot 3.4"},
		{"knot without tls", func(i *NodeDNSIdentity, _ *Node, _ *NodeHealth) { i.KnotTLS = false }, "Knot 3.4"},
		{"no pin reported", func(i *NodeDNSIdentity, _ *Node, _ *NodeHealth) { i.ReportedPin = nil }, "no transfer identity"},
		{"pending pin", func(i *NodeDNSIdentity, _ *Node, _ *NodeHealth) { i.PendingPin = bytes.Repeat([]byte{8}, 32) }, "waiting for approval"},
		{"no approved pin", func(i *NodeDNSIdentity, _ *Node, _ *NodeHealth) { i.ApprovedPin = nil }, "no approved transfer identity"},
		{"identity unavailable", func(i *NodeDNSIdentity, _ *Node, _ *NodeHealth) { i.State = DNSIdentityStateUnavailable }, "no DNS cluster identity"},
		{"identity invalid", func(i *NodeDNSIdentity, _ *Node, _ *NodeHealth) {
			i.State, i.Reason = DNSIdentityStateInvalid, "reported transfer pin is not 32 bytes"
		}, "reported transfer pin is not 32 bytes"},
		{"agent prerequisites missing", func(i *NodeDNSIdentity, _ *Node, _ *NodeHealth) {
			i.State, i.Reason = DNSIdentityStatePrerequisitesMissing, "csm firewall not enabled"
		}, "csm firewall not enabled"},
		{"prerequisite check timed out", func(i *NodeDNSIdentity, _ *Node, _ *NodeHealth) {
			i.State, i.Reason = DNSIdentityStatePrerequisitesMissing, "prerequisite check timed out"
		}, "prerequisite check timed out"},
		{"heartbeat stale", func(_ *NodeDNSIdentity, _ *Node, h *NodeHealth) { h.ReceivedAt = now.Add(-time.Minute) }, "heartbeat"},
		{"identity report stale", func(i *NodeDNSIdentity, _ *Node, _ *NodeHealth) { i.ReportedAt = now.Add(-time.Minute) }, "identity report is stale"},
		{"csm capability", func(i *NodeDNSIdentity, _ *Node, _ *NodeHealth) { i.CSMTCPInAllow = false }, "firewall.tcp_in_allow.v1"},
		{"firewall inactive", func(i *NodeDNSIdentity, _ *Node, _ *NodeHealth) { i.CSMFirewallActive = false }, "firewall is not enabled"},
		{"ipv6 unfiltered", func(i *NodeDNSIdentity, _ *Node, _ *NodeHealth) { i.CSMIPv6Filtering = false }, "IPv6 filtering"},
		{"ipv4 hostname", func(_ *NodeDNSIdentity, n *Node, _ *NodeHealth) { n.IPAddress = "node.example" }, "IPv4 address"},
		{"zoned mapped ipv4", func(_ *NodeDNSIdentity, n *Node, _ *NodeHealth) { n.IPAddress = "::ffff:192.0.2.10%eth0" }, "IPv4 address"},
		{"no addresses", func(_ *NodeDNSIdentity, n *Node, _ *NodeHealth) { n.IPAddress, n.IPv6Address = "", "" }, "no IPv4 or IPv6 address"},
		{"capability missing", func(_ *NodeDNSIdentity, _ *Node, h *NodeHealth) { h.Capabilities = []string{"waf"} }, "dns_cluster_v1"},
		{"capability near miss", func(_ *NodeDNSIdentity, _ *Node, h *NodeHealth) { h.Capabilities = []string{"dns_cluster_v1.1"} }, "dns_cluster_v1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			id, n, h := readyDNSIdentityFixture(now)
			tc.mutate(id, n, h)
			ok, reasons := id.PrerequisitesMet(n, h, now, stale)
			assert.False(t, ok)
			assert.NotEmpty(t, reasons)
			found := false
			for _, r := range reasons {
				if bytes.Contains([]byte(r), []byte(tc.reason)) {
					found = true
				}
			}
			assert.True(t, found, "want a reason containing %q, got %v", tc.reason, reasons)
		})
	}

	// Apply states gate activation, not the static prerequisites: the
	// reconciler keeps sending snapshots so the agent can repair a block.
	for _, st := range []struct{ state, reason string }{
		{DNSIdentityStateBlocked, "port 853 open to everyone: set firewall.tcp_in (and tcp6_in if used) explicitly without 853"},
		{DNSIdentityStateDegraded, "csm rules drifted; repairing"},
		{DNSIdentityStateConfiguring, "applying dns cluster generation 3"},
		{DNSIdentityStateBlocked, "dns cluster prerequisites missing: prerequisite check timed out; peers revoked"},
	} {
		t.Run("apply state "+st.state+" does not fail prerequisites", func(t *testing.T) {
			id, n, h := readyDNSIdentityFixture(now)
			id.State, id.Reason = st.state, st.reason
			ok, reasons := id.PrerequisitesMet(n, h, now, stale)
			assert.True(t, ok, "reasons: %v", reasons)
			assert.Empty(t, reasons)
			assert.Equal(t, st.reason, id.Reason, "agent reason is kept verbatim for display")
		})
	}

	t.Run("expired prerequisite probe in a blocked apply", func(t *testing.T) {
		_, n, h := readyDNSIdentityFixture(now)
		id := &NodeDNSIdentity{
			State: DNSIdentityStateBlocked, Reason: "prerequisite check timed out",
			ApprovedPin: bytes.Repeat([]byte{7}, 32), ReportedAt: now,
		}
		ok, reasons := id.PrerequisitesMet(n, h, now, stale)
		assert.False(t, ok)
		assert.Contains(t, reasons, "no transfer identity reported")
		assert.Contains(t, reasons, "CSM with firewall.tcp_in_allow.v1 is not installed")
	})

	t.Run("agent reason is not repeated", func(t *testing.T) {
		id, n, h := readyDNSIdentityFixture(now)
		id.State, id.Reason = DNSIdentityStatePrerequisitesMissing, "prerequisite check timed out"
		_, reasons := id.PrerequisitesMet(n, h, now, stale)
		count := 0
		for _, r := range reasons {
			if r == "prerequisite check timed out" {
				count++
			}
		}
		assert.Equal(t, 1, count, "reasons: %v", reasons)
	})

	t.Run("ipv6 filtering not needed without an IPv6 address", func(t *testing.T) {
		id, n, h := readyDNSIdentityFixture(now)
		n.IPv6Address = ""
		id.CSMIPv6Filtering = false
		ok, reasons := id.PrerequisitesMet(n, h, now, stale)
		assert.True(t, ok, "reasons: %v", reasons)
	})

	t.Run("empty IPv4 is fine with an IPv6 address", func(t *testing.T) {
		id, n, h := readyDNSIdentityFixture(now)
		n.IPAddress = ""
		ok, reasons := id.PrerequisitesMet(n, h, now, stale)
		assert.True(t, ok, "reasons: %v", reasons)
	})

	t.Run("newer knot passes", func(t *testing.T) {
		id, n, h := readyDNSIdentityFixture(now)
		id.KnotVersion = "4.0"
		ok, reasons := id.PrerequisitesMet(n, h, now, stale)
		assert.True(t, ok, "reasons: %v", reasons)
	})

	t.Run("nil identity", func(t *testing.T) {
		_, n, h := readyDNSIdentityFixture(now)
		var id *NodeDNSIdentity
		ok, reasons := id.PrerequisitesMet(n, h, now, stale)
		assert.False(t, ok)
		assert.Contains(t, reasons, "no DNS cluster identity reported")
	})
}
