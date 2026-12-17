package admin

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/httputil"
	"github.com/pidginhost/ph-panel/core/internal/provider"
)

var mailDNSBLZones = []string{
	"zen.spamhaus.org",
	"bl.spamcop.net",
	"b.barracudacentral.org",
}

// PreflightCheck is one row in the bootstrap-readiness report
// surfaced to the operator on the node detail page. We run a
// half-dozen of these in parallel; each is independent and any
// can be "ok" / "warn" / "fail" / "pending". The SPA renders
// pass/warn/fail icons + a one-line hint when the operator's
// action is non-obvious.
type PreflightCheck struct {
	// Name is the short label shown in the UI (e.g. "DNS A record").
	Name string `json:"name"`
	// Status is one of "ok", "warn", "fail", "pending". "pending"
	// means the precondition for the check isn't met yet (e.g.
	// VM doesn't have an IP) so we couldn't run the check at all.
	Status string `json:"status"`
	// Detail carries the raw observation: "got 1.2.3.4, expected
	// 5.6.7.8" or "connection refused". Always rendered in mono.
	Detail string `json:"detail,omitempty"`
	// Hint is the one-liner operator action — "add an A record at
	// your registrar pointing host.example.com → 1.2.3.4". Empty
	// when the check passes.
	Hint string `json:"hint,omitempty"`
}

// RunNodePreflight executes the readiness probes for a single
// node. Used by the SPA's ProvisionCard while a node is mid-
// bootstrap so the operator sees DNS / connectivity issues
// before the bootstrap timer expires.
func (h *Handler) RunNodePreflight(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_node_id")
		return
	}
	node, err := h.nodes.FindByID(r.Context(), id)
	if err != nil || node == nil {
		httputil.RespondError(w, http.StatusNotFound, "node_not_found")
		return
	}

	// 4-second per-probe timeout — generous enough for slow DNS
	// resolvers, short enough that a hung check doesn't block
	// the whole report.
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()

	var (
		mu     sync.Mutex
		checks []PreflightCheck
	)
	add := func(c PreflightCheck) {
		mu.Lock()
		defer mu.Unlock()
		checks = append(checks, c)
	}

	var wg sync.WaitGroup

	// 1) Public DNS resolves the hostname to the agent's public IP.
	wg.Add(1)
	go func() {
		defer wg.Done()
		if node.Hostname == "" || node.IPAddress == "" {
			add(PreflightCheck{
				Name:   "DNS A record",
				Status: "pending",
				Detail: "hostname or ip_address not yet known",
			})
			return
		}
		add(checkPublicDNS(ctx, node.Hostname, node.IPAddress))
	}()

	// 2) Reverse DNS for the IP returns the same hostname.
	wg.Add(1)
	go func() {
		defer wg.Done()
		if node.IPAddress == "" || node.Hostname == "" {
			add(PreflightCheck{Name: "Reverse DNS", Status: "pending"})
			return
		}
		add(checkReverseDNS(ctx, node.IPAddress, node.Hostname))
	}()

	// 3) DNSBL/RBL status for mail-capable nodes. This is a
	// deliverability signal, not a bootstrap prerequisite; resolver
	// failures warn, confirmed listings fail.
	if node.MailEnabled {
		wg.Add(1)
		go func() {
			defer wg.Done()
			add(checkMailDNSBL(ctx, node.IPAddress))
		}()
	}

	// 3b) SPF on the node hostname. The agent rewrites the sender of
	// forwarded mail to an SRS address on that name; without an SPF
	// record listing the node, receivers fail those messages anyway.
	if node.MailEnabled {
		wg.Add(1)
		go func() {
			defer wg.Done()
			add(checkSRSDomainSPF(ctx, node.Hostname, node.IPAddress))
		}()
	}

	// 4) Agent gRPC port reachable. Bootstrap dials this from the
	// panel; if a firewall blocks 9090, the bootstrap retries
	// silently exhaust without a clear failure mode otherwise.
	wg.Add(1)
	go func() {
		defer wg.Done()
		add(checkAgentPort(ctx, node.AgentURL, node.IPAddress))
	}()

	// 5) Provider-side VM state. Helpful when the agent isn't
	// reachable so the operator knows whether the VM itself is
	// even running. Skipped for manual nodes.
	if node.ProviderID != nil && node.ProviderVMID != nil && h.provReg != nil && h.providers != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			prov, err := h.providers.FindByID(ctx, *node.ProviderID)
			if err != nil || prov == nil {
				add(PreflightCheck{Name: "Provider VM state", Status: "warn", Detail: "provider lookup failed"})
				return
			}
			adapter, err := h.provReg.Open(prov, h.encKeyring)
			if err != nil {
				add(PreflightCheck{Name: "Provider VM state", Status: "warn", Detail: err.Error()})
				return
			}
			add(checkVMState(ctx, adapter, *node.ProviderVMID))
		}()
	}

	wg.Wait()

	// Stable order so the SPA's row keys don't churn between polls.
	httputil.RespondJSON(w, http.StatusOK, sortChecks(checks))
}

