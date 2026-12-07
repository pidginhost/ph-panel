// Package provider is the panel's compute-provider abstraction.
// One adapter per provider type implements Adapter; the registry
// looks one up by Provider.Type and the panel calls into it from
// the NodeProvisioner state machine.
//
// Adding a new provider:
//
//  1. Implement Adapter in a sub-package (e.g. internal/provider/digitalocean).
//  2. Register it from cmd/phpanel/main.go via Registry.Register.
//  3. Document the credentials JSON shape and any config keys.
//
// The panel never depends on a specific provider type from inside
// services/repos — every consumer takes Adapter through the registry.
package provider

import (
	"context"
	"errors"

	"github.com/pidginhost/ph-panel/core/internal/crypto"
	"github.com/pidginhost/ph-panel/core/internal/models"
)

// CreateRequest is the per-VM spec the panel sends to provider.Create.
// All fields are optional except Hostname and Image; adapters that
// require more (e.g. PidginHost requires Package) reject at Validate
// or at Create-time so the operator gets a deterministic error
// before the state machine starts billing them for a VM.
type CreateRequest struct {
	// Hostname is the FQDN the new server will use. The panel sets
	// this from the panel-side node name; receivers trust it for
	// SMTP HELO and the panel uses it as the SAN for the agent's
	// host TLS cert.
	Hostname string

	// Image is the provider-specific OS image identifier (id or
	// slug). Operators pick from ListImages results.
	Image string

	// Size is the provider-specific package/plan/sku identifier.
	// Optional only because some providers compute it from CPU/Mem
	// requests instead — in practice every provider we support
	// will need it, but keeping it as a typed field rather than a
	// magic key in Extras gives the operator a clear UI surface.
	Size string

	// Region is the provider-specific datacenter id. May be empty
	// when the provider auto-selects.
	Region string

	// SSHKeyID identifies an already-uploaded operator SSH key on
	// the provider, so the panel never has to ship a private key
	// through cloud-init. Optional but recommended.
	SSHKeyID string

	// CloudInit is the user-data script that runs on first boot.
	// The NodeProvisioner builds this — it's responsible for
	// dropping /etc/phpanel/agent.yaml with the bootstrap token,
	// fetching the agent binary, and starting the systemd unit.
	CloudInit string

	// Extras passes provider-specific options the typed fields
	// don't cover (e.g. pidginhost: project, fw_rules_set).
	// Adapters validate and ignore unknown keys.
	Extras map[string]string
}

// CreateResult is what an adapter returns after issuing the create
// call. The provider may return immediately (synchronous create) or
// hand back a tracking id and require Status polls (asynchronous);
// either way the panel keeps polling until State == StateRunning.
type CreateResult struct {
	VMID string

	// IPv4 / IPv6 are the public addresses the agent will reach
	// the panel on. Often empty at create time on async
	// providers — Status fills them in once boot completes.
	IPv4 string
	IPv6 string

	// State is the lifecycle reading at create time. Adapters MUST
	// return either StateProvisioning or StateRunning here.
	State State
}

// State is the canonical lifecycle reading the panel cares about.
// Adapters map their native states (active/running/booting/etc)
// onto this small set so NodeProvisioner doesn't have to know
// provider-specific vocabulary.
type State string

const (
	StateProvisioning State = "provisioning" // build / boot in progress
	StateRunning      State = "running"      // VM is up; agent may still need to install
	StateStopped      State = "stopped"
	StateError        State = "error"
	StateUnknown      State = "unknown"
)

// StatusResult bundles what we want from a Status poll. IPv4/IPv6
// fields update as the VM acquires addresses.
type StatusResult struct {
	State State
	IPv4  string
	IPv6  string
	// Message is provider-supplied detail for State == Error so
	// the panel can surface "out of capacity in region X" to the
	// operator instead of a generic failure.
	Message string
}

