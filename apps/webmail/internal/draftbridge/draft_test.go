package draftbridge

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/session"
	wmhttp "github.com/pidginhost/ph-panel/apps/webmail/internal/http"
)

type recordedCall struct {
	method string
	path   string
	header http.Header
	body   []byte
}

type fakeDoer struct {
	calls []recordedCall
	fn    func(method, path string, header http.Header, body []byte) (*http.Response, error)
}

func (f *fakeDoer) Do(_ context.Context, method, path string, body io.Reader, header http.Header) (*http.Response, error) {
	var b []byte
	if body != nil {
		b, _ = io.ReadAll(body)
	}
	f.calls = append(f.calls, recordedCall{method: method, path: path, header: cloneHeader(header), body: b})
	return f.fn(method, path, header, b)
}

func cloneHeader(h http.Header) http.Header {
	if h == nil {
		return http.Header{}
	}
	return h.Clone()
}

func resp(status int, header http.Header, body string) *http.Response {
	if header == nil {
		header = http.Header{}
	}
	return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(strings.NewReader(body))}
}

type trackingReadCloser struct {
	*strings.Reader
	closed bool
}

func (b *trackingReadCloser) Close() error {
	b.closed = true
	return nil
}

type revealerFunc func(ctx context.Context, id uuid.UUID, fn func(session.Session, []byte) error) error

func (f revealerFunc) WithRevealedPassword(ctx context.Context, id uuid.UUID, fn func(session.Session, []byte) error) error {
	return f(ctx, id, fn)
}

func session1() session.Session {
	return session.Session{ID: uuid.New(), EmailAccountID: uuid.New(), OwnerEmail: "owner@example.net"}
}

func revealWith(s session.Session, pw string) passwordRevealer {
	return revealerFunc(func(_ context.Context, id uuid.UUID, fn func(session.Session, []byte) error) error {
		if id != s.ID {
			return session.ErrNotFound
		}
		return fn(s, []byte(pw))
	})
}

func staticGetter(s session.Session) SessionGetter {
	return func(context.Context) (session.Session, bool) { return s, true }
}

const sha = "a1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d7e8f90"

func TestDraftSetUpdateNoAttachmentsPuts(t *testing.T) {
	s := session1()
	id := uuid.NewString()
	be := &fakeDoer{fn: func(method, path string, _ http.Header, _ []byte) (*http.Response, error) {
		if method == http.MethodPut && path == "/api/drafts/"+id {
			h := http.Header{}
			h.Set(headerRevision, "7")
			return resp(http.StatusOK, h, ""), nil
		}
		t.Fatalf("unexpected call %s %s", method, path)
		return nil, nil
	}}
	h := DraftSet(be, revealWith(s, "pw"), staticGetter(s))
	body := `{"draft_id":"` + id + `","if_match":" 6:1 ","mime_body_base64":"` + b64("From: a\r\n\r\nhi") + `","attachment_hashes":[]}`
	out, err := h(context.Background(), json.RawMessage(body))
	if err != nil {
		t.Fatalf("DraftSet: %v", err)
	}
	got := out.(draftSetOut)
	if got.Revision != "7" || got.DraftID != id {
		t.Fatalf("bad out: %+v", got)
	}
	put := be.calls[len(be.calls)-1]
	if put.header.Get("Content-Type") != contentTypeRFC822 || put.header.Get("If-Match") != "6:1" {
		t.Fatalf("PUT headers wrong: %v", put.header)
	}
}

func TestDraftSetCreateOmitsEmptyIfMatch(t *testing.T) {
	s := session1()
	id := uuid.NewString()
	be := &fakeDoer{fn: func(method, path string, header http.Header, _ []byte) (*http.Response, error) {
		if method != http.MethodPut || path != "/api/drafts/"+id {
			t.Fatalf("unexpected call %s %s", method, path)
		}
		if got := header.Values("If-Match"); len(got) != 0 {
			t.Fatalf("empty if_match must not be forwarded, got %v", got)
		}
		h := http.Header{}
		h.Set(headerRevision, "1")
		return resp(http.StatusCreated, h, ""), nil
	}}
	h := DraftSet(be, revealWith(s, "pw"), staticGetter(s))
	body := `{"draft_id":"` + id + `","if_match":"   ","mime_body_base64":"` + b64("From: a\r\n\r\nhi") + `"}`
	out, err := h(context.Background(), json.RawMessage(body))
	if err != nil {
		t.Fatalf("DraftSet: %v", err)
	}
	if got := out.(draftSetOut).Revision; got != "1" {
		t.Fatalf("revision = %q, want 1", got)
	}
}

