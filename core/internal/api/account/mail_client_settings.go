package account

import (
	"net/http"
	"strings"

	"github.com/pidginhost/ph-panel/core/internal/httputil"
	"github.com/pidginhost/ph-panel/core/internal/mailclient"
	"github.com/pidginhost/ph-panel/core/internal/models"
)

// mailClientSettingsResponse names the servers a mail client uses for the
// domain's mailboxes. A remotely routed domain's mail is handled by another
// provider, so it has no servers here.
type mailClientSettingsResponse struct {
	Domain      string `json:"domain"`
	MailRouting string `json:"mail_routing"`
	*mailclient.Settings
}

// GetMailClientSettings returns the IMAP and SMTP settings for a domain of
// the caller: the same values autoconfig and autodiscover serve.
func (h *Handler) GetMailClientSettings(w http.ResponseWriter, r *http.Request) {
	domain, ok := h.accountDomainFromParam(w, r)
	if !ok {
		return
	}
	name := strings.ToLower(strings.TrimSpace(domain.Name))
	resp := mailClientSettingsResponse{Domain: name, MailRouting: models.DomainMailRoutingLocal}
	if domain.MailRouting == models.DomainMailRoutingRemote {
		resp.MailRouting = models.DomainMailRoutingRemote
	} else {
		settings := mailclient.ForDomain(name)
		resp.Settings = &settings
	}
	httputil.RespondJSON(w, http.StatusOK, resp)
}
