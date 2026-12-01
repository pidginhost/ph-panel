package middleware

import (
	"net/http"
	"net/url"

	chimw "github.com/go-chi/chi/v5/middleware"
)

// RequestLogger logs each request the way chi's middleware.Logger does,
// with the value of a token query parameter replaced. The agent install
// URL carries its bootstrap token as ?token=, and chi logs the raw
// request URI.
func RequestLogger(logger chimw.LoggerInterface) func(http.Handler) http.Handler {
	return chimw.RequestLogger(redactingLogFormatter{&chimw.DefaultLogFormatter{Logger: logger, NoColor: true}})
}

type redactingLogFormatter struct {
	*chimw.DefaultLogFormatter
}

func (f redactingLogFormatter) NewLogEntry(r *http.Request) chimw.LogEntry {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err == nil && !q.Has("token") {
		return f.DefaultLogFormatter.NewLogEntry(r)
	}
	u := *r.URL
	// ParseQuery can discard malformed pairs, including the token. Hide the
	// whole query on error rather than logging fields we could not parse.
	u.RawQuery = "REDACTED"
	if err == nil {
		q.Set("token", "REDACTED")
		u.RawQuery = q.Encode()
	}
	logged := r.WithContext(r.Context())
	logged.RequestURI = u.RequestURI()
	return f.DefaultLogFormatter.NewLogEntry(logged)
}