func TestDraftSetUpdateMissingBlobShortCircuits(t *testing.T) {
	s := session1()
	id := uuid.NewString()
	be := &fakeDoer{fn: func(method, path string, _ http.Header, _ []byte) (*http.Response, error) {
		if method == http.MethodHead && path == "/api/drafts/blob/"+sha {
			return resp(http.StatusNotFound, nil, ""), nil
		}
		t.Fatalf("unexpected call %s %s (should not PUT when blob missing)", method, path)
		return nil, nil
	}}
	h := DraftSet(be, revealWith(s, "pw"), staticGetter(s))
	body := `{"draft_id":"` + id + `","mime_body_base64":"` + b64("x") + `","attachment_hashes":["` + sha + `"]}`
	out, err := h(context.Background(), json.RawMessage(body))
	if err != nil {
		t.Fatalf("DraftSet: %v", err)
	}
	got := out.(draftSetOut)
	if len(got.MissingAttachmentHashes) != 1 || got.MissingAttachmentHashes[0] != sha {
		t.Fatalf("expected missing hash reported, got %+v", got)
	}
	if got.Revision != "" {
		t.Fatalf("must not save when a blob is missing: %+v", got)
	}
}

func TestDraftSetUpdatePresentBlobPuts(t *testing.T) {
	s := session1()
	id := uuid.NewString()
	var putBody []byte
	be := &fakeDoer{fn: func(method, path string, _ http.Header, body []byte) (*http.Response, error) {
		switch {
		case method == http.MethodHead && path == "/api/drafts/blob/"+sha:
			return resp(http.StatusOK, nil, ""), nil
		case method == http.MethodPut && path == "/api/drafts/"+id:
			putBody = body
			h := http.Header{}
			h.Set(headerRevision, "2")
			return resp(http.StatusCreated, h, ""), nil
		}
		t.Fatalf("unexpected %s %s", method, path)
		return nil, nil
	}}
	h := DraftSet(be, revealWith(s, "pw"), staticGetter(s))
	body := `{"draft_id":"` + id + `","mime_body_base64":"` + b64("MIME") + `","attachment_hashes":["` + sha + `"]}`
	out, err := h(context.Background(), json.RawMessage(body))
	if err != nil {
		t.Fatalf("DraftSet: %v", err)
	}
	if out.(draftSetOut).Revision != "2" {
		t.Fatalf("bad revision: %+v", out)
	}
	if string(putBody) != "MIME" {
		t.Fatalf("PUT body = %q", putBody)
	}
}

func TestDraftSetRejectsInvalidInputBeforeReveal(t *testing.T) {
	s := session1()
	id := uuid.NewString()
	nonCanonicalID := strings.ReplaceAll(id, "-", "")
	tooManyHashes := make([]string, maxDraftAttachments+1)
	for i := range tooManyHashes {
		tooManyHashes[i] = testHash(i + 1)
	}
	tooManyDestroy := make([]string, maxDraftDestroyIDs+1)
	for i := range tooManyDestroy {
		tooManyDestroy[i] = uuid.NewString()
	}
	tooManyHashJSON, err := json.Marshal(tooManyHashes)
	if err != nil {
		t.Fatalf("marshal hashes: %v", err)
	}
	tooManyDestroyJSON, err := json.Marshal(tooManyDestroy)
	if err != nil {
		t.Fatalf("marshal destroy ids: %v", err)
	}

	tests := []struct {
		name string
		raw  string
	}{
		{
			name: "invalid draft id",
			raw:  `{"draft_id":"../../etc/passwd","mime_body_base64":"` + b64("x") + `"}`,
		},
		{
			name: "non-canonical draft id",
			raw:  `{"draft_id":"` + nonCanonicalID + `","mime_body_base64":"` + b64("x") + `"}`,
		},
		{
			name: "invalid attachment hash",
			raw:  `{"draft_id":"` + id + `","mime_body_base64":"` + b64("x") + `","attachment_hashes":["nothex"]}`,
		},
		{
			name: "too many attachment hashes",
			raw:  `{"draft_id":"` + id + `","mime_body_base64":"` + b64("x") + `","attachment_hashes":` + string(tooManyHashJSON) + `}`,
		},
		{
			name: "invalid base64",
			raw:  `{"draft_id":"` + id + `","mime_body_base64":"not-base64!"}`,
		},
		{
			name: "invalid if_match",
			raw:  `{"draft_id":"` + id + `","if_match":"not-a-revision","mime_body_base64":"` + b64("x") + `"}`,
		},
		{
			name: "empty mime body",
			raw:  `{"draft_id":"` + id + `","mime_body_base64":""}`,
		},
		{
			name: "too many destroy ids",
			raw:  `{"destroy":` + string(tooManyDestroyJSON) + `}`,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			be := &fakeDoer{fn: func(string, string, http.Header, []byte) (*http.Response, error) {
				t.Fatal("must not reach the agent for invalid input")
				return nil, nil
			}}
			reveal := revealerFunc(func(context.Context, uuid.UUID, func(session.Session, []byte) error) error {
				t.Fatal("must not reveal the password for invalid input")
				return nil
			})
			h := DraftSet(be, reveal, staticGetter(s))
			_, err := h(context.Background(), json.RawMessage(tc.raw))
			assertProblemStatus(t, err, http.StatusBadRequest)
		})
	}
}

