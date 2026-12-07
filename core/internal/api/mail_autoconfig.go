package api

import (
	"context"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/pidginhost/ph-panel/core/internal/mailclient"
	"github.com/pidginhost/ph-panel/core/internal/models"
)

const (
	autodiscoverResponseSchema = "http://schemas.microsoft.com/exchange/autodiscover/responseschema/2006"
	autodiscoverOutlookSchema  = "http://schemas.microsoft.com/exchange/autodiscover/outlook/responseschema/2006a"
)

var (
	errInvalidMailConfigEmail = errors.New("invalid email address")
	errMailConfigNotFound     = errors.New("mail domain not found")
	errMailConfigUnavailable  = errors.New("mail config unavailable")
)

type mailDomainLookup interface {
	FindByName(ctx context.Context, name string) (*models.Domain, error)
}

type MailConfigHandler struct {
	domains mailDomainLookup
}

func NewMailConfigHandler(domains mailDomainLookup) *MailConfigHandler {
	return &MailConfigHandler{domains: domains}
}

func (h *MailConfigHandler) HandleThunderbird(w http.ResponseWriter, r *http.Request) {
	cfg, err := h.resolve(r.Context(), r.URL.Query().Get("emailaddress"))
	if writeMailConfigError(w, err) {
		return
	}

	writeXML(w, http.StatusOK, thunderbirdClientConfig{
		Version: "1.1",
		EmailProvider: thunderbirdEmailProvider{
			ID:               cfg.domain,
			Domains:          []string{cfg.domain},
			DisplayName:      cfg.domain + " Mail",
			DisplayShortName: cfg.domain,
			IncomingServer:   thunderbirdServerFor(cfg.settings.Incoming),
			OutgoingServer:   thunderbirdServerFor(cfg.settings.Outgoing),
		},
	})
}

func (h *MailConfigHandler) HandleAutodiscover(w http.ResponseWriter, r *http.Request) {
	email, err := autodiscoverEmailAddress(r)
	if err != nil {
		writeMailConfigError(w, err)
		return
	}
	cfg, err := h.resolve(r.Context(), email)
	if writeMailConfigError(w, err) {
		return
	}

	writeXML(w, http.StatusOK, autodiscoverResponse{
		XMLNS: autodiscoverResponseSchema,
		Response: autodiscoverOutlookResponse{
			XMLNS: autodiscoverOutlookSchema,
			Account: autodiscoverAccount{
				AccountType: "email",
				Action:      "settings",
				Protocols: []autodiscoverProtocol{
					autodiscoverProtocolFor(cfg.settings.Incoming, cfg.email),
					autodiscoverProtocolFor(cfg.settings.Outgoing, cfg.email),
				},
			},
		},
	})
}

type mailClientConfig struct {
	email    string
	domain   string
	settings mailclient.Settings
}

func thunderbirdServerFor(s mailclient.Server) thunderbirdServer {
	socket := "SSL"
	if s.Security == mailclient.SecuritySTARTTLS {
		socket = "STARTTLS"
	}
	return thunderbirdServer{
		Type:           s.Protocol,
		Hostname:       s.Host,
		Port:           s.Port,
		SocketType:     socket,
		Authentication: "password-cleartext",
		Username:       "%EMAILADDRESS%",
	}
}

// autodiscoverProtocolFor maps a server to Outlook's schema, where implicit
// TLS is SSL=on and STARTTLS is Encryption=TLS.
func autodiscoverProtocolFor(s mailclient.Server, email string) autodiscoverProtocol {
	p := autodiscoverProtocol{
		Type:         strings.ToUpper(s.Protocol),
		Server:       s.Host,
		Port:         s.Port,
		LoginName:    email,
		AuthRequired: "on",
	}
	if s.Security == mailclient.SecuritySTARTTLS {
		p.Encryption = "TLS"
	} else {
		p.SSL = "on"
	}
	return p
}

