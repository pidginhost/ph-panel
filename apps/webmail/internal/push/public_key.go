package push

import (
	"encoding/json"
	"net/http"
)

const pushUnavailableError = "push_unavailable"

// PublicKeyHandler returns an http.HandlerFunc that serves
// GET /api/push/public-key. The body is a small JSON object the
// SPA reads once at subscription time and passes verbatim to
// PushManager.subscribe.
//
// The endpoint requires no session: a logged-out client also needs
// the public key so it can subscribe right after Session/login
// completes. Cache-Control: private, max-age=300 keeps the SPA from
// re-fetching on every navigation without letting shared proxies hold
// the key across a rotation; a key rotation flips
// VAPID_KEY_ID and the operator restarts webmail, which clears the
// cached value via the standard 1-restart staleness window.
func PublicKeyHandler(cfg VAPIDConfig) http.HandlerFunc {
	response := PublicKeyResponse{
		PublicKey: cfg.PublicKey,
		KeyID:     cfg.KeyID,
	}
	valid := cfg.Validate() == nil

	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if !valid {
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"error": pushUnavailableError,
			})
			return
		}
		w.Header().Set("Cache-Control", "private, max-age=300")
		_ = json.NewEncoder(w).Encode(response)
	}
}
