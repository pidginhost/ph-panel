package appsdk

import (
	"net/http"
	"time"
)

// NewServer returns an http.Server hardened against the Slowloris class of
// attack. ReadHeaderTimeout bounds how long a client may trickle request
// headers before the server gives up, and IdleTimeout reaps idle keep-alive
// connections. ReadTimeout and WriteTimeout are deliberately left unset: the
// apps stream tenant files (the file manager especially), and a whole-request
// deadline would truncate a large upload or download mid-transfer.
//
// This extends the panel core's server hardening to listeners constructed by
// standalone apps and combined deployments.
func NewServer(addr string, handler http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
}
