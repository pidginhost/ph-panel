package models

import (
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
)

const (
	NodeModeAllInOne    = "all_in_one"
	NodeModeIndependent = "independent"

	// NodeType* say what a node is for. A dns_only node serves the DNS
	// fleet and never hosts accounts.
	NodeTypeHosting = "hosting"
	NodeTypeStatic  = "static"
	NodeTypeDNSOnly = "dns_only"

	NodeStatusActive       = "active"
	NodeStatusProvisioning = "provisioning"
	NodeStatusDisabled     = "disabled"

	// ProvisionState* track auto-provisioning lifecycle (migration
	// #48). Manual nodes default to "ready" and never transition;
	// auto-provisioned nodes walk pending → creating → cloud_init
	// → registering → ready. "error" is terminal-pending-retry.
	ProvisionStateReady       = "ready"
	ProvisionStatePending     = "pending"
	ProvisionStateCreating    = "creating"
	ProvisionStateCloudInit   = "cloud_init"
	ProvisionStateRegistering = "registering"
	ProvisionStateError       = "error"

	ServiceTypeFileManager = "file_manager"
	ServiceTypeDatabase    = "database"
	ServiceTypeMail        = "mail"
)

// ErrNodeDNSOnly is returned when an account would be placed on a
// dns_only node.
var ErrNodeDNSOnly = errors.New("node is DNS-only and cannot host accounts")

// ServiceTypeToApp maps node service types to app names used in app_connections.
var ServiceTypeToApp = map[string]string{
	ServiceTypeFileManager: "file-manager",
	ServiceTypeDatabase:    "db-manager",
	ServiceTypeMail:        "webmail",
}

