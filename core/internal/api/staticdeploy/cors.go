package staticdeploy

import (
	"net/http"
	"strings"
)

// Prefix is where the ticket routes are mounted.
const Prefix = "/api/static-deploys"

// CrossOrigin lets pages of the listed origins call the ticket routes from
// a browser, such as a billing portal uploading a customer's site. It acts
// on those routes only, so no other route of the panel answers another
// origin. Mount it before the rate limits, so their refusals carry the
// origin too and the page can read Retry-After.
//
// The ticket is sent as a header, never as a cookie, so credentials are
// never allowed, and an origin is echoed only when it is listed exactly.
func CrossOrigin(origins map[string]bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if len(origins) == 0 || !ticketRoute(r.URL.Path) {
				next.ServeHTTP(w, r)
				return
			}
			h := w.Header()
			h.Add("Vary", "Origin")
			origin := r.Header.Get("Origin")
			if !origins[origin] {
				next.ServeHTTP(w, r)
				return
			}
			h.Set("Access-Control-Allow-Origin", origin)
			if r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != "" {
				h.Set("Access-Control-Allow-Methods", "PUT, GET, POST")
				h.Set("Access-Control-Allow-Headers", "Authorization, Content-Range, Content-Type")
				h.Set("Access-Control-Max-Age", "600")
				w.WriteHeader(http.StatusNoContent)
				return
			}
			h.Set("Access-Control-Expose-Headers", "Retry-After")
			next.ServeHTTP(w, r)
		})
	}
}

func ticketRoute(path string) bool {
	return path == Prefix || strings.HasPrefix(path, Prefix+"/")
}