// checkPublicDNS resolves hostname and reports whether one of the
// returned IPs matches expectedIP. Filters loopback / link-local
// IPs from the local resolver so a stale /etc/hosts entry doesn't
// silently pass the check (which was the trap that caught us
// during the host-cert ACME flow).
func checkPublicDNS(ctx context.Context, hostname, expectedIP string) PreflightCheck {
	c := PreflightCheck{Name: "DNS A record"}
	resolver := &net.Resolver{}
	addrs, err := resolver.LookupHost(ctx, hostname)
	if err != nil {
		c.Status = "fail"
		c.Detail = "lookup error: " + err.Error()
		c.Hint = "Add an A record at your DNS provider: " + hostname + " → " + expectedIP
		return c
	}
	for _, a := range addrs {
		ip := net.ParseIP(a)
		if ip == nil {
			continue
		}
		if ip.IsLoopback() || ip.IsLinkLocalUnicast() {
			continue
		}
		if a == expectedIP {
			c.Status = "ok"
			return c
		}
	}
	c.Status = "fail"
	c.Detail = "got " + strings.Join(addrs, ", ") + ", expected " + expectedIP
	c.Hint = "Update the A record for " + hostname + " to point at " + expectedIP
	return c
}

// checkReverseDNS verifies expectedHostname appears in PTR for ip.
// "warn" rather than "fail" — receivers reject SMTP from PTR-less
// IPs but the rest of the stack works fine. The Set-rDNS button
// in the UI fixes this for provider-hosted IPs.
func checkReverseDNS(ctx context.Context, ip, expectedHostname string) PreflightCheck {
	c := PreflightCheck{Name: "Reverse DNS"}
	expected := strings.TrimSuffix(strings.ToLower(expectedHostname), ".")
	resolver := &net.Resolver{}
	names, err := resolver.LookupAddr(ctx, ip)
	if err != nil {
		c.Status = "warn"
		c.Detail = "no PTR: " + err.Error()
		c.Hint = "Use the Set rDNS action to align PTR with the hostname (required for outbound SMTP)."
		return c
	}
	for _, n := range names {
		if strings.TrimSuffix(strings.ToLower(n), ".") == expected {
			c.Status = "ok"
			return c
		}
	}
	c.Status = "warn"
	c.Detail = "PTR returned " + strings.Join(names, ", ") + ", expected " + expectedHostname
	c.Hint = "Use the Set rDNS action — outbound mail will be rejected by major receivers otherwise."
	return c
}

type hostLookupResolver interface {
	LookupHost(ctx context.Context, host string) ([]string, error)
}

// checkMailDNSBL queries common DNSBL/RBL zones for the node's
// public IPv4. DNSBLs encode IPv4 lookups as reversed octets
// under the zone, e.g. 203.0.113.7 -> 7.113.0.203.zen.spamhaus.org.
func checkMailDNSBL(ctx context.Context, ip string) PreflightCheck {
	return checkMailDNSBLWithResolver(ctx, &net.Resolver{}, ip, mailDNSBLZones)
}