type Node struct {
	ID                uuid.UUID  `json:"id"`
	Name              string     `json:"name"`
	Hostname          string     `json:"hostname"`
	IPAddress         string     `json:"ip_address"`
	IPv6Address       string     `json:"ipv6_address"`
	NodeType          string     `json:"node_type"`
	Mode              string     `json:"mode"`
	Status            string     `json:"status"`
	MaxAccounts       int        `json:"max_accounts"`
	Notes             string     `json:"notes"`
	AgentURL          string     `json:"agent_url"`
	AgentToken        string     `json:"-"`
	DNSEnabled        bool       `json:"dns_enabled"`
	MailEnabled       bool       `json:"mail_enabled"`
	AppsEnabled       bool       `json:"apps_enabled"`
	RedisEnabled      bool       `json:"redis_enabled"`
	PostgresqlEnabled bool       `json:"postgresql_enabled"`
	MysqlEnabled      bool       `json:"mysql_enabled"`
	AgentCertFP       *string    `json:"agent_cert_fingerprint,omitempty"`
	AgentCertNotAfter *time.Time `json:"agent_cert_not_after,omitempty"`
	// AgentCertIssuedAt is the wall-clock time at which the currently-
	// stored AgentCertFP was issued (bootstrap or RenewCert). Unlike
	// BootstrappedAt — which records the *first* successful bootstrap
	// and is preserved across renewals for audit — this field is
	// rewritten on every renewal so the rate-limit check has a sound
	// "time since last issuance" reading regardless of certificate
	// validity.
	AgentCertIssuedAt *time.Time `json:"agent_cert_issued_at,omitempty"`
	BootstrappedAt    *time.Time `json:"bootstrapped_at,omitempty"`
	// AgentCertPrevFP is the leaf that authenticated the last renewal.
	// It stays accepted until AgentCertPrevValidUntil so an agent that
	// did not receive or could not store its renewed cert can still
	// reach the panel; bootstrap clears both.
	AgentCertPrevFP         *string    `json:"-"`
	AgentCertPrevValidUntil *time.Time `json:"-"`
	// RevokedAt is set when an operator revokes the node's mTLS cert
	// via phpanelctl. The panel's VerifyPeerCertificate hook refuses
	// any mTLS connection whose client-cert CN matches a node with a
	// non-nil RevokedAt — no CRL / OCSP infrastructure, just a DB
	// lookup per inbound handshake.
	RevokedAt *time.Time `json:"revoked_at,omitempty"`

	// Provider-side bookkeeping for auto-provisioned nodes.
	// ProviderID/ProviderVMID are nil on manual nodes; the
	// provisioner sets them when the panel created the VM via a
	// cloud provider. ProvisionState mirrors migration #48 — see
	// the ProvisionState* constants above.
	ProviderID     *uuid.UUID      `json:"provider_id,omitempty"`
	ProviderVMID   *string         `json:"provider_vm_id,omitempty"`
	ProvisionState string          `json:"provision_state"`
	ProvisionError *string         `json:"provision_error,omitempty"`
	ProvisionSpec  json.RawMessage `json:"provision_spec,omitempty"`

	// Labels group nodes for label-scoped fleet pushes. Empty
	// means the node receives only fleet-wide payloads (runtimes
	// with empty `scope`); non-empty means the FleetPusher
	// intersects this list with the runtime's `scope` to decide
	// whether to push. Free-form strings — typical conventions:
	// "wp", "edge", "test", region tags.
	Labels []string `json:"labels"`

	// DbClusterID is set when the node is a member of a Patroni HA
	// cluster (stamped by DbClusterRepo.AddMember). NULL = not a cluster
	// member. Additive on top of the postgresql_enabled capability flag.
	DbClusterID *uuid.UUID `json:"db_cluster_id,omitempty"`

	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Hosts reports whether this node can host an account of the given kind.
func (n *Node) Hosts(kind string) bool {
	return (kind == KindHosting && n.NodeType == NodeTypeHosting) ||
		(kind == KindStatic && n.NodeType == NodeTypeStatic)
}

var ErrPlanKindMismatch = errors.New("plan_kind_mismatch")
var ErrNodeKindMismatch = errors.New("node_kind_mismatch")

func (n *Node) CheckKind(kind string) error {
	if n.NodeType == NodeTypeDNSOnly {
		return ErrNodeDNSOnly
	}
	if !n.Hosts(kind) {
		return ErrNodeKindMismatch
	}
	return nil
}

// AgentCertTrust returns the leaves the panel accepts from this node's
// agent.
func (n *Node) AgentCertTrust() AgentCertTrust {
	return AgentCertTrust{
		RevokedAt:       n.RevokedAt,
		Fingerprint:     n.AgentCertFP,
		PrevFingerprint: n.AgentCertPrevFP,
		PrevValidUntil:  n.AgentCertPrevValidUntil,
	}
}

// Provider represents a cloud-compute provider the panel can drive
// to create VMs for new nodes. Credentials are stored encrypted
// (AES-256-GCM with the panel's encryption key); the cleartext
// shape is provider-specific and unmarshalled inside the matching
// adapter.
type Provider struct {
	ID             uuid.UUID       `json:"id"`
	Type           string          `json:"type"` // "pidginhost" today, more later
	Name           string          `json:"name"`
	CredentialsEnc []byte          `json:"-"`
	Config         json.RawMessage `json:"config"`
	Enabled        bool            `json:"enabled"`
	CreatedAt      time.Time       `json:"created_at"`
	UpdatedAt      time.Time       `json:"updated_at"`
}

type NodeService struct {
	ID          uuid.UUID       `json:"id"`
	NodeID      uuid.UUID       `json:"node_id"`
	ServiceType string          `json:"service_type"`
	Engine      *string         `json:"engine,omitempty"`
	Protocol    string          `json:"protocol"`
	Host        string          `json:"host"`
	Port        int             `json:"port"`
	RootPath    string          `json:"root_path"`
	ExtraConfig json.RawMessage `json:"extra_config"`
	IsDefault   bool            `json:"is_default"`
	CreatedAt   time.Time       `json:"created_at"`
	UpdatedAt   time.Time       `json:"updated_at"`
}
