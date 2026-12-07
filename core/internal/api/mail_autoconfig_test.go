package api

import (
	"context"
	"encoding/xml"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pidginhost/ph-panel/core/internal/mailclient"
	"github.com/pidginhost/ph-panel/core/internal/models"
)

type fakeMailDomainLookup struct {
	domains map[string]*models.Domain
	err     error
}

func (f fakeMailDomainLookup) FindByName(_ context.Context, name string) (*models.Domain, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.domains[name], nil
}

func TestMailAutoconfigReturnsThunderbirdConfigForActiveDomain(t *testing.T) {
	handler := NewMailConfigHandler(fakeMailDomainLookup{
		domains: map[string]*models.Domain{
			"example.com": {Name: "example.com", Status: models.DomainStatusActive},
		},
	})

	req := httptest.NewRequest(http.MethodGet, "/mail/config-v1.1.xml?emailaddress=User@Example.COM", nil)
	rec := httptest.NewRecorder()
	handler.HandleThunderbird(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != "application/xml; charset=utf-8" {
		t.Fatalf("expected XML content type, got %q", got)
	}
	body := rec.Body.String()
	for _, want := range []string{
		`<emailProvider id="example.com">`,
		`<domain>example.com</domain>`,
		`<hostname>mail.example.com</hostname>`,
		`<port>993</port>`,
		`<socketType>SSL</socketType>`,
		`<port>587</port>`,
		`<socketType>STARTTLS</socketType>`,
		`<username>%EMAILADDRESS%</username>`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("expected response to contain %q, got:\n%s", want, body)
		}
	}
}

func TestMailAutoconfigRejectsUnknownOrInactiveDomains(t *testing.T) {
	handler := NewMailConfigHandler(fakeMailDomainLookup{
		domains: map[string]*models.Domain{
			"active.example":    {Name: "active.example", Status: models.DomainStatusActive},
			"suspended.example": {Name: "suspended.example", Status: models.DomainStatusSuspended},
			"deleted.example":   {Name: "deleted.example", Status: models.DomainStatusDeleted},
		},
	})

	for _, email := range []string{"missing.example", "suspended.example", "deleted.example"} {
		req := httptest.NewRequest(http.MethodGet, "/mail/config-v1.1.xml?emailaddress=user@"+email, nil)
		rec := httptest.NewRecorder()
		handler.HandleThunderbird(rec, req)

		if rec.Code != http.StatusNotFound {
			t.Fatalf("expected 404 for %s, got %d", email, rec.Code)
		}
	}
}

func TestMailAutoconfigRejectsRemoteRoutedDomain(t *testing.T) {
	handler := NewMailConfigHandler(fakeMailDomainLookup{
		domains: map[string]*models.Domain{
			"example.com": {
				Name:        "example.com",
				Status:      models.DomainStatusActive,
				MailRouting: models.DomainMailRoutingRemote,
			},
		},
	})

	req := httptest.NewRequest(http.MethodGet, "/mail/config-v1.1.xml?emailaddress=user@example.com", nil)
	rec := httptest.NewRecorder()
	handler.HandleThunderbird(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for remote-routed domain, got %d", rec.Code)
	}
}