func TestDraftSetRevisionConflict(t *testing.T) {
	s := session1()
	id := uuid.NewString()
	be := &fakeDoer{fn: func(method, path string, _ http.Header, _ []byte) (*http.Response, error) {
		return resp(http.StatusPreconditionFailed, nil, ""), nil
	}}
	h := DraftSet(be, revealWith(s, "pw"), staticGetter(s))
	body := `{"draft_id":"` + id + `","if_match":"1:1","mime_body_base64":"` + b64("x") + `"}`
	_, err := h(context.Background(), json.RawMessage(body))
	assertProblemStatus(t, err, http.StatusConflict)
}

func TestDraftSetAgentBadRequestMapsInvalidArgs(t *testing.T) {
	s := session1()
	id := uuid.NewString()
	be := &fakeDoer{fn: func(method, path string, _ http.Header, _ []byte) (*http.Response, error) {
		if method != http.MethodPut || path != "/api/drafts/"+id {
			t.Fatalf("unexpected call %s %s", method, path)
		}
		return resp(http.StatusBadRequest, nil, "bad input"), nil
	}}
	h := DraftSet(be, revealWith(s, "pw"), staticGetter(s))
	body := `{"draft_id":"` + id + `","mime_body_base64":"` + b64("x") + `"}`
	_, err := h(context.Background(), json.RawMessage(body))
	assertProblemStatus(t, err, http.StatusBadRequest)
}

func TestDraftSetAgentPayloadTooLargeMapsRequestTooLarge(t *testing.T) {
	s := session1()
	id := uuid.NewString()
	be := &fakeDoer{fn: func(method, path string, _ http.Header, _ []byte) (*http.Response, error) {
		if method != http.MethodPut || path != "/api/drafts/"+id {
			t.Fatalf("unexpected call %s %s", method, path)
		}
		return resp(http.StatusRequestEntityTooLarge, nil, "too large"), nil
	}}
	h := DraftSet(be, revealWith(s, "pw"), staticGetter(s))
	body := `{"draft_id":"` + id + `","mime_body_base64":"` + b64("x") + `"}`
	_, err := h(context.Background(), json.RawMessage(body))
	assertProblemStatus(t, err, http.StatusRequestEntityTooLarge)
}

func TestDraftSetAgentUnavailableMapsServiceUnavailableAndClosesBody(t *testing.T) {
	s := session1()
	id := uuid.NewString()
	body := &trackingReadCloser{Reader: strings.NewReader("backend unavailable")}
	be := &fakeDoer{fn: func(method, path string, _ http.Header, _ []byte) (*http.Response, error) {
		if method != http.MethodPut || path != "/api/drafts/"+id {
			t.Fatalf("unexpected call %s %s", method, path)
		}
		return &http.Response{StatusCode: http.StatusServiceUnavailable, Header: http.Header{}, Body: body}, nil
	}}
	h := DraftSet(be, revealWith(s, "pw"), staticGetter(s))
	raw := `{"draft_id":"` + id + `","mime_body_base64":"` + b64("x") + `"}`
	_, err := h(context.Background(), json.RawMessage(raw))
	assertProblemStatus(t, err, http.StatusServiceUnavailable)
	if !body.closed {
		t.Fatal("response body was not closed")
	}
}

func TestDraftSetDestroyIdempotent(t *testing.T) {
	s := session1()
	id1, id2 := uuid.NewString(), uuid.NewString()
	be := &fakeDoer{fn: func(method, path string, _ http.Header, _ []byte) (*http.Response, error) {
		if method != http.MethodDelete {
			t.Fatalf("destroy should only DELETE, got %s", method)
		}
		if strings.HasSuffix(path, id2) {
			return resp(http.StatusNotFound, nil, ""), nil // already gone
		}
		return resp(http.StatusNoContent, nil, ""), nil
	}}
	h := DraftSet(be, revealWith(s, "pw"), staticGetter(s))
	body := `{"destroy":["` + id1 + `","` + id2 + `"]}`
	out, err := h(context.Background(), json.RawMessage(body))
	if err != nil {
		t.Fatalf("DraftSet destroy: %v", err)
	}
	if got := out.(draftSetOut).Destroyed; len(got) != 2 {
		t.Fatalf("both ids should be reported destroyed, got %v", got)
	}
}

