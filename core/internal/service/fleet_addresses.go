package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/netguard"
)

// fleetAddressTTL is how long a node added to the fleet can still be reached
// by a request a tenant aims, traded against one nodes query and a DNS
// lookup per named agent on every rebuild.
const fleetAddressTTL = time.Minute

// FleetNodeLister lists the fleet. *repo.NodeRepo satisfies it.
type FleetNodeLister interface {
	ListAll(ctx context.Context) ([]models.Node, error)
}

// FleetAddresses lists the addresses a request a tenant aims must not reach:
// every address on the panel host's interfaces, and each fleet node's
// IPv4/IPv6 addresses and agent_url host. They are usually public, so netguard's
// address-class rule passes them, but a request from the panel reaches the
// node agents and anything else that trusts the panel's address. Deny is a
// netguard.DenyFunc.
type FleetAddresses struct {
	nodes  FleetNodeLister
	logger *slog.Logger
	ifaces func() ([]net.Addr, error)
	lookup netguard.LookupFunc
	now    func() time.Time

	gate     chan struct{}
	addrs    []netip.Addr
	loadedAt time.Time
}

func NewFleetAddresses(nodes FleetNodeLister, logger *slog.Logger) *FleetAddresses {
	if logger == nil {
		logger = slog.Default()
	}
	return &FleetAddresses{
		nodes:  nodes,
		logger: logger,
		ifaces: net.InterfaceAddrs,
		lookup: net.DefaultResolver.LookupNetIP,
		now:    time.Now,
		gate:   make(chan struct{}, 1),
	}
}

// Deny returns the list, rebuilt once it is older than fleetAddressTTL. A
// rebuild that fails is an error rather than a stale or empty list, so the
// guard refuses every target until the list loads again.
func (f *FleetAddresses) Deny(ctx context.Context) ([]netip.Addr, error) {
	// A refresh can wait on DNS or the database. Requests queued behind it
	// must retain their own cancellation and connection deadlines.
	select {
	case f.gate <- struct{}{}:
		defer func() { <-f.gate }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !f.loadedAt.IsZero() && f.now().Sub(f.loadedAt) < fleetAddressTTL {
		return f.addrs, nil
	}
	addrs, err := f.load(ctx)
	if err != nil {
		return nil, err
	}
	f.addrs, f.loadedAt = addrs, f.now()
	return addrs, nil
}

func (f *FleetAddresses) load(ctx context.Context) ([]netip.Addr, error) {
	ifaces, err := f.ifaces()
	if err != nil {
		return nil, fmt.Errorf("fleet addresses: list interface addresses: %w", err)
	}
	var out []netip.Addr
	for _, a := range ifaces {
		if ipnet, ok := a.(*net.IPNet); ok {
			if addr, ok := netip.AddrFromSlice(ipnet.IP); ok {
				out = append(out, addr.Unmap())
			}
		}
	}

	nodes, err := f.nodes.ListAll(ctx)
	if err != nil {
		return nil, fmt.Errorf("fleet addresses: list nodes: %w", err)
	}
	for _, node := range nodes {
		addrs, err := f.NodeAddresses(ctx, node)
		var dnsErr *net.DNSError
		if literal := literalNodeAddress(node); len(literal) > 0 && errors.As(err, &dnsErr) && dnsErr.IsNotFound {
			// A name that does not exist cannot be dialled either, and the
			// node's literal inventory addresses still cover it, so one stale
			// agent_url must not take every tenant webhook down. Without a
			// literal address the node would be uncovered: fail closed.
			// NodeAddresses itself stays strict for callers that allow.
			f.logger.Warn("fleet addresses: node host does not resolve", "node", node.ID, "error", err)
			addrs, err = literal, nil
		}
		if err != nil {
			return nil, err
		}
		out = append(out, addrs...)
	}
	return out, nil
}

// NodeAddresses resolves the inventory addresses and agent endpoint. An
// account's HTTPS probe needs the same set the fleet guard denies, including
// an alternate address family.
func (f *FleetAddresses) NodeAddresses(ctx context.Context, node models.Node) ([]netip.Addr, error) {
	var out []netip.Addr
	for _, host := range []string{node.IPAddress, node.IPv6Address, agentURLHost(strings.TrimSpace(node.AgentURL))} {
		// Legacy IPv4 and agent URL hosts may be names.
		host = strings.TrimSpace(host)
		if host == "" {
			continue
		}
		if addr, err := netip.ParseAddr(host); err == nil {
			out = append(out, addr.Unmap())
			continue
		}
		resolved, err := f.lookup(ctx, "ip", host)
		if err != nil {
			f.logger.Warn("fleet addresses: resolve node host failed", "node", node.ID, "host", host, "error", err)
			return nil, fmt.Errorf("fleet addresses: resolve node %s host %q: %w", node.ID, host, err)
		}
		if len(resolved) == 0 {
			return nil, fmt.Errorf("fleet addresses: node %s host %q resolved to no addresses", node.ID, host)
		}
		for _, addr := range resolved {
			out = append(out, addr.Unmap())
		}
	}
	return out, nil
}

// literalNodeAddress returns the node's literal inventory addresses.
func literalNodeAddress(node models.Node) []netip.Addr {
	var out []netip.Addr
	for _, host := range []string{node.IPAddress, node.IPv6Address} {
		if addr, err := netip.ParseAddr(strings.TrimSpace(host)); err == nil {
			out = append(out, addr.Unmap())
		}
	}
	return out
}

// agentURLHost is the host in an agent_url, which agentclient accepts both as
// a URL ("https://host:port") and as a bare "host:port".
func agentURLHost(endpoint string) string {
	if u, err := url.Parse(endpoint); err == nil && u.Host != "" {
		return u.Hostname()
	}
	if host, _, err := net.SplitHostPort(endpoint); err == nil {
		return host
	}
	return endpoint
}
