package carddav

import (
	"context"
	"net/http"

	dav "github.com/emersion/go-webdav"
)

// MaxXMLRequestBytes caps WebDAV/CardDAV XML bodies before parsing.
// Apple Contacts' largest PROPFIND payload sits under 64 KiB; 256 KiB
// gives headroom for large multiget requests without accepting
// unbounded XML bodies.
const MaxXMLRequestBytes = 256 << 10

type ctxKey int

const ctxDAVConditionals ctxKey = 0

type davConditionals struct {
	IfMatch     dav.ConditionalMatch
	IfNoneMatch dav.ConditionalMatch
}

// contextWithDAVConditionals stamps If-Match / If-None-Match wire
// headers onto ctx so DELETE / PUT can forward them downstream.
func contextWithDAVConditionals(ctx context.Context, ifMatch, ifNoneMatch dav.ConditionalMatch) context.Context {
	if !ifMatch.IsSet() && !ifNoneMatch.IsSet() {
		return ctx
	}
	return context.WithValue(ctx, ctxDAVConditionals, davConditionals{
		IfMatch:     ifMatch,
		IfNoneMatch: ifNoneMatch,
	})
}

func davConditionalsFromContext(ctx context.Context) davConditionals {
	cond, _ := ctx.Value(ctxDAVConditionals).(davConditionals)
	return cond
}

func withDAVRequestGuards(rw http.ResponseWriter, r *http.Request) *http.Request {
	if r.Method == http.MethodPut {
		r.Body = http.MaxBytesReader(rw, r.Body, MaxRawVCardBytes+1)
	} else {
		r.Body = http.MaxBytesReader(rw, r.Body, MaxXMLRequestBytes)
	}
	ifMatch := dav.ConditionalMatch(r.Header.Get("If-Match"))
	ifNoneMatch := dav.ConditionalMatch(r.Header.Get("If-None-Match"))
	return r.WithContext(contextWithDAVConditionals(r.Context(), ifMatch, ifNoneMatch))
}

// guardedHandler wraps an http.Handler so every request goes through
// withDAVRequestGuards before reaching the wcarddav.Handler.
func guardedHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(rw, withDAVRequestGuards(rw, r))
	})
}
