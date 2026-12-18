package api

import (
	"context"
	"crypto/sha256"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

// Only a DNS hostname may enter the frame's CSP. URLs are never fetched
// by the panel. Keep credentials, custom ports and CSP syntax out.
var logoHost = regexp.MustCompile(`(?i)^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$`)

func logoOrigin(raw string) string {
	if len(raw) > 2048 || strings.ContainsAny(raw, "\\\r\n\t") {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || len(u.Host) > 253 || !logoHost.MatchString(u.Host) {
		return ""
	}
	return "https://" + u.Host
}

// The frame only contains the public image. Bind its version to the
// stored record and URL so a previous preview cannot show a new logo.
func logoFrameURL(s *models.WhitelabelSettings) string {
	if s == nil || s.ID == uuid.Nil || s.UserID == uuid.Nil || logoOrigin(s.LogoURL) == "" {
		return ""
	}
	version := sha256.Sum256([]byte(s.ID.String() + "\n" + s.LogoURL))
	return fmt.Sprintf("/api/branding/logo/%s/%x", s.ID, version)
}

type whitelabelResponse struct {
	*models.WhitelabelSettings
	Preview string `json:"logo_preview,omitempty"`
}

var logoDocument = template.Must(template.New("logo").Parse(`<!doctype html>
<meta charset="utf-8"><title>Logo</title>
<style>body{margin:0;background:#fff}img{display:block;width:100vw;height:100vh;object-fit:contain}</style>
<img alt="" referrerpolicy="no-referrer" src="{{.}}">`))

// The browser loads this frame as a separate document. The application
// keeps its original image policy, script policy and framing protections.
func logoFrame(lookup func(context.Context, uuid.UUID) (*models.WhitelabelSettings, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		id, err := uuid.Parse(chi.URLParam(r, "brand"))
		if err != nil || id == uuid.Nil || len(chi.URLParam(r, "version")) != 64 {
			http.NotFound(w, r)
			return
		}
		s, err := lookup(r.Context(), id)
		if err != nil {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		if s == nil || logoFrameURL(s) != r.URL.Path {
			http.NotFound(w, r)
			return
		}
		h := w.Header()
		h.Set("Content-Type", "text/html; charset=utf-8")
		h.Set("Content-Security-Policy", "default-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'self'; sandbox; img-src "+logoOrigin(s.LogoURL)+"; style-src 'unsafe-inline'")
		h.Set("X-Frame-Options", "SAMEORIGIN")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Robots-Tag", "noindex")
		if err := logoDocument.Execute(w, s.LogoURL); err != nil {
			slog.WarnContext(r.Context(), "write logo frame")
		}
	}
}