// Capabilities describes what features the adapter supports. The
// panel UI gates buttons (e.g. "Set rDNS") on this so an operator
// driving DigitalOcean doesn't see a non-functional control.
type Capabilities struct {
	SetRDNS     bool
	ListSizes   bool
	ListImages  bool
	ListRegions bool
}

// Option is a generic { id, label, description } row used for
// listing sizes / images / regions in the admin UI.
type Option struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

// Adapter is the provider-side surface every provider type
// implements. Methods that aren't supported should return
// ErrNotSupported (the registry passes Capabilities so callers can
// avoid invoking unsupported methods to begin with).
type Adapter interface {
	// Type returns the provider type slug (e.g. "pidginhost").
	// Must match models.Provider.Type.
	Type() string

	// Capabilities returns the static feature set this adapter
	// supports; used by the SPA to gate UI elements.
	Capabilities() Capabilities

	// Validate checks that the credentials work — typically by
	// hitting a cheap read-only endpoint. Called when an operator
	// adds or rotates credentials.
	Validate(ctx context.Context) error

	// Create launches a new VM matching req. Adapters MAY return
	// before the VM is fully booted; callers will poll Status.
	Create(ctx context.Context, req CreateRequest) (*CreateResult, error)

	// Status returns the current lifecycle reading for vmID.
	Status(ctx context.Context, vmID string) (*StatusResult, error)

	// Destroy terminates the VM. MUST be idempotent — the state
	// machine retries on partial failures and we don't want a
	// re-destroy to report "not found" as fatal.
	Destroy(ctx context.Context, vmID string) error

	// SetRDNS sets the PTR record for a public IP. Adapters that
	// don't support it return ErrNotSupported.
	SetRDNS(ctx context.Context, ip, hostname string) error

	// ListImages / ListSizes / ListRegions back the admin "Add
	// Node from Provider" wizard. Returning ErrNotSupported on
	// any of them is fine — the SPA falls back to a free-text
	// input and validates server-side.
	ListImages(ctx context.Context) ([]Option, error)
	ListSizes(ctx context.Context) ([]Option, error)
	ListRegions(ctx context.Context) ([]Option, error)
}

// ErrNotSupported tells callers the adapter doesn't implement the
// requested capability. Callers gate by Capabilities() before the
// call, so getting this back is a panel-side bug not an operator
// configuration issue.
var ErrNotSupported = errors.New("provider: capability not supported")

// Builder is the per-provider-type factory. Each adapter package
// registers its Builder at startup; the registry uses Builders to
// instantiate concrete adapters from a stored models.Provider row.
type Builder func(p *models.Provider, keyring *crypto.Keyring) (Adapter, error)

// Registry maps provider type slugs to Builders. Goroutine-safe by
// virtue of being write-once at startup.
type Registry struct {
	builders map[string]Builder
}

func NewRegistry() *Registry { return &Registry{builders: map[string]Builder{}} }

// Register installs a builder for a provider type. Idempotent
// — re-registering replaces the existing entry (used in tests
// to swap an adapter for a fake).
func (r *Registry) Register(typeSlug string, b Builder) {
	r.builders[typeSlug] = b
}

// Open instantiates the adapter for `p`. Returns ErrUnknownType when
// no builder is registered for the provider's type — that's a config
// drift signal: the panel binary was upgraded and dropped support, or
// the operator pointed the panel DB at a different fleet.
func (r *Registry) Open(p *models.Provider, keyring *crypto.Keyring) (Adapter, error) {
	b, ok := r.builders[p.Type]
	if !ok {
		return nil, ErrUnknownType
	}
	return b(p, keyring)
}

// Types returns the registered provider-type slugs. Stable order
// not guaranteed — callers that need stable ordering sort.
func (r *Registry) Types() []string {
	out := make([]string, 0, len(r.builders))
	for t := range r.builders {
		out = append(out, t)
	}
	return out
}

// ErrUnknownType is returned by Open when a provider type slug has
// no registered Builder.
var ErrUnknownType = errors.New("provider: unknown type")