func (h *MailConfigHandler) resolve(ctx context.Context, rawEmail string) (*mailClientConfig, error) {
	if h.domains == nil {
		return nil, errMailConfigUnavailable
	}
	email, domain, err := parseMailConfigEmail(rawEmail)
	if err != nil {
		return nil, err
	}
	d, err := h.domains.FindByName(ctx, domain)
	if err != nil {
		return nil, err
	}
	if d == nil || d.Status != models.DomainStatusActive {
		return nil, errMailConfigNotFound
	}
	if d.MailRouting == models.DomainMailRoutingRemote {
		return nil, errMailConfigNotFound
	}
	return &mailClientConfig{
		email:    email,
		domain:   domain,
		settings: mailclient.ForDomain(domain),
	}, nil
}

func parseMailConfigEmail(raw string) (email, domain string, err error) {
	email = strings.TrimSpace(raw)
	local, host, ok := strings.Cut(email, "@")
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if !ok ||
		local == "" ||
		host == "" ||
		strings.Contains(local, "@") ||
		strings.Contains(host, "@") ||
		strings.ContainsAny(local, " \t\r\n") ||
		strings.ContainsAny(host, " \t\r\n/\\") ||
		!strings.Contains(host, ".") {
		return "", "", errInvalidMailConfigEmail
	}
	return email, host, nil
}

func autodiscoverEmailAddress(r *http.Request) (string, error) {
	q := r.URL.Query()
	for _, key := range []string{"email", "emailaddress"} {
		if email := strings.TrimSpace(q.Get(key)); email != "" {
			return email, nil
		}
	}

	var req autodiscoverRequest
	if err := xml.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		return "", errInvalidMailConfigEmail
	}
	email := strings.TrimSpace(req.Request.EmailAddress)
	if email == "" {
		return "", errInvalidMailConfigEmail
	}
	return email, nil
}

func writeMailConfigError(w http.ResponseWriter, err error) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, errInvalidMailConfigEmail):
		http.Error(w, "invalid email address", http.StatusBadRequest)
	case errors.Is(err, errMailConfigNotFound):
		http.NotFound(w, nil)
	case errors.Is(err, errMailConfigUnavailable):
		http.Error(w, "mail config unavailable", http.StatusServiceUnavailable)
	default:
		http.Error(w, "mail config lookup failed", http.StatusInternalServerError)
	}
	return true
}

func writeXML(w http.ResponseWriter, status int, payload interface{}) {
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(xml.Header))
	enc := xml.NewEncoder(w)
	enc.Indent("", "  ")
	_ = enc.Encode(payload)
}

type thunderbirdClientConfig struct {
	XMLName       xml.Name                 `xml:"clientConfig"`
	Version       string                   `xml:"version,attr"`
	EmailProvider thunderbirdEmailProvider `xml:"emailProvider"`
}

type thunderbirdEmailProvider struct {
	ID               string            `xml:"id,attr"`
	Domains          []string          `xml:"domain"`
	DisplayName      string            `xml:"displayName"`
	DisplayShortName string            `xml:"displayShortName"`
	IncomingServer   thunderbirdServer `xml:"incomingServer"`
	OutgoingServer   thunderbirdServer `xml:"outgoingServer"`
}

type thunderbirdServer struct {
	Type           string `xml:"type,attr"`
	Hostname       string `xml:"hostname"`
	Port           int    `xml:"port"`
	SocketType     string `xml:"socketType"`
	Authentication string `xml:"authentication"`
	Username       string `xml:"username"`
}

type autodiscoverRequest struct {
	Request struct {
		EmailAddress string `xml:"EMailAddress"`
	} `xml:"Request"`
}

type autodiscoverResponse struct {
	XMLName  xml.Name                    `xml:"Autodiscover"`
	XMLNS    string                      `xml:"xmlns,attr"`
	Response autodiscoverOutlookResponse `xml:"Response"`
}

type autodiscoverOutlookResponse struct {
	XMLNS   string              `xml:"xmlns,attr"`
	Account autodiscoverAccount `xml:"Account"`
}

type autodiscoverAccount struct {
	AccountType string                 `xml:"AccountType"`
	Action      string                 `xml:"Action"`
	Protocols   []autodiscoverProtocol `xml:"Protocol"`
}

type autodiscoverProtocol struct {
	Type         string `xml:"Type"`
	Server       string `xml:"Server"`
	Port         int    `xml:"Port"`
	LoginName    string `xml:"LoginName"`
	SSL          string `xml:"SSL,omitempty"`
	Encryption   string `xml:"Encryption,omitempty"`
	AuthRequired string `xml:"AuthRequired"`
}
