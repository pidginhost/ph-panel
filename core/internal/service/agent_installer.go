// Package-level helper for the panel-hosted agent install script.
// The script is templated at request time so the panel can stamp
// in the bootstrap token, CA fingerprint, panel URL, and download
// URL specific to a single new node — without exposing any of
// those parameters as flags the operator types by hand.

package service

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"text/template"

	"github.com/pidginhost/ph-panel/core/internal/config"
	"github.com/pidginhost/ph-panel/core/internal/models"
)

// Grammars for the values the install script carries. The script runs as
// root, so every value is checked against one of these and then rendered as
// a single-quoted shell word (shellQuote). Neither layer alone is trusted.
var (
	// sha256HexRE matches a lowercase hex SHA-256 digest.
	sha256HexRE = regexp.MustCompile("^[a-f0-9]{64}$")
	// installerSecretRE matches bootstrap tokens and CSM secrets: 32
	// random bytes the panel issues as lowercase hex.
	installerSecretRE = regexp.MustCompile("^[a-f0-9]{64}$")
	// caFingerprintRE matches ca.CertFingerprint output.
	caFingerprintRE = regexp.MustCompile("^sha256:[a-f0-9]{64}$")
	// installerURLRE is the RFC 3986 character set minus quote, dollar,
	// backslash and backtick, which no panel URL needs.
	installerURLRE = regexp.MustCompile(`^[A-Za-z0-9._~:/?#\[\]@!&()*+,;=%-]+$`)
	// netip accepts arbitrary zone text, including YAML string delimiters.
	installerZoneRE = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
)

// shellQuote renders v as one single-quoted shell word. Nothing inside
// single quotes is special to the shell, and an embedded quote is closed,
// escaped and reopened, so no value can become shell syntax. The template
// prints every value through it as "sh".
func shellQuote(v any) string {
	return "'" + strings.ReplaceAll(fmt.Sprint(v), "'", `'\''`) + "'"
}