func TestDraftSetRejectsBadIDs(t *testing.T) {
	s := session1()
	be := &fakeDoer{fn: func(string, string, http.Header, []byte) (*http.Response, error) {
		t.Fatal("must not reach the agent for an invalid id")
		return nil, nil
	}}
	h := DraftSet(be, revealWith(s, "pw"), staticGetter(s))
	_, err := h(context.Background(), json.RawMessage(`{"destroy":["../../etc/passwd"]}`))
	assertProblemStatus(t, err, http.StatusBadRequest)
}

func TestDraftSetRejectsBadHash(t *testing.T) {
	s := session1()
	id := uuid.NewString()
	be := &fakeDoer{fn: func(string, string, http.Header, []byte) (*http.Response, error) {
		t.Fatal("must not reach the agent for an invalid hash")
		return nil, nil
	}}
	h := DraftSet(be, revealWith(s, "pw"), staticGetter(s))
	body := `{"draft_id":"` + id + `","mime_body_base64":"` + b64("x") + `","attachment_hashes":["nothex"]}`
	_, err := h(context.Background(), json.RawMessage(body))
	assertProblemStatus(t, err, http.StatusBadRequest)
}

func TestDraftGetMapsResponse(t *testing.T) {
	s := session1()
	id := uuid.NewString()
	be := &fakeDoer{fn: func(method, path string, _ http.Header, _ []byte) (*http.Response, error) {
		if method != http.MethodGet || path != "/api/drafts/"+id {
			t.Fatalf("unexpected %s %s", method, path)
		}
		hd := http.Header{}
		hd.Set(headerRevision, "9")
		hd.Add(headerAttachSHA, sha)
		return resp(http.StatusOK, hd, "RAW-MIME"), nil
	}}
	h := DraftGet(be, revealWith(s, "pw"), staticGetter(s))
	out, err := h(context.Background(), json.RawMessage(`{"draft_id":"`+id+`"}`))
	if err != nil {
		t.Fatalf("DraftGet: %v", err)
	}
	got := out.(draftGetOut)
	if got.Revision != "9" || got.DraftID != id {
		t.Fatalf("bad meta: %+v", got)
	}
	decoded, _ := base64.StdEncoding.DecodeString(got.MimeBodyBase64)
	if string(decoded) != "RAW-MIME" {
		t.Fatalf("body not round-tripped: %q", decoded)
	}
	if len(got.AttachmentHashes) != 1 || got.AttachmentHashes[0] != sha {
		t.Fatalf("hashes wrong: %v", got.AttachmentHashes)
	}
}

func TestDraftGetNotFound(t *testing.T) {
	s := session1()
	id := uuid.NewString()
	be := &fakeDoer{fn: func(string, string, http.Header, []byte) (*http.Response, error) {
		return resp(http.StatusNotFound, nil, ""), nil
	}}
	h := DraftGet(be, revealWith(s, "pw"), staticGetter(s))
	_, err := h(context.Background(), json.RawMessage(`{"draft_id":"`+id+`"}`))
	assertProblemStatus(t, err, http.StatusNotFound)
}

func TestDraftNoSession(t *testing.T) {
	be := &fakeDoer{fn: func(string, string, http.Header, []byte) (*http.Response, error) {
		t.Fatal("must not reach the agent without a session")
		return nil, nil
	}}
	noSess := SessionGetter(func(context.Context) (session.Session, bool) { return session.Session{}, false })
	h := DraftGet(be, revealWith(session.Session{}, "x"), noSess)
	_, err := h(context.Background(), json.RawMessage(`{"draft_id":"`+uuid.NewString()+`"}`))
	assertProblemStatus(t, err, http.StatusUnauthorized)
}

func TestDraftNoMailbox(t *testing.T) {
	s := session1()
	s.OwnerEmail = " "
	be := &fakeDoer{fn: func(string, string, http.Header, []byte) (*http.Response, error) {
		t.Fatal("must not reach the agent without a mailbox")
		return nil, nil
	}}
	reveal := revealerFunc(func(context.Context, uuid.UUID, func(session.Session, []byte) error) error {
		t.Fatal("must not reveal the password without a mailbox")
		return nil
	})
	h := DraftGet(be, reveal, staticGetter(s))
	_, err := h(context.Background(), json.RawMessage(`{"draft_id":"`+uuid.NewString()+`"}`))
	assertProblemStatus(t, err, http.StatusUnauthorized)
}

func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

func testHash(i int) string { return fmt.Sprintf("%064x", i) }

func assertProblemStatus(t *testing.T, err error, status int) {
	t.Helper()
	var p *wmhttp.Problem
	if !errors.As(err, &p) {
		t.Fatalf("want *wmhttp.Problem, got %T %v", err, err)
	}
	if p.Status != status {
		t.Fatalf("problem status = %d, want %d (%+v)", p.Status, status, p)
	}
}
