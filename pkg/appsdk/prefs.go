package appsdk

import (
	"context"
	"net/http"
	"sync"
)

// appPreferences holds what a session stored through PUT /api/preferences.
// It hangs off the session, so logout and expiry drop it with the session.
type appPreferences struct {
	mu     sync.RWMutex
	values map[string]any
}

// get returns the stored preferences and whether any were stored. The map is
// replaced, never mutated, by set, so callers may read it after the lock is
// released.
func (p *appPreferences) get() (map[string]any, bool) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.values, p.values != nil
}

func (p *appPreferences) set(values map[string]any) {
	p.mu.Lock()
	p.values = values
	p.mu.Unlock()
}

func withAppPreferences(ctx context.Context, prefs *appPreferences) context.Context {
	return context.WithValue(ctx, appPrefsKey, prefs)
}

func appPreferencesFromCtx(ctx context.Context) *appPreferences {
	prefs, _ := ctx.Value(appPrefsKey).(*appPreferences)
	return prefs
}

// DefaultPreferences are returned when no preferences are stored for a session.
var DefaultPreferences = map[string]any{
	"default_view":            "list",
	"sort_by":                 "name",
	"sort_order":              "asc",
	"show_hidden_files":       false,
	"editor_font_size":        14,
	"editor_word_wrap":        true,
	"editor_theme":            "auto",
	"confirm_before_delete":   true,
	"default_compress_format": "zip",
}

// HandleGetPrefs returns preferences for the current session. It must run
// behind CookieSessionMiddleware, which puts the session's preferences in the
// request context.
func HandleGetPrefs(w http.ResponseWriter, r *http.Request) {
	prefs := appPreferencesFromCtx(r.Context())
	if prefs == nil {
		WriteError(w, http.StatusUnauthorized, "session_expired")
		return
	}
	values, ok := prefs.get()
	if !ok {
		WriteJSON(w, http.StatusOK, DefaultPreferences)
		return
	}
	WriteJSON(w, http.StatusOK, values)
}

// HandleSetPrefs stores preferences for the current session. It must run
// behind CookieSessionMiddleware.
func HandleSetPrefs(w http.ResponseWriter, r *http.Request) {
	prefs := appPreferencesFromCtx(r.Context())
	if prefs == nil {
		WriteError(w, http.StatusUnauthorized, "session_expired")
		return
	}
	var values map[string]any
	if !DecodeJSON(w, r, &values, "invalid_preferences") {
		return
	}
	if values == nil {
		WriteError(w, http.StatusBadRequest, "invalid_preferences")
		return
	}
	prefs.set(values)
	WriteJSON(w, http.StatusOK, map[string]string{"status": "saved"})
}
