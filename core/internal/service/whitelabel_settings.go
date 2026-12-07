package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"strings"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

var (
	// ErrInvalidClientHostname means a whitelabel client hostname is not a
	// DNS hostname.
	ErrInvalidClientHostname = errors.New("whitelabel: client hostname is not a valid hostname")
	// ErrReservedClientHostname means a whitelabel client hostname is one
	// of the panel's own hostnames or a name under one.
	ErrReservedClientHostname = errors.New("whitelabel: client hostname belongs to the panel")
)

// WhitelabelSettingsService stores whitelabel settings and picks the
// settings a request hostname selects. A client hostname decides whose
// branding the panel shows to anyone who opens that name, so every write
// and every lookup goes through here.
type WhitelabelSettingsService struct {
	repo       *repo.WhitelabelRepo
	panelHosts []string
}

// NewWhitelabelSettingsService builds the service. panelHosts are the
// panel's own hostnames (config.Config.PanelHostnames).
func NewWhitelabelSettingsService(db *sql.DB, panelHosts []string) *WhitelabelSettingsService {
	return &WhitelabelSettingsService{repo: repo.NewWhitelabelRepo(db), panelHosts: panelHosts}
}

// Save stores in for in.UserID and returns the stored row. The client
// hostname is normalized first and refused with ErrInvalidClientHostname
// when it is not a hostname, ErrReservedClientHostname when it is one of
// the panel's own names, or repo.ErrWhitelabelHostnameTaken when another
// user's settings already claim it.
func (s *WhitelabelSettingsService) Save(ctx context.Context, in *models.WhitelabelSettings) (*models.WhitelabelSettings, error) {
	host, err := NormalizeClientHostname(in.ClientHostname)
	if err != nil {
		return nil, err
	}
	if host != "" && isPanelHostname(host, s.panelHosts) {
		return nil, ErrReservedClientHostname
	}
	in.ClientHostname = host
	if err := s.repo.Upsert(ctx, in); err != nil {
		return nil, err
	}
	saved, err := s.repo.GetByUserID(ctx, in.UserID)
	if err != nil {
		return nil, fmt.Errorf("reload whitelabel settings: %w", err)
	}
	return saved, nil
}

// ForHost returns the settings whose client hostname is the request host
// hostport (a Host header, port allowed), or nil. The panel's own
// hostnames never select stored settings, whatever a row says: rows
// written before hostnames were checked, or a panel hostname configured
// after a reseller claimed it, would otherwise brand the panel's own pages
// for every visitor.
func (s *WhitelabelSettingsService) ForHost(ctx context.Context, hostport string) (*models.WhitelabelSettings, error) {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if host == "" || isPanelHostname(host, s.panelHosts) {
		return nil, nil
	}
	return s.repo.FindByHostname(ctx, host)
}

// NormalizeClientHostname returns raw trimmed, lowercased, and without a
// trailing dot. Blank input means no client hostname and returns "".
// Anything else must be a DNS name of at least two labels, each 1-63
// letters, digits, or inner hyphens, 253 characters at most, with a
// top-level label that is not an IPv4 number: no scheme, port, path,
// wildcard, underscore, or IP address. Internationalized names are taken
// in their ASCII (xn--) form.
func NormalizeClientHostname(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	host := strings.TrimSuffix(strings.ToLower(trimmed), ".")
	if host == "" || len(host) > 253 {
		return "", ErrInvalidClientHostname
	}
	labels := strings.Split(host, ".")
	if len(labels) < 2 {
		return "", ErrInvalidClientHostname
	}
	for _, label := range labels {
		if !validHostnameLabel(label) {
			return "", ErrInvalidClientHostname
		}
	}
	// Browsers also interpret a hexadecimal final label as an IPv4
	// address, so those spellings cannot be used as DNS hostname claims.
	tld := labels[len(labels)-1]
	hex, isHex := strings.CutPrefix(tld, "0x")
	if strings.Trim(tld, "0123456789") == "" ||
		(isHex && strings.Trim(hex, "0123456789abcdef") == "") {
		return "", ErrInvalidClientHostname
	}
	return host, nil
}

func validHostnameLabel(label string) bool {
	if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
		return false
	}
	for _, c := range label {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
			return false
		}
	}
	return true
}

// isPanelHostname reports whether host equals or falls under one of the
// panel's hostnames. Both sides are lowercase without a trailing dot.
func isPanelHostname(host string, panelHosts []string) bool {
	for _, p := range panelHosts {
		if host == p || strings.HasSuffix(host, "."+p) {
			return true
		}
	}
	return false
}