func checkMailDNSBLWithResolver(ctx context.Context, resolver hostLookupResolver, ip string, zones []string) PreflightCheck {
	c := PreflightCheck{Name: "Mail DNSBL"}
	if strings.TrimSpace(ip) == "" {
		c.Status = "pending"
		c.Detail = "ip_address not yet known"
		return c
	}
	parsed := net.ParseIP(strings.TrimSpace(ip))
	if parsed == nil {
		c.Status = "pending"
		c.Detail = "invalid ip_address"
		return c
	}
	v4 := parsed.To4()
	if v4 == nil {
		c.Status = "pending"
		c.Detail = "DNSBL check currently supports IPv4 only"
		return c
	}

	var warnings []string
	for _, zone := range zones {
		zone = strings.TrimSuffix(strings.TrimSpace(zone), ".")
		if zone == "" {
			continue
		}
		query := reverseIPv4ForDNSBL(v4) + "." + zone
		addrs, err := resolver.LookupHost(ctx, query)
		if err == nil && len(addrs) > 0 {
			c.Status = "fail"
			c.Detail = "listed by " + zone + ": " + strings.Join(addrs, ", ")
			c.Hint = "Resolve the blacklist listing before sending production mail from this node."
			return c
		}
		if err != nil && !isDNSNotFound(err) {
			warnings = append(warnings, zone+" lookup error: "+err.Error())
		}
	}
	if len(warnings) > 0 {
		c.Status = "warn"
		c.Detail = strings.Join(warnings, "; ")
		c.Hint = "Retry the DNSBL check or verify the node IP with your preferred blacklist monitor."
		return c
	}
	c.Status = "ok"
	return c
}

type txtLookupResolver interface {
	LookupTXT(ctx context.Context, name string) ([]string, error)
}

func checkSRSDomainSPF(ctx context.Context, hostname, ip string) PreflightCheck {
	return checkSRSDomainSPFWithResolver(ctx, &net.Resolver{}, hostname, ip)
}

// checkSRSDomainSPFWithResolver passes when the hostname's SPF record
// authorizes the node through a, mx, or an ip4/ip6 range holding its
// address. include: and redirect= are not followed, so a record that
// authorizes the node only through them warns.
func checkSRSDomainSPFWithResolver(ctx context.Context, resolver txtLookupResolver, hostname, ip string) PreflightCheck {
	c := PreflightCheck{Name: "SRS domain SPF"}
	hostname = strings.TrimSuffix(strings.TrimSpace(hostname), ".")
	addr := net.ParseIP(strings.TrimSpace(ip))
	if hostname == "" || addr == nil {
		c.Status = "pending"
		c.Detail = "hostname or ip_address not yet known"
		return c
	}
	c.Status = "warn"
	c.Hint = "Publish \"v=spf1 a -all\" as a TXT record on " + hostname + ": forwarded mail is sent from SRS addresses on that name."
	records, err := resolver.LookupTXT(ctx, hostname)
	if err != nil && !isDNSNotFound(err) {
		c.Detail = "TXT lookup error: " + err.Error()
		return c
	}
	for _, record := range records {
		fields := strings.Fields(record)
		if len(fields) == 0 || !strings.EqualFold(fields[0], "v=spf1") {
			continue
		}
		for _, term := range fields[1:] {
			if spfTermAuthorizes(strings.ToLower(term), addr) {
				c.Status, c.Hint = "ok", ""
				return c
			}
		}
		c.Detail = "SPF record does not list " + addr.String() + " through a, mx, ip4 or ip6 (include: is not evaluated): " + record
		return c
	}
	c.Detail = "no SPF record on " + hostname
	return c
}

func spfTermAuthorizes(term string, addr net.IP) bool {
	term = strings.TrimPrefix(term, "+")
	switch {
	case term == "a" || term == "mx":
		return true
	case strings.HasPrefix(term, "ip4:") || strings.HasPrefix(term, "ip6:"):
		value := term[len("ip4:"):]
		if !strings.Contains(value, "/") {
			other := net.ParseIP(value)
			return other != nil && other.Equal(addr)
		}
		_, network, err := net.ParseCIDR(value)
		return err == nil && network.Contains(addr)
	}
	return false
}

