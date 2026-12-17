package models

import (
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

const (
	DomainTypeMain      = "main"
	DomainTypeAddon     = "addon"
	DomainTypeParked    = "parked"
	DomainTypeSubdomain = "subdomain"

	DomainStatusActive     = "active"
	DomainStatusSuspended  = "suspended"
	DomainStatusPendingDNS = "pending_dns"
	DomainStatusDeleted    = "deleted"

	DomainMailRoutingLocal  = "local"
	DomainMailRoutingRemote = "remote"

	DomainErrorPageMaxContentBytes = 64 * 1024

	// MTA-STS (RFC 8461) policy mode for a domain's mail. "none"
	// publishes nothing; "testing" advertises the policy but senders
	// still deliver on TLS failure (reporting via TLS-RPT); "enforce"
	// tells senders to refuse delivery when the MX cert/TLS does not
	// validate against the policy.
	MTASTSModeNone    = "none"
	MTASTSModeTesting = "testing"
	MTASTSModeEnforce = "enforce"

	// How an account proved it owns a domain (domains.ownership_verified_via).
	OwnershipViaLegacy     = "legacy"
	OwnershipViaDelegation = "delegation"
	OwnershipViaTXT        = "txt"
	OwnershipViaParent     = "parent"
	OwnershipViaOwner      = "owner"
	OwnershipViaImport     = "import"

	// OwnershipTXTLabel is prefixed to a domain to form the name of its
	// ownership TXT record, whose value is OwnershipTXTPrefix + token.
	OwnershipTXTLabel  = "_phpanel-verify"
	OwnershipTXTPrefix = "phpanel-verify="
)

// NormalizeMTASTSMode lower-cases and trims a mode, mapping the empty
// string and any unrecognised value to "none" so an unset or bad value
// never publishes a policy by accident.
func NormalizeMTASTSMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case MTASTSModeTesting:
		return MTASTSModeTesting
	case MTASTSModeEnforce:
		return MTASTSModeEnforce
	default:
		return MTASTSModeNone
	}
}

// ValidMTASTSMode reports whether mode is one of the three accepted
// values, case-insensitively. Used to reject API input before storage.
func ValidMTASTSMode(mode string) bool {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case MTASTSModeNone, MTASTSModeTesting, MTASTSModeEnforce:
		return true
	default:
		return false
	}
}

type Domain struct {
	ID             uuid.UUID  `json:"id"`
	AccountID      uuid.UUID  `json:"account_id"`
	Name           string     `json:"name"`
	Type           string     `json:"type"`
	DocumentRoot   string     `json:"document_root"`
	Status         string     `json:"status"`
	MailRouting    string     `json:"mail_routing"`
	SSLEnabled     bool       `json:"ssl_enabled"`
	Username       string     `json:"username,omitempty"`
	SSLExpiresAt   *time.Time `json:"ssl_expires_at,omitempty"`
	SSLIssuer      string     `json:"ssl_issuer,omitempty"`
	SSLFingerprint string     `json:"ssl_fingerprint,omitempty"`
	// SSLMode is "acme" (default) or "custom" (tenant-uploaded cert).
	SSLMode string `json:"ssl_mode,omitempty"`
	// MTASTSMode controls MTA-STS policy publication for this domain's
	// mail: "none", "testing", or "enforce". See NormalizeMTASTSMode.
	MTASTSMode string `json:"mta_sts_mode,omitempty"`
	// DirectoryIndexMode is the whole-site autoindex (directory listing)
	// control: "default" (nginx default = off), "enabled", or "disabled".
	DirectoryIndexMode string `json:"directory_index_mode,omitempty"`
	// PHPVersion is the per-domain PHP version override (MultiPHP).
	// Empty inherits the account's runtime_version. Only meaningful
	// when the account runtime is php; validated against the runtime
	// catalog at the API layer.
	PHPVersion string `json:"php_version,omitempty"`
	// WAFMode is the per-domain ModSecurity mode: "" or "off" (no WAF),
	// "on" (blocking), "detect" (DetectionOnly). See NormalizeWAFMode.
	WAFMode string `json:"waf_mode,omitempty"`
	// CAAEnabled publishes the panel's CAA records at the zone apex, which
	// limit certificate issuance to the CAs the panel orders from.
	CAAEnabled bool `json:"caa_enabled"`
	// AliasTargetDomainID is the main or addon domain whose site a parked
	// domain shows. Nil for other types, and for a parked domain with a
	// folder of its own or whose target was removed.
	AliasTargetDomainID *uuid.UUID `json:"alias_target_domain_id,omitempty"`
	// OwnershipVerifiedAt is when the account proved it owns the domain.
	// Until then the node gets the domain without local mail delivery,
	// forwarders, sender rights or DKIM signing.
	OwnershipVerifiedAt *time.Time `json:"ownership_verified_at,omitempty"`
	// OwnershipVerifiedVia is one of the OwnershipVia values. On Create it
	// is the method a trusted creator already verified the domain by.
	OwnershipVerifiedVia string `json:"ownership_verified_via,omitempty"`
	// OwnershipToken is the value the domain's ownership TXT record holds.
	OwnershipToken string `json:"-"`
	// AES-256-GCM sealed PEM bytes when ssl_mode='custom'. Server-side only.
	CustomCertEncrypted []byte    `json:"-"`
	CustomKeyEncrypted  []byte    `json:"-"`
	CreatedAt           time.Time `json:"created_at"`
	UpdatedAt           time.Time `json:"updated_at"`
}

type DomainRedirect struct {
	ID           uuid.UUID `json:"id"`
	AccountID    uuid.UUID `json:"account_id"`
	DomainID     uuid.UUID `json:"domain_id"`
	SourcePath   string    `json:"source_path"`
	TargetURL    string    `json:"target_url"`
	StatusCode   int       `json:"status_code"`
	PreservePath bool      `json:"preserve_path"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// DomainErrorPage is a tenant-managed custom error page for one HTTP
// status (403/404/500) on a domain. ContentHTML is served verbatim by
// the agent's nginx provisioner via error_page.
type DomainErrorPage struct {
	ID          uuid.UUID `json:"id"`
	AccountID   uuid.UUID `json:"account_id"`
	DomainID    uuid.UUID `json:"domain_id"`
	StatusCode  int       `json:"status_code"`
	ContentHTML string    `json:"content_html"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

func ValidDomainErrorPageStatusCode(code int) bool {
	switch code {
	case 403, 404, 500:
		return true
	default:
		return false
	}
}

func ValidDomainErrorPageContent(content string) bool {
	return content != "" &&
		len(content) <= DomainErrorPageMaxContentBytes &&
		utf8.ValidString(content)
}

type Subdomain struct {
	ID           uuid.UUID `json:"id"`
	DomainID     uuid.UUID `json:"domain_id"`
	AccountID    uuid.UUID `json:"account_id"`
	Prefix       string    `json:"prefix"`
	DocumentRoot string    `json:"document_root"`
	Status       string    `json:"status"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}