// FileSHA256 returns the lowercase hex SHA-256 of the file at path. The panel
// uses it to stamp the served agent binary's checksum into the install script
// so a corrupt or unexpected download is rejected before install.
func FileSHA256(path string) (string, error) {
	f, err := os.Open(path) // #nosec G304 -- operator-configured agent binary path.
	if err != nil {
		return "", fmt.Errorf("agent installer: open %q: %w", path, err)
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", fmt.Errorf("agent installer: hash %q: %w", path, err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// AgentInstallerInputs feed the install-script template. PanelURL, the three
// binary checksums, BootstrapToken, and CAFingerprint are required.
type AgentInstallerInputs struct {
	// PanelURL is the panel's externally-reachable base URL —
	// the agent talks to the panel for control/heartbeat after
	// bootstrap completes. Example: "https://panel.example.com".
	PanelURL string

	// PanelGRPCAddr is the host:port the agent's outbound gRPC
	// dials. Used by the agent's bootstrap config when set;
	// optional otherwise.
	PanelGRPCAddr string

	// BinaryURL is the absolute URL the install script curl's
	// to fetch the agent binary. Empty falls back to the agent
	// download path under PanelURL.
	BinaryURL string

	// BinarySHA256 is the lowercase hex SHA-256 of the agent binary the
	// script downloads. Required: the script verifies the downloaded
	// binary against it and aborts on mismatch. The panel computes it from
	// the served binary via FileSHA256. Authenticity remains rooted in the
	// panel connection because the script and digest share that channel.
	BinarySHA256 string

	// ToolBinaryURL/ToolBinarySHA256 and CgexecBinaryURL/CgexecBinarySHA256
	// describe phpanel-agent-tool and phpanel-cgexec, which the agent
	// package ships beside the agent binary. The agent's tenant cron lines
	// call phpanel-cgexec in its own directory, so a node without it runs
	// no cron at all. Same rules as BinaryURL/BinarySHA256: empty URLs fall
	// back to the matching download path under PanelURL and the checksums
	// are required.
	ToolBinaryURL      string
	ToolBinarySHA256   string
	CgexecBinaryURL    string
	CgexecBinarySHA256 string

	// BootstrapToken is the one-shot plaintext token that
	// authorises the agent's first BootstrapService call.
	// MUST come from TokenService.Issue.
	BootstrapToken string

	// CAFingerprint is the SHA-256 hex of the panel CA cert.
	// The agent pins the CA by fingerprint during the
	// bootstrap dance.
	CAFingerprint string

	// Hostname is the FQDN the new node will use; written into
	// the systemd unit and used for log identification.
	Hostname string

	// ListenPort is the agent's gRPC port (default 9090). Made
	// configurable so an operator running multiple agents on
	// one VM (rare, but possible in dev) doesn't conflict.
	ListenPort int

	// ACMEEmail is the fleet ACME registration email (system setting
	// ssl.acme.email). The agent builds its ACME client only at start, so
	// the fleet push that follows bootstrap cannot enable ACME on a new
	// node; agent.yaml carries it from first boot. Empty leaves ACME off.
	ACMEEmail string

	// CSM, when non-nil, enables the CSM security provisioner in the
	// generated agent.yaml and renders the panel-owned integration
	// secrets the agent will write into /etc/csm/conf.d.
	CSM *AgentInstallerCSMConfig

	// NodeType is the node's models.NodeType*. "dns_only" renders an agent
	// that runs only DNS (and CSM): no tenants, runtimes, dav or ssl
	// sections, and every non-DNS provisioner off. "" means hosting.
	NodeType string

	// DNS runs Knot on a static node, whose agent leaves DNS off unless
	// agent.yaml names it. Other node types ignore it.
	DNS bool
}

type AgentInstallerCSMConfig struct {
	PanelBaseURL string
	WebhookURL   string
	VerdictURL   string
	AlertEmail   string
	AlertFrom    string
	AutoResponse bool
	// InfraIPs are IP addresses or CIDRs CSM never blocks, rendered into
	// csm_config.infra_ips. The agent blocks only once this lists an admin
	// address, because CSM blocks SSH logins from everywhere else.
	InfraIPs    []string
	WebhookHMAC string
	VerdictHMAC string
}

// InfraIPsYAML renders canonical addresses as quoted YAML flow-sequence items.
// The agent must compare IPv4-mapped entries with its own IPv4 panel addresses
// before deciding whether the operator supplied a separate address.
func (c *AgentInstallerCSMConfig) InfraIPsYAML() (string, error) {
	quoted := make([]string, len(c.InfraIPs))
	for i, v := range c.InfraIPs {
		prefix, err := config.ParseCSMInfraIP(v)
		if err != nil {
			return "", err
		}
		if strings.Contains(v, "/") {
			v = prefix.String()
		} else {
			v = prefix.Addr().String()
		}
		quoted[i] = `"` + v + `"`
	}
	return strings.Join(quoted, ", "), nil
}

// RenderAgentInstaller produces a self-contained shell script the
// install command on a fresh VM can `curl | bash` to bootstrap a
// new agent. The script is conservative: it refuses to overwrite
// an existing /etc/phpanel/agent.yaml, exits non-zero on any step
// failure, and prints distinct messages for distinct failure
// modes so an operator dropped at the SSH prompt can pinpoint
// where the install went sideways.
func RenderAgentInstaller(in AgentInstallerInputs) ([]byte, error) {
	if in.PanelURL == "" {
		return nil, fmt.Errorf("agent installer: panel_url is required")
	}
	if in.BootstrapToken == "" {
		return nil, fmt.Errorf("agent installer: bootstrap_token is required")
	}
	if in.CAFingerprint == "" {
		return nil, fmt.Errorf("agent installer: ca_fingerprint is required")
	}
	if !installerSecretRE.MatchString(in.BootstrapToken) {
		return nil, fmt.Errorf("agent installer: bootstrap_token must be 64-char lowercase hex")
	}
	if !caFingerprintRE.MatchString(in.CAFingerprint) {
		return nil, fmt.Errorf("agent installer: ca_fingerprint must be sha256:<64-char lowercase hex>")
	}
	if in.Hostname != "" && !validInstallerHostname(in.Hostname) {
		return nil, fmt.Errorf("agent installer: hostname %q is not an RFC 1123 host name", in.Hostname)
	}
	if in.PanelGRPCAddr != "" && !validInstallerHostPort(in.PanelGRPCAddr) {
		return nil, fmt.Errorf("agent installer: panel_grpc_addr %q must be host:port", in.PanelGRPCAddr)
	}
	for _, sum := range []struct{ field, value string }{
		{"binary_sha256", in.BinarySHA256},
		{"tool_binary_sha256", in.ToolBinarySHA256},
		{"cgexec_binary_sha256", in.CgexecBinarySHA256},
	} {
		if !sha256HexRE.MatchString(sum.value) {
			return nil, fmt.Errorf("agent installer: %s must be a 64-char lowercase hex sha-256", sum.field)
		}
	}
	switch in.NodeType {
	case "", models.NodeTypeHosting, models.NodeTypeDNSOnly, models.NodeTypeStatic:
	default:
		return nil, fmt.Errorf("agent installer: unknown node_type %q", in.NodeType)
	}
	if in.ListenPort == 0 {
		in.ListenPort = defaultAgentGRPCPort
	}
	if in.ListenPort < 1 || in.ListenPort > 65535 {
		return nil, fmt.Errorf("agent installer: listen_port %d is out of range", in.ListenPort)
	}
	base := strings.TrimRight(in.PanelURL, "/")
	if in.BinaryURL == "" {
		in.BinaryURL = base + "/api/downloads/agent/linux-amd64"
	}
	if in.ToolBinaryURL == "" {
		in.ToolBinaryURL = base + "/api/downloads/agent-tool/linux-amd64"
	}
	if in.CgexecBinaryURL == "" {
		in.CgexecBinaryURL = base + "/api/downloads/cgexec/linux-amd64"
	}
	if err := validateInstallerCSM(in.CSM); err != nil {
		return nil, err
	}
	// The email is written into a root shell heredoc and a YAML string, so
	// only the plain dot-atom form the mail stack accepts is rendered.
	if in.ACMEEmail != "" {
		if _, _, ok := models.ParseEmailAddress(in.ACMEEmail); !ok {
			return nil, fmt.Errorf("agent installer: acme_email %q is not a plain email address", in.ACMEEmail)
		}
	}
	// Pre-validate URLs so a misconfigured PanelURL doesn't ship
	// to the operator as a runtime curl error.
	for _, candidate := range []struct{ field, value string }{
		{"panel_url", in.PanelURL},
		{"binary_url", in.BinaryURL},
		{"tool_binary_url", in.ToolBinaryURL},
		{"cgexec_binary_url", in.CgexecBinaryURL},
	} {
		if err := validateAbsoluteInstallerURL(candidate.field, candidate.value); err != nil {
			return nil, err
		}
	}

	tmpl, err := template.New("install").Funcs(template.FuncMap{"sh": shellQuote}).Parse(installScript)
	if err != nil {
		return nil, fmt.Errorf("agent installer: parse template: %w", err)
	}
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, in); err != nil {
		return nil, fmt.Errorf("agent installer: render: %w", err)
	}
	return buf.Bytes(), nil
}

func validateInstallerCSM(csm *AgentInstallerCSMConfig) error {
	if csm == nil {
		return nil
	}
	if csm.PanelBaseURL == "" {
		return fmt.Errorf("agent installer: csm panel_base_url is required")
	}
	for _, candidate := range []struct{ field, value string }{
		{"panel_base_url", csm.PanelBaseURL},
		{"webhook_url", csm.WebhookURL},
		{"verdict_url", csm.VerdictURL},
	} {
		if err := validateAbsoluteInstallerURL("csm "+candidate.field, candidate.value); err != nil {
			return err
		}
	}
	if csm.WebhookHMAC == "" || csm.VerdictHMAC == "" {
		return fmt.Errorf("agent installer: all csm secrets are required")
	}
	for _, secret := range []struct{ field, value string }{
		{"webhook_hmac", csm.WebhookHMAC},
		{"verdict_hmac", csm.VerdictHMAC},
	} {
		if !installerSecretRE.MatchString(secret.value) {
			return fmt.Errorf("agent installer: csm %s must be 64-char lowercase hex", secret.field)
		}
	}
	for _, entry := range csm.InfraIPs {
		if _, err := config.ParseCSMInfraIP(entry); err != nil {
			return fmt.Errorf("agent installer: csm infra_ips: %w", err)
		}
	}
	for _, email := range []struct{ field, value string }{
		{"alert_email", csm.AlertEmail},
		{"alert_from", csm.AlertFrom},
	} {
		if email.value == "" {
			continue
		}
		if _, _, ok := models.ParseEmailAddress(email.value); !ok {
			return fmt.Errorf("agent installer: csm %s %q is not a plain email address", email.field, email.value)
		}
	}
	return nil
}

// validateAbsoluteInstallerURL accepts an absolute http(s) URL with a host,
// no user info, and only installerURLRE characters. Nothing is trimmed:
// the value is rendered exactly as checked.
func validateAbsoluteInstallerURL(field, raw string) error {
	if raw == "" {
		return fmt.Errorf("agent installer: %s is required", field)
	}
	if !installerURLRE.MatchString(raw) {
		return fmt.Errorf("agent installer: %s %q has characters a URL here may not use", field, raw)
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("agent installer: parse %s %q: %w", field, raw, err)
	}
	if (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil {
		return fmt.Errorf("agent installer: %s must be an absolute http(s) URL without user info, got %q", field, raw)
	}
	return nil
}

// validInstallerHostname reports whether h is an RFC 1123 host name: at most
// 253 characters of dot-separated labels made of letters, digits and inner
// hyphens. Case is preserved; the label rule is the whitelabel one.
func validInstallerHostname(h string) bool {
	if h == "" || len(h) > 253 {
		return false
	}
	for _, label := range strings.Split(strings.ToLower(h), ".") {
		if !validHostnameLabel(label) {
			return false
		}
	}
	return true
}

// validInstallerHostPort reports whether addr is host:port with an RFC 1123
// host name or IP address and a port in 1-65535.
func validInstallerHostPort(addr string) bool {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
		return false
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		return ip.Zone() == "" || installerZoneRE.MatchString(ip.Zone())
	}
	return validInstallerHostname(host)
}

// installScript is the bash payload. Lives in source rather than
// an embedded file so the panel binary stays self-contained —
// build-time `go embed` would be tidier but adds a build step the
// rest of the service package doesn't have. The script is small
// enough to keep inline.
//
// Style notes:
//   - `set -euo pipefail` for fail-loud-fail-fast.
//   - Every step has an `echo "[install] …"` that operators see
//     in cloud-init's console log so a half-finished install is
//     diagnosable from the provider's serial output alone.
//   - `mktemp -d` for download staging so a partial download
//     doesn't leave a half-binary at the final path.
//   - Refuses to clobber an existing agent.yaml; recovery is
//     manual (operators run the destroy + retry path).
const installScript = `#!/usr/bin/env bash
set -euo pipefail

# Every value below is a single-quoted word, and the heredocs further down
# only expand these variables, whose values bash never re-expands.
PANEL_URL={{ sh .PanelURL }}
{{ if .PanelGRPCAddr }}PANEL_GRPC_ADDR={{ sh .PanelGRPCAddr }}
{{ end }}BINARY_URL={{ sh .BinaryURL }}
BINARY_SHA256={{ sh .BinarySHA256 }}
TOOL_BINARY_URL={{ sh .ToolBinaryURL }}
TOOL_BINARY_SHA256={{ sh .ToolBinarySHA256 }}
CGEXEC_BINARY_URL={{ sh .CgexecBinaryURL }}
CGEXEC_BINARY_SHA256={{ sh .CgexecBinarySHA256 }}
BOOTSTRAP_TOKEN={{ sh .BootstrapToken }}
CA_FINGERPRINT={{ sh .CAFingerprint }}
HOSTNAME={{ sh .Hostname }}
LISTEN_PORT={{ sh .ListenPort }}
{{ if .ACMEEmail }}ACME_EMAIL={{ sh .ACMEEmail }}
{{ end }}{{ if .CSM }}CSM_PANEL_BASE_URL={{ sh .CSM.PanelBaseURL }}
CSM_ALERT_EMAIL={{ sh .CSM.AlertEmail }}
CSM_ALERT_FROM={{ sh .CSM.AlertFrom }}
CSM_AUTO_RESPONSE={{ sh .CSM.AutoResponse }}
CSM_INFRA_IPS={{ sh .CSM.InfraIPsYAML }}
CSM_WEBHOOK_URL={{ sh .CSM.WebhookURL }}
CSM_VERDICT_URL={{ sh .CSM.VerdictURL }}
CSM_WEBHOOK_HMAC={{ sh .CSM.WebhookHMAC }}
CSM_VERDICT_HMAC={{ sh .CSM.VerdictHMAC }}
{{ end }}
CONFIG_PATH="/etc/phpanel/agent.yaml"
# The agent finds phpanel-cgexec in the directory of its own binary, so
# all three binaries share one directory, as the agent package installs them.
BIN_PATH="/var/lib/phpanel/bin/phpanel-agent"
TOOL_PATH="/var/lib/phpanel/bin/phpanel-agent-tool"
CGEXEC_PATH="/var/lib/phpanel/bin/phpanel-cgexec"
USR_BIN_DIR="/usr/bin"

require_root() {
  if [ "$(id -u)" != "0" ]; then
    echo "[install] must run as root" >&2; exit 1
  fi
}

# Every package step is apt. Refuse other distros before set_hostname
# changes the host.
require_apt() {
  if ! command -v apt-get >/dev/null 2>&1; then
    echo "[install] this installer supports Debian-family hosts only (Ubuntu 26.04, Ubuntu 24.04, Debian 13): apt-get not found" >&2; exit 1
  fi
}

ensure_packages() {
  echo "[install] installing prerequisite packages"
  export DEBIAN_FRONTEND=noninteractive
  apt-get update -qq
  apt-get install -y -qq curl ca-certificates >/dev/null
}

set_hostname() {
  if [ -n "${HOSTNAME}" ] && [ "${HOSTNAME}" != "$(hostname -f 2>/dev/null)" ]; then
    echo "[install] setting hostname to ${HOSTNAME}"
    hostnamectl set-hostname "${HOSTNAME}" 2>/dev/null || hostname "${HOSTNAME}"
    # /etc/hosts must list the hostname against the same IP the
    # agent's external clients see, otherwise local resolves race
    # public DNS and Knot/postfix get confused. Word-boundary
    # grep so a substring of an unrelated entry doesn't fool us
    # ("foo.example.com" should not match an existing
    # "bar.foo.example.com" line).
    if ! grep -qE "(^|[[:space:]])${HOSTNAME}([[:space:]]|$)" /etc/hosts; then
      echo "127.0.1.1 ${HOSTNAME}" >> /etc/hosts
    fi
  fi
}

write_config() {
  # The kernel hostname is used by DAV even when the panel did not supply
  # one. Validate it before opening the config: shell quoting does not
  # prevent quotes or newlines from becoming YAML syntax.
  local host_name hostname_pattern
  host_name="$(hostname)"
  hostname_pattern='^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?)*$'
  if [ "${#host_name}" -gt 253 ] || [[ ! "$host_name" =~ $hostname_pattern ]]; then
    echo "[install] invalid host name; refusing to write agent config" >&2
    exit 1
  fi
  # The node's host certificate and webmail drafts use this name; a short
  # name leaves the node without either.
  if [[ "$host_name" != *.* ]]; then
    echo "[install] host name ${host_name} is not fully qualified; set the node's FQDN (hostnamectl set-hostname, or the node's hostname in the panel) and rerun" >&2
    exit 1
  fi
  # Idempotent: re-running with a fresh token (panel "Retry"
  # path) replaces the prior agent.yaml + restarts the service.
  # We intentionally don't preserve the old token because the
  # panel just invalidated it; keeping it around would waste an
  # operator round-trip on the next bootstrap dial.
  install -d -m 0700 -o root -g root /etc/phpanel
  cat > "$CONFIG_PATH" <<EOF
# Generated by phpanel install script for ${HOSTNAME}
# The hostname is pinned at install time so the agent's mTLS
# CSR carries the right SAN; the panel's bootstrap dialer hits
# the IP but the cert chains the hostname for post-bootstrap
# verification.
bootstrap:
  token: "${BOOTSTRAP_TOKEN}"
  core_ca_fingerprint: "${CA_FINGERPRINT}"

certs_dir: "/etc/phpanel/certs"

server:
  listen: ":${LISTEN_PORT}"

state:
  path: "/var/lib/phpanel/agent.state"

observability:
  log_level: "info"
  log_format: "json"

{{ if eq .NodeType "static" }}profile: "static"
{{ end }}provisioners:
{{ if eq .NodeType "dns_only" }}  # DNS only. The agent turns web and mail on when their keys are absent.
  system: "none"
  web: ""
  dns: "knot"
  mail: { smtp: "", imap: "", spam: "" }
{{ else if eq .NodeType "static" }}  web: "nginx"
{{ if .DNS }}  dns: "knot"
{{ end }}{{ else }}  web: "nginx"
  dns: "knot"
  db: ["mariadb", "postgresql"]
  mail: { smtp: "postfix", imap: "dovecot", spam: "rspamd" }
{{ end }}{{ if .CSM }}  security:
    csm: "csm"
    csm_config:
      panel_base_url: "${CSM_PANEL_BASE_URL}"
      alert_email: "${CSM_ALERT_EMAIL}"
      alert_from: "${CSM_ALERT_FROM}"
      auto_response: ${CSM_AUTO_RESPONSE}
      infra_ips: [${CSM_INFRA_IPS}]
      webhook_url: "${CSM_WEBHOOK_URL}"
      verdict_url: "${CSM_VERDICT_URL}"
      webhook_hmac: "${CSM_WEBHOOK_HMAC}"
      verdict_hmac: "${CSM_VERDICT_HMAC}"
{{ end }}

{{ if .PanelGRPCAddr }}control:
  enabled: true
  panel_endpoint: "${PANEL_GRPC_ADDR}"
{{ end }}{{ if ne .NodeType "dns_only" }}
tenants:
  home_base: "/home"
{{ if ne .NodeType "static" }}  socket_dir: "/run/phpanel"

# Fail closed: never run tenant runtimes outside the nsjail sandbox. Host
# bootstrap installs nsjail on every supported distro.
runtimes:
  require_nsjail: true

# Webmail calendars, contacts, drafts and attachments live on the agent
# DAV listener (:8843, managed host certificate). Drafts dial Dovecot on
# localhost, which presents the host certificate issued for this host name.
dav:
  enabled: true
  draft:
    enabled: true
    imap_tls_server_name: "${host_name}"
{{ end }}{{ if .ACMEEmail }}
# Fleet ACME email from the panel, so ACME runs from first boot.
ssl:
  acme:
    email: "${ACME_EMAIL}"
{{ end }}{{ end }}
EOF
  chmod 0600 "$CONFIG_PATH"
}

download_binary() {
  # Every binary the agent package ships. All three are verified before
  # any is installed, so a bad download never leaves a mixed set behind.
  echo "[install] downloading agent binaries from ${BINARY_URL}, ${TOOL_BINARY_URL}, ${CGEXEC_BINARY_URL}"
{{ if eq .NodeType "static" }}  # Match the package. Workers drop privileges before exec and nginx
  # serves HTTP-01 challenges under the same parent. Keep state private.
  local runtime=/var/lib/phpanel unsafe private
  if [ -L "$runtime" ]; then
    echo "[install] FATAL: refusing a symlink at $runtime" >&2
    exit 1
  fi
  if [ -d "$runtime" ]; then
    unsafe="$(find "$runtime" -maxdepth 1 \( ! -user "$(id -u)" -o -type l -o -perm -0020 -o -perm -0002 \) -print)"
    private="$(find "$runtime" -mindepth 1 -maxdepth 1 ! \( -type d \( -name bin -o -name static-acme \) \) ! -perm 0600 ! -perm 0700 -print)"
    if [ -n "$unsafe$private" ]; then
      echo "[install] FATAL: check private files and ownership in $runtime before enabling traversal" >&2
      exit 1
    fi
  fi
  install -d -m 0711 -o root -g root "$runtime"
{{ end }}  install -d -m 0755 -o root -g root /var/lib/phpanel/bin
  STAGE="$(mktemp -d)"
  trap 'rm -rf "$STAGE"' EXIT
  curl -fsSL -o "${STAGE}/agent" "${BINARY_URL}"
  echo "${BINARY_SHA256}  ${STAGE}/agent" | sha256sum -c - >/dev/null 2>&1 \
    || { echo "[install] FATAL: agent binary checksum mismatch; refusing to install" >&2; exit 1; }
  curl -fsSL -o "${STAGE}/agent-tool" "${TOOL_BINARY_URL}"
  echo "${TOOL_BINARY_SHA256}  ${STAGE}/agent-tool" | sha256sum -c - >/dev/null 2>&1 \
    || { echo "[install] FATAL: agent-tool binary checksum mismatch; refusing to install" >&2; exit 1; }
  curl -fsSL -o "${STAGE}/cgexec" "${CGEXEC_BINARY_URL}"
  echo "${CGEXEC_BINARY_SHA256}  ${STAGE}/cgexec" | sha256sum -c - >/dev/null 2>&1 \
    || { echo "[install] FATAL: cgexec binary checksum mismatch; refusing to install" >&2; exit 1; }
  # Keep the agent being replaced: the rollback unit restores it when the
  # new one keeps failing. Same rule as the agent package's install hook.
  if [ -f "${BIN_PATH}" ] && ! cmp -s "${BIN_PATH}" "${STAGE}/agent"; then
    cp -p "${BIN_PATH}" "${BIN_PATH}.prev"
  fi
  install -m 0755 "${STAGE}/agent" "${BIN_PATH}"
  install -m 0755 "${STAGE}/agent-tool" "${TOOL_PATH}"
  install -m 0755 "${STAGE}/cgexec" "${CGEXEC_PATH}"
  ln -sf "${BIN_PATH}" "${USR_BIN_DIR}/phpanel-agent"
  ln -sf "${TOOL_PATH}" "${USR_BIN_DIR}/phpanel-agent-tool"
  ln -sf "${CGEXEC_PATH}" "${USR_BIN_DIR}/phpanel-cgexec"
}

write_systemd_unit() {
  # Match the package restart policy, but consume the rollback copy so
  # a broken previous version cannot reset the start limit indefinitely.
  cat > /etc/systemd/system/phpanel-agent.service <<UNIT
[Unit]
Description=PHPanel Server Agent
After=network-online.target
Wants=network-online.target
OnFailure=phpanel-agent-rollback.service
StartLimitBurst=3
StartLimitIntervalSec=60

[Service]
Type=simple
ExecStart=${BIN_PATH} --config ${CONFIG_PATH}
Restart=on-failure
RestartSec=5
LimitNOFILE=65536
WorkingDirectory=/var/lib/phpanel

[Install]
WantedBy=multi-user.target
UNIT
  cat > /etc/systemd/system/phpanel-agent-rollback.service <<'UNIT'
[Unit]
Description=PHPanel Agent Rollback (triggered on failure)
After=phpanel-agent.service

[Service]
Type=oneshot
ExecStart=/bin/sh -c '\
  if [ -f /var/lib/phpanel/bin/phpanel-agent.prev ]; then \
    if ! /var/lib/phpanel/bin/phpanel-agent-tool check-rollback --binary /var/lib/phpanel/bin/phpanel-agent.prev; then \
      echo "Rollback refused: check the node profile and DNS cluster state before restoring an older agent"; \
      exit 1; \
    fi; \
    mv -f /var/lib/phpanel/bin/phpanel-agent.prev /var/lib/phpanel/bin/phpanel-agent && \
    echo "Rolled back to previous agent version" && \
    systemctl reset-failed phpanel-agent.service && \
    systemctl --no-block start phpanel-agent.service; \
  else \
    echo "No previous binary available for rollback"; \
  fi'
UNIT
}

start_service() {
  systemctl daemon-reload
  systemctl enable phpanel-agent.service
  # A prior failed install may still be inside systemd's start-limit window.
  systemctl reset-failed phpanel-agent.service
  # restart (not start) — covers the "operator re-ran the
  # install command after a Retry" path where the daemon is
  # already running with the prior token. start would no-op
  # and we'd never pick up the new agent.yaml.
  systemctl restart phpanel-agent.service
}

# The installed binary reports its own version; the panel's build version
# says nothing about the agent it served.
report_install() {
  local version
  version="$("${BIN_PATH}" version 2>/dev/null | head -n 1)" || version=""
  echo "[install] agent installed; version=${version:-unknown}; hostname=${HOSTNAME}"
  echo "[install] panel will complete bootstrap when it dials this host on :${LISTEN_PORT}"
}

require_root
require_apt
set_hostname
ensure_packages
write_config
download_binary
write_systemd_unit
start_service
report_install
`
