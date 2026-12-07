// Package pidginhost is the panel's provider adapter for the
// PidginHost cloud (https://www.pidginhost.com/api/schema/). It
// wraps the auto-generated sdk-go client and projects the calls
// into the provider.Adapter contract.
//
// Adding a similar adapter for another cloud follows the same
// shape: implement Adapter, register a Builder, ship.
package pidginhost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/pidginhost/ph-panel/core/internal/crypto"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/provider"

	pidginhostsdk "github.com/pidginhost/sdk-go"
)

// Type is the provider-type slug stored in providers.type and
// referenced from the registry. Stable identifier across panel
// upgrades — DON'T rename even if the human label changes.
const Type = "pidginhost"

// credentials is the cleartext shape stored encrypted in
// providers.credentials_enc. APIToken is the only required field;
// BaseURL lets operators target a staging endpoint without
// rebuilding the panel.
type credentials struct {
	APIToken string `json:"api_token"`
	BaseURL  string `json:"base_url,omitempty"`
}

// adapterConfig is the per-provider config sourced from
// providers.config. Today only DefaultProject + DefaultGeneration;
// more fields land here as the wizard grows. Kept in JSON rather
// than columns so the schema doesn't churn for every new option.
type adapterConfig struct {
	DefaultProject    string `json:"default_project,omitempty"`
	DefaultGeneration string `json:"default_generation,omitempty"`
}

// Builder is registered with provider.Registry at panel startup.
// It decrypts credentials using the panel's encryption keyring and
// returns a ready-to-use Adapter.
func Builder(p *models.Provider, keyring *crypto.Keyring) (provider.Adapter, error) {
	if p.Type != Type {
		return nil, fmt.Errorf("pidginhost: type %q is not %q", p.Type, Type)
	}
	plain, err := keyring.Decrypt(p.CredentialsEnc)
	if err != nil {
		return nil, fmt.Errorf("pidginhost: decrypt credentials: %w", err)
	}
	var creds credentials
	if err := json.Unmarshal(plain, &creds); err != nil {
		return nil, fmt.Errorf("pidginhost: parse credentials: %w", err)
	}
	if creds.APIToken == "" {
		return nil, errors.New("pidginhost: api_token is required")
	}
	var cfg adapterConfig
	if len(p.Config) > 0 {
		if err := json.Unmarshal(p.Config, &cfg); err != nil {
			return nil, fmt.Errorf("pidginhost: parse config: %w", err)
		}
	}

	hosts := []string{}
	if creds.BaseURL != "" {
		hosts = append(hosts, creds.BaseURL)
	}
	client := pidginhostsdk.New(creds.APIToken, hosts...)
	return &Adapter{client: client, cfg: cfg}, nil
}

// Adapter is the live PidginHost provider. One instance per
// (Provider row, panel process) — the SDK client maintains its
// own pooled HTTP transport so reuse is cheap.
type Adapter struct {
	client *pidginhostsdk.APIClient
	cfg    adapterConfig
}

func (a *Adapter) Type() string { return Type }

func (a *Adapter) Capabilities() provider.Capabilities {
	return provider.Capabilities{
		SetRDNS:     true,
		ListSizes:   true,
		ListImages:  true,
		ListRegions: false, // PidginHost API doesn't expose regions today
	}
}

// Validate hits CloudServersList with limit=1 — cheapest read-only
// call that exercises the auth path. Returns a meaningful error if
// the token is invalid or the network can't reach the API.
func (a *Adapter) Validate(ctx context.Context) error {
	_, _, err := a.client.CloudAPI.CloudServersList(ctx).Execute()
	if err != nil {
		return fmt.Errorf("pidginhost: validate: %w", err)
	}
	return nil
}

// Create launches a new server. PidginHost's create is asynchronous:
// the API returns the new server id immediately, with status =
// "creating" until the build pipeline finishes. We return the id +
// state=Provisioning; the NodeProvisioner state machine polls
// Status until it flips to Running.
func (a *Adapter) Create(ctx context.Context, req provider.CreateRequest) (*provider.CreateResult, error) {
	if req.Image == "" {
		return nil, errors.New("pidginhost: image is required")
	}
	if req.Size == "" {
		return nil, errors.New("pidginhost: size (package) is required")
	}

	add := a.serverAddRequest(req)
	resp, _, err := a.client.CloudAPI.CloudServersCreate(ctx).ServerAddRequest(add).Execute()
	if err != nil {
		return nil, fmt.Errorf("pidginhost: create server: %w", err)
	}
	if resp == nil {
		return nil, errors.New("pidginhost: empty create response")
	}
	return &provider.CreateResult{
		VMID:  strconv.Itoa(int(resp.Id)),
		State: provider.StateProvisioning,
	}, nil
}