func reverseIPv4ForDNSBL(v4 net.IP) string {
	return strconv.Itoa(int(v4[3])) + "." +
		strconv.Itoa(int(v4[2])) + "." +
		strconv.Itoa(int(v4[1])) + "." +
		strconv.Itoa(int(v4[0]))
}

func isDNSNotFound(err error) bool {
	var dnsErr *net.DNSError
	return errors.As(err, &dnsErr) && dnsErr.IsNotFound
}

// checkAgentPort dials the agent's bootstrap port. Distinguishes
// "connection refused" (agent not started — operator hasn't run
// the install script) from "i/o timeout" (firewall blocks the
// port — different remediation). 3s connect deadline.
func checkAgentPort(ctx context.Context, agentURL, ipAddress string) PreflightCheck {
	c := PreflightCheck{Name: "Agent reachable"}
	hostport := hostPortFromURL(agentURL)
	if hostport == "" && ipAddress != "" {
		hostport = net.JoinHostPort(ipAddress, "9090")
	}
	if hostport == "" {
		c.Status = "pending"
		c.Detail = "agent_url not yet set"
		return c
	}
	d := net.Dialer{Timeout: 3 * time.Second}
	conn, err := d.DialContext(ctx, "tcp", hostport)
	if err == nil {
		_ = conn.Close()
		c.Status = "ok"
		c.Detail = hostport
		return c
	}
	c.Detail = err.Error()
	switch {
	case strings.Contains(err.Error(), "connection refused"):
		c.Status = "warn"
		c.Hint = "VM is up but the agent isn't listening yet. Run the install command on the VM."
	case strings.Contains(err.Error(), "no route") || strings.Contains(err.Error(), "i/o timeout"):
		c.Status = "fail"
		c.Hint = "Open TCP " + hostport + " on the VM's firewall — the panel needs to dial it for bootstrap."
	default:
		c.Status = "warn"
	}
	return c
}

// checkVMState consults the provider for the VM's lifecycle state.
// "running" → ok; "provisioning" → pending; everything else →
// warn with the provider's own message so operators have
// something searchable to paste into the support ticket.
func checkVMState(ctx context.Context, adapter provider.Adapter, vmID string) PreflightCheck {
	c := PreflightCheck{Name: "Provider VM state"}
	st, err := adapter.Status(ctx, vmID)
	if err != nil {
		c.Status = "warn"
		c.Detail = err.Error()
		return c
	}
	switch st.State {
	case provider.StateRunning:
		c.Status = "ok"
	case provider.StateProvisioning:
		c.Status = "pending"
		c.Detail = "VM still booting"
	case provider.StateError:
		c.Status = "fail"
		c.Detail = st.Message
		c.Hint = "Check the provider dashboard — the VM is in an error state."
	case provider.StateStopped:
		c.Status = "warn"
		c.Detail = "VM is stopped"
		c.Hint = "Start the VM in the provider dashboard."
	default:
		c.Status = "warn"
		c.Detail = string(st.State)
	}
	return c
}

// hostPortFromURL extracts host:port from a "https://host:port"
// agent URL. Returns "" when the URL is empty / malformed; caller
// falls back to ip_address + default port 9090.
func hostPortFromURL(s string) string {
	if s == "" {
		return ""
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return ""
	}
	if u.Port() == "" {
		return net.JoinHostPort(u.Hostname(), "9090")
	}
	return u.Host
}

// sortChecks returns checks in a stable display order (DNS first,
// then agent reachability, then VM state). React's row keys
// match check.Name so a moving check would flicker; pinning the
// order eliminates that.
func sortChecks(in []PreflightCheck) []PreflightCheck {
	order := []string{"DNS A record", "Reverse DNS", "Mail DNSBL", "SRS domain SPF", "Agent reachable", "Provider VM state"}
	out := make([]PreflightCheck, 0, len(in))
	for _, name := range order {
		for _, c := range in {
			if c.Name == name {
				out = append(out, c)
			}
		}
	}
	// Append anything we missed (defensive against a future
	// check landing here without an order entry).
	for _, c := range in {
		found := false
		for _, oc := range out {
			if oc.Name == c.Name {
				found = true
				break
			}
		}
		if !found {
			out = append(out, c)
		}
	}
	return out
}