func TestMailAutodiscoverReturnsOutlookConfig(t *testing.T) {
	handler := NewMailConfigHandler(fakeMailDomainLookup{
		domains: map[string]*models.Domain{
			"example.com": {Name: "example.com", Status: models.DomainStatusActive},
		},
	})
	body := strings.NewReader(`<?xml version="1.0" encoding="utf-8"?>
<Autodiscover xmlns="http://schemas.microsoft.com/exchange/autodiscover/outlook/requestschema/2006">
  <Request>
    <EMailAddress>User@Example.COM</EMailAddress>
    <AcceptableResponseSchema>http://schemas.microsoft.com/exchange/autodiscover/outlook/responseschema/2006a</AcceptableResponseSchema>
  </Request>
</Autodiscover>`)

	req := httptest.NewRequest(http.MethodPost, "/autodiscover/autodiscover.xml", body)
	rec := httptest.NewRecorder()
	handler.HandleAutodiscover(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != "application/xml; charset=utf-8" {
		t.Fatalf("expected XML content type, got %q", got)
	}
	response := rec.Body.String()
	for _, want := range []string{
		`<Autodiscover xmlns="http://schemas.microsoft.com/exchange/autodiscover/responseschema/2006">`,
		`<Response xmlns="http://schemas.microsoft.com/exchange/autodiscover/outlook/responseschema/2006a">`,
		`<AccountType>email</AccountType>`,
		`<Type>IMAP</Type>`,
		`<Server>mail.example.com</Server>`,
		`<Port>993</Port>`,
		`<LoginName>User@Example.COM</LoginName>`,
		`<SSL>on</SSL>`,
		`<Type>SMTP</Type>`,
		`<Port>587</Port>`,
		`<Encryption>TLS</Encryption>`,
	} {
		if !strings.Contains(response, want) {
			t.Fatalf("expected response to contain %q, got:\n%s", want, response)
		}
	}
}

func TestMailAutodiscoverSupportsGetEmailQuery(t *testing.T) {
	handler := NewMailConfigHandler(fakeMailDomainLookup{
		domains: map[string]*models.Domain{
			"example.com": {Name: "example.com", Status: models.DomainStatusActive},
		},
	})

	req := httptest.NewRequest(http.MethodGet, "/autodiscover/autodiscover.xml?email=user@example.com", nil)
	rec := httptest.NewRecorder()
	handler.HandleAutodiscover(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestMailConfigRejectsInvalidEmailAddress(t *testing.T) {
	handler := NewMailConfigHandler(fakeMailDomainLookup{
		domains: map[string]*models.Domain{
			"example.com": {Name: "example.com", Status: models.DomainStatusActive},
		},
	})

	for _, email := range []string{"", "user", "@example.com", "user@", "user@@example.com"} {
		req := httptest.NewRequest(http.MethodGet, "/mail/config-v1.1.xml?emailaddress="+email, nil)
		rec := httptest.NewRecorder()
		handler.HandleThunderbird(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for %q, got %d", email, rec.Code)
		}
	}
}

// The account panel's client setup card reads mailclient.ForDomain; what
// clients discover here must be exactly that.
func TestMailDiscoveryServesTheSharedClientSettings(t *testing.T) {
	handler := NewMailConfigHandler(fakeMailDomainLookup{
		domains: map[string]*models.Domain{
			"example.com": {Name: "example.com", Status: models.DomainStatusActive},
		},
	})
	want := mailclient.ForDomain("example.com")

	rec := httptest.NewRecorder()
	handler.HandleThunderbird(rec, httptest.NewRequest(http.MethodGet, "/mail/config-v1.1.xml?emailaddress=user@example.com", nil))
	var tb thunderbirdClientConfig
	if err := xml.Unmarshal(rec.Body.Bytes(), &tb); err != nil {
		t.Fatalf("decode autoconfig: %v", err)
	}
	in, out := tb.EmailProvider.IncomingServer, tb.EmailProvider.OutgoingServer
	if in.Type != want.Incoming.Protocol || in.Hostname != want.Incoming.Host || in.Port != want.Incoming.Port || in.SocketType != "SSL" {
		t.Fatalf("autoconfig incoming %+v does not match %+v", in, want.Incoming)
	}
	if out.Type != want.Outgoing.Protocol || out.Hostname != want.Outgoing.Host || out.Port != want.Outgoing.Port || out.SocketType != "STARTTLS" {
		t.Fatalf("autoconfig outgoing %+v does not match %+v", out, want.Outgoing)
	}

	rec = httptest.NewRecorder()
	handler.HandleAutodiscover(rec, httptest.NewRequest(http.MethodGet, "/autodiscover/autodiscover.xml?email=user@example.com", nil))
	var ad autodiscoverResponse
	if err := xml.Unmarshal(rec.Body.Bytes(), &ad); err != nil {
		t.Fatalf("decode autodiscover: %v", err)
	}
	protocols := ad.Response.Account.Protocols
	if len(protocols) != 2 {
		t.Fatalf("autodiscover protocols = %+v", protocols)
	}
	imap, smtp := protocols[0], protocols[1]
	if imap.Server != want.Incoming.Host || imap.Port != want.Incoming.Port || imap.SSL != "on" {
		t.Fatalf("autodiscover IMAP %+v does not match %+v", imap, want.Incoming)
	}
	if smtp.Server != want.Outgoing.Host || smtp.Port != want.Outgoing.Port || smtp.Encryption != "TLS" {
		t.Fatalf("autodiscover SMTP %+v does not match %+v", smtp, want.Outgoing)
	}
}