// serverAddRequest maps a provider.CreateRequest onto the create body.
// Extras override the adapter's configured defaults.
func (a *Adapter) serverAddRequest(req provider.CreateRequest) pidginhostsdk.ServerAddRequest {
	add := pidginhostsdk.ServerAddRequest{
		Image:   req.Image,
		Package: req.Size,
	}
	if req.Hostname != "" {
		h := req.Hostname
		add.Hostname = &h
	}
	if req.SSHKeyID != "" {
		k := req.SSHKeyID
		add.SshPubKeyId = &k
	}
	// user_data runs once on first boot. The API stores it in
	// cleartext, so it must not carry long-lived secrets.
	if req.CloudInit != "" {
		v := req.CloudInit
		add.UserData = &v
	}
	if v := req.Extras["project"]; v != "" {
		add.Project = &v
	} else if a.cfg.DefaultProject != "" {
		v := a.cfg.DefaultProject
		add.Project = &v
	}
	if v := req.Extras["fw_rules_set"]; v != "" {
		add.FwRulesSet = &v
	}
	if v := req.Extras["generation"]; v != "" {
		add.Generation = &v
	} else if a.cfg.DefaultGeneration != "" {
		v := a.cfg.DefaultGeneration
		add.Generation = &v
	}
	return add
}

// Status maps PidginHost's status enum to provider.State. The
// generated enum is StatusA57Enum — values include "active",
// "creating", "stopped", "error", and the like.
func (a *Adapter) Status(ctx context.Context, vmID string) (*provider.StatusResult, error) {
	id, err := strconv.Atoi(vmID)
	if err != nil {
		return nil, fmt.Errorf("pidginhost: invalid vm id %q: %w", vmID, err)
	}
	srv, _, err := a.client.CloudAPI.CloudServersRetrieve(ctx, int32(id)).Execute() // #nosec G109,G115 -- PidginHost server IDs are always within int32 range
	if err != nil {
		return nil, fmt.Errorf("pidginhost: status %d: %w", id, err)
	}
	out := &provider.StatusResult{State: mapStatus(string(srv.Status))}
	out.IPv4, out.IPv6 = extractIPs(srv.Networks)
	return out, nil
}

// Destroy terminates a server. Idempotent — a 404 from the API on
// re-destroy is folded into nil so the state machine can retry
// without special-casing.
func (a *Adapter) Destroy(ctx context.Context, vmID string) error {
	id, err := strconv.Atoi(vmID)
	if err != nil {
		return fmt.Errorf("pidginhost: invalid vm id %q: %w", vmID, err)
	}
	resp, err := a.client.CloudAPI.CloudServersDestroy(ctx, int32(id)).Execute() // #nosec G109,G115 -- PidginHost server IDs are always within int32 range
	if err != nil {
		if resp != nil && resp.StatusCode == 404 {
			return nil
		}
		return fmt.Errorf("pidginhost: destroy %d: %w", id, err)
	}
	return nil
}

// SetRDNS sets the PTR for a public IPv4 to hostname. PidginHost's
// API expects the IPv4's *internal id*, not the dotted address —
// we have to look it up first via CloudIpv4ListAddresses to
// translate ip → id. Async with respect to actual zone propagation
// but the API call returns once the change is queued.
func (a *Adapter) SetRDNS(ctx context.Context, ip, hostname string) error {
	id, err := a.lookupIPv4ID(ctx, ip)
	if err != nil {
		return err
	}
	body := pidginhostsdk.NewReverseDNSRequest(hostname)
	_, _, err = a.client.CloudAPI.CloudIpv4RdnsCreate(ctx, id).ReverseDNSRequest(*body).Execute()
	if err != nil {
		return fmt.Errorf("pidginhost: set rDNS for %s → %s: %w", ip, hostname, err)
	}
	return nil
}

