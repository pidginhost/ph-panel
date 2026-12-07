package methods

import (
	"context"
	"encoding/json"

	wmhttp "github.com/pidginhost/ph-panel/apps/webmail/internal/http"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/theme"
)

// ThemeWire is the SPA-facing shape of one operator theme manifest. The
// Light / Dark maps are CSS-custom-property name -> value pairs the SPA
// injects on `:root` and `:root.dark` respectively. Field names + the
// allowlist are validated server-side at boot (see internal/theme), so
// the SPA can apply them verbatim.
type ThemeWire struct {
	ID      string            `json:"id"`
	Label   string            `json:"label"`
	LogoURL string            `json:"logo_url,omitempty"`
	Light   map[string]string `json:"light,omitempty"`
	Dark    map[string]string `json:"dark,omitempty"`
}

// ThemeListOut is the Theme/list response. Themes is always present
// (possibly empty) so the SPA can rely on the field's shape. The order is
// stable (sorted by id at load time) so the picker does not reshuffle
// between reloads.
type ThemeListOut struct {
	Themes []ThemeWire `json:"themes"`
}

// ThemeList returns the Theme/list dispatcher handler. The catalogue is
// the operator allowlist loaded once at boot; the per-tenant choice lives
// in the `display.theme_id` pref and is enforced SPA-side against this
// list (an id not in the catalogue falls back to the built-in palette).
//
// The handler requires a session so the operator catalogue is not exposed
// to unauthenticated callers, but it is otherwise tenant-agnostic: every
// mailbox sees the same operator allowlist.
func ThemeList(catalogue []theme.Manifest) wmhttp.Handler {
	wire := toThemeWire(catalogue)
	return func(ctx context.Context, _ json.RawMessage) (any, error) {
		if _, ok := SessionFromContext(ctx); !ok {
			return nil, notAuthenticatedProblem()
		}
		return ThemeListOut{Themes: wire}, nil
	}
}

// toThemeWire converts the validated manifests into the wire shape once,
// at handler construction, so Theme/list serves a precomputed slice.
func toThemeWire(catalogue []theme.Manifest) []ThemeWire {
	out := make([]ThemeWire, 0, len(catalogue))
	for _, m := range catalogue {
		out = append(out, ThemeWire{
			ID:      m.ID,
			Label:   m.Label,
			LogoURL: m.LogoURL,
			Light:   m.Light,
			Dark:    m.Dark,
		})
	}
	return out
}
