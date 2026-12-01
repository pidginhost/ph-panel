package caldav

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"io"
	"net/http"

	dav "github.com/emersion/go-webdav"
)

// MaxXMLRequestBytes caps WebDAV/CalDAV XML bodies before parsing.
// Apple Calendar's largest PROPFIND payload sits under 64 KiB; 256 KiB
// gives headroom for large multiget requests without accepting
// unbounded XML bodies.
const MaxXMLRequestBytes = 256 << 10

const calDAVNamespace = "urn:ietf:params:xml:ns:caldav"

const ctxDAVConditionals ctxKey = 1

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
		r.Body = http.MaxBytesReader(rw, r.Body, MaxRawICalBytes+1)
	} else {
		r.Body = http.MaxBytesReader(rw, r.Body, MaxXMLRequestBytes)
	}
	ifMatch := dav.ConditionalMatch(r.Header.Get("If-Match"))
	ifNoneMatch := dav.ConditionalMatch(r.Header.Get("If-None-Match"))
	return r.WithContext(contextWithDAVConditionals(r.Context(), ifMatch, ifNoneMatch))
}

type freeBusyReportForwarder interface {
	ServeFreeBusyReport(http.ResponseWriter, *http.Request, []byte)
}

type freeBusyForwardingHandler struct {
	forwarder freeBusyReportForwarder
	inner     http.Handler
}

func newFreeBusyForwardingHandler(forwarder freeBusyReportForwarder, inner http.Handler) http.Handler {
	return &freeBusyForwardingHandler{forwarder: forwarder, inner: inner}
}

func (h *freeBusyForwardingHandler) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	if h == nil || h.forwarder == nil || h.inner == nil {
		http.Error(rw, "caldav: free-busy forwarder not wired", http.StatusInternalServerError)
		return
	}
	r = withDAVRequestGuards(rw, r)
	if r.Method != "REPORT" {
		h.inner.ServeHTTP(rw, r)
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(rw, "request too large", http.StatusRequestEntityTooLarge)
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	isFreeBusy, err := isFreeBusyQuery(body)
	if err != nil {
		if bytes.Contains(body, []byte("free-busy-query")) {
			http.Error(rw, "malformed free-busy-query", http.StatusBadRequest)
			return
		}
		h.inner.ServeHTTP(rw, r)
		return
	}
	if !isFreeBusy {
		h.inner.ServeHTTP(rw, r)
		return
	}
	h.forwarder.ServeFreeBusyReport(rw, r, body)
}

func isFreeBusyQuery(body []byte) (bool, error) {
	dec := xml.NewDecoder(bytes.NewReader(body))
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		start, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		return start.Name.Space == calDAVNamespace && start.Name.Local == "free-busy-query", nil
	}
}