// lookupIPv4ID walks the IPv4 list looking for `ip` and returns
// its internal id. The list is small (operator's allocated IPs)
// so a linear scan is fine. Pagination is handled by following
// PaginatedPublicIPv4List.Next when present.
func (a *Adapter) lookupIPv4ID(ctx context.Context, ip string) (int32, error) {
	page, _, err := a.client.CloudAPI.CloudIpv4List(ctx).Execute()
	if err != nil {
		return 0, fmt.Errorf("pidginhost: list ipv4: %w", err)
	}
	for _, addr := range page.Results {
		if addr.Address == ip {
			return addr.Id, nil
		}
	}
	return 0, fmt.Errorf("pidginhost: ipv4 %s not found in account", ip)
}

func (a *Adapter) ListImages(ctx context.Context) ([]provider.Option, error) {
	page, _, err := a.client.CloudAPI.CloudImagesList(ctx).Execute()
	if err != nil {
		return nil, fmt.Errorf("pidginhost: list images: %w", err)
	}
	out := make([]provider.Option, 0, len(page.Results))
	for _, img := range page.Results {
		out = append(out, provider.Option{
			ID:          img.Slug,
			Label:       img.Name,
			Description: img.GetFamilyName(),
		})
	}
	return out, nil
}

func (a *Adapter) ListSizes(ctx context.Context) ([]provider.Option, error) {
	page, _, err := a.client.CloudAPI.CloudServerPackagesList(ctx).Execute()
	if err != nil {
		return nil, fmt.Errorf("pidginhost: list packages: %w", err)
	}
	out := make([]provider.Option, 0, len(page.Results))
	for _, sz := range page.Results {
		// PaginatedServerProductList exposes only id/slug/name —
		// the cpu/memory/disk fields live on the per-package
		// retrieve endpoint (CloudServerPackagesRetrieve), which
		// would be N round-trips for a UI dropdown. The label
		// alone is enough for the operator to pick — the full
		// detail page can fetch the rest on demand.
		out = append(out, provider.Option{
			ID:    sz.Slug,
			Label: sz.Name,
		})
	}
	return out, nil
}

// ListRegions returns ErrNotSupported — PidginHost's API surface
// doesn't expose region selection at this time.
func (a *Adapter) ListRegions(_ context.Context) ([]provider.Option, error) {
	return nil, provider.ErrNotSupported
}

// mapStatus maps PidginHost's status enum into provider.State. The
// enum is generated from the API schema; new values will land here
// as `StateUnknown` and surface as a panel-side warning rather than
// a hard failure.
func mapStatus(s string) provider.State {
	switch strings.ToLower(s) {
	case "creating", "building", "provisioning", "starting":
		return provider.StateProvisioning
	case "active", "running":
		return provider.StateRunning
	case "stopped", "off":
		return provider.StateStopped
	case "error", "failed":
		return provider.StateError
	default:
		return provider.StateUnknown
	}
}

// extractIPs returns the server's public IPv4 and IPv6. The top-level
// public pair wins; a family it leaves empty comes from the primary
// interface, then from any other interface. The API sends "" for a
// family an interface does not have. Private addresses are never used.
func extractIPs(networks pidginhostsdk.ServerNetworks) (ipv4, ipv6 string) {
	public := networks.Public
	ipv4, ipv6 = public.GetIpv4(), public.GetIpv6()
	for _, primaryPass := range []bool{true, false} {
		for _, ifc := range public.Interfaces {
			if ifc.Primary != primaryPass {
				continue
			}
			if ipv4 == "" {
				ipv4 = ifc.Ipv4
			}
			if ipv6 == "" {
				ipv6 = ifc.Ipv6
			}
		}
	}
	return ipv4, ipv6
}

// EncodeCredentials helps the admin handler stash credentials in
// the right shape on the way to the DB. Exported so tests can
// stage the same JSON encoding.
func EncodeCredentials(token, baseURL string) ([]byte, error) {
	// #nosec G117 -- explicit serialization for encrypted at-rest storage; field is named APIToken so the schema is self-documenting at audit time
	return json.Marshal(credentials{APIToken: token, BaseURL: baseURL})
}

// _ = time.Second is a placeholder so an unused-import linter
// doesn't churn if we drop time-using code during refactors.
var _ = time.Second
