package middleware

import (
	"net/http"
	"net/url"
	"strings"
)

// SecurityHeaders sets the conservative-but-effective response
// header set for the panel:
//
//   - HSTS (1y, includeSubDomains): once an operator has confirmed
//     a TLS deployment, browsers should never downgrade. The
//     panel runs behind TLS in any non-dev deployment; the header
//     is harmless on plain-HTTP because browsers ignore HSTS over
//     HTTP. We don't preload — adding a domain to Chrome's
//     preload list is irreversible and beyond the panel's
//     concern.
//   - X-Content-Type-Options: nosniff — stop browsers from
//     MIME-sniffing a JSON response into HTML when an attacker
//     coerces the Content-Type.
//   - X-Frame-Options: DENY — admin/account UIs should never be
//     iframed (clickjacking).
//   - Referrer-Policy: strict-origin-when-cross-origin — the
//     usual safe default.
//   - Permissions-Policy: deny the high-risk feature set the
//     panel never uses (camera/microphone/geo/payment etc.) so
//     a future XSS can't pivot to those APIs.
//   - Cross-Origin-Opener-Policy: same-origin — isolate the
//     browsing context so a popup can't reach back into the
//     panel via window.opener.
//   - Content-Security-Policy: restrict scripts and connections to
//     the panel origin, deny object/embed, deny framing, allow data:
//     images/fonts for bundled UI assets, and allow inline styles for
//     React component style attributes. Scripts remain `self` only.
func SecurityHeaders(next http.Handler) http.Handler {
	return SecurityHeadersWithFormActions(nil)(next)
}

// SecurityHeadersWithFormActions returns a SecurityHeaders middleware
// whose Content-Security-Policy `form-action` directive also permits
// the supplied per-tenant app origins. The account SPA launches each
// app via a form POST into a freshly-opened window (so the bootstrap
// JWT lives in the request body, never the URL/Referer/history). A
// strict `form-action 'self'` blocks that submit and the launch tab
// stays at about:blank, so the origin of every configured app URL is
// appended here at startup.
func SecurityHeadersWithFormActions(appURLs map[string]string) func(http.Handler) http.Handler {
	formActions := buildFormActionList(appURLs)
	csp := "default-src 'self'; base-uri 'self'; object-src 'none'; frame-ancestors 'none'; " +
		"form-action " + formActions + "; script-src 'self'; style-src 'self' 'unsafe-inline'; " +
		"img-src 'self' data: blob:; font-src 'self' data:; connect-src 'self' ws: wss:"
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h := w.Header()
			// HSTS only when the request itself was on TLS — sending
			// it over plain HTTP is technically valid but confuses
			// edge proxies that strip TLS at the loadbalancer.
			if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
				h.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
			}
			h.Set("X-Content-Type-Options", "nosniff")
			h.Set("X-Frame-Options", "DENY")
			h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
			h.Set("Permissions-Policy",
				"accelerometer=(), camera=(), geolocation=(), gyroscope=(), magnetometer=(), microphone=(), payment=(), usb=()")
			h.Set("Cross-Origin-Opener-Policy", "same-origin")
			h.Set("Content-Security-Policy", csp)
			next.ServeHTTP(w, r)
		})
	}
}

func buildFormActionList(appURLs map[string]string) string {
	parts := []string{"'self'"}
	seen := map[string]bool{}
	for _, raw := range appURLs {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		u, err := url.Parse(raw)
		if err != nil || u.Scheme == "" || u.Host == "" {
			continue
		}
		origin := u.Scheme + "://" + u.Host
		if seen[origin] {
			continue
		}
		seen[origin] = true
		parts = append(parts, origin)
	}
	return strings.Join(parts, " ")
}
