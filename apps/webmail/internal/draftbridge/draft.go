// Package draftbridge implements the Draft/get + Draft/set RPC methods by
// bridging the session-authenticated SPA to the agent's draft HTTP API
// (PUT/GET/DELETE /api/drafts/{uuid}, plus HEAD /api/drafts/blob/{sha} for
// attachment-blob presence).
//
// The SPA's agent-locality draft contract (draft_id + if_match +
// mime_body_base64 + attachment_hashes, with a missing_attachment_hashes
// retry loop) does not map 1:1 onto the agent: the agent's PUT does not
// report which referenced blobs are absent. This bridge supplies that
// behaviour by HEAD-checking each attachment hash against the agent blob
// store first; if any are missing it returns them without saving, so the
// SPA uploads the blobs (via the /dav-proxy/blob proxy) and retries.
package draftbridge

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/davclient"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/session"
	wmhttp "github.com/pidginhost/ph-panel/apps/webmail/internal/http"
)

// Header names the agent draft API uses.
const (
	headerRevision    = "X-PHPanel-Draft-Revision"
	headerAttachSHA   = "X-PHPanel-Attachment-SHA256"
	contentTypeRFC822 = "message/rfc822"
	// maxDraftBodyBytes caps the MIME body the SPA may submit so a
	// malformed/huge base64 payload cannot exhaust memory before the
	// agent's own MaxBytesReader rejects it.
	maxDraftBodyBytes = 50 << 20 // 50 MiB
	// These limits match the agent wrapper/UI contract and keep one
	// RPC from fanning out into an unbounded number of agent requests.
	maxDraftAttachments = 64
	maxDraftDestroyIDs  = 64
)

// agentDoer is the slice of the agent HTTP client this package needs.
// *davclient.Client satisfies it; tests fake it.
type agentDoer interface {
	Do(ctx context.Context, method, path string, body io.Reader, header http.Header) (*http.Response, error)
}

// passwordRevealer reveals the session's IMAP password for the duration
// of fn. *session.Service satisfies it.
type passwordRevealer interface {
	WithRevealedPassword(ctx context.Context, id uuid.UUID, fn func(session.Session, []byte) error) error
}

// SessionGetter pulls the authenticated session a prior middleware stamped
// into the request context. wmhttp.SessionFromContext satisfies it.
type SessionGetter func(ctx context.Context) (session.Session, bool)

type draftSetIn struct {
	DraftID          string   `json:"draft_id"`
	IfMatch          string   `json:"if_match"`
	MimeBodyBase64   string   `json:"mime_body_base64"`
	AttachmentHashes []string `json:"attachment_hashes"`
	Destroy          []string `json:"destroy"`
}

type draftSetOut struct {
	DraftID                 string   `json:"draft_id,omitempty"`
	Revision                string   `json:"revision,omitempty"`
	MissingAttachmentHashes []string `json:"missing_attachment_hashes,omitempty"`
	Destroyed               []string `json:"destroyed,omitempty"`
}

type draftGetIn struct {
	DraftID string `json:"draft_id"`
}

type draftGetOut struct {
	DraftID          string   `json:"draft_id"`
	Revision         string   `json:"revision"`
	MimeBodyBase64   string   `json:"mime_body_base64"`
	AttachmentHashes []string `json:"attachment_hashes,omitempty"`
}

// DraftSet returns the Draft/set RPC handler: it either deletes the listed
// drafts or saves one draft (after ensuring its attachment blobs exist).
func DraftSet(client agentDoer, reveal passwordRevealer, getSess SessionGetter) func(ctx context.Context, args json.RawMessage) (any, error) {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		if client == nil || reveal == nil || getSess == nil {
			return nil, internalProblem("Draft/set is not wired")
		}
		var in draftSetIn
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, invalidArgs("Draft/set: malformed arguments")
		}
		out := draftSetOut{}
		var (
			mime   []byte
			hashes []string
		)
		if len(in.Destroy) > 0 {
			if len(in.Destroy) > maxDraftDestroyIDs {
				return nil, invalidArgs("Draft/set: too many draft ids to destroy")
			}
			for _, id := range in.Destroy {
				if !validDraftID(id) {
					return nil, invalidArgs("Draft/set: invalid draft id")
				}
			}
		} else {
			if !validDraftID(in.DraftID) {
				return nil, invalidArgs("Draft/set: invalid draft id")
			}
			if !validIfMatch(in.IfMatch) {
				return nil, invalidArgs("Draft/set: invalid if_match")
			}
			decoded, decErr := decodeMimeBody(in.MimeBodyBase64)
			if decErr != nil {
				return nil, decErr
			}
			normalised, hErr := normaliseHashes(in.AttachmentHashes)
			if hErr != nil {
				return nil, hErr
			}
			mime = decoded
			hashes = normalised
		}
		err := withAgent(ctx, reveal, getSess, func(cc context.Context) error {
			if len(in.Destroy) > 0 {
				for _, id := range in.Destroy {
					if err := deleteDraft(cc, client, id); err != nil {
						return err
					}
					out.Destroyed = append(out.Destroyed, id)
				}
				return nil
			}
			missing, mErr := missingBlobs(cc, client, hashes)
			if mErr != nil {
				return mErr
			}
			if len(missing) > 0 {
				out.DraftID = in.DraftID
				out.MissingAttachmentHashes = missing
				return nil
			}
			rev, pErr := putDraft(cc, client, in.DraftID, in.IfMatch, mime, hashes)
			if pErr != nil {
				return pErr
			}
			out.DraftID = in.DraftID
			out.Revision = rev
			return nil
		})
		if err != nil {
			return nil, mapErr(err)
		}
		return out, nil
	}
}

// DraftGet returns the Draft/get RPC handler: it fetches one draft's MIME
// body, revision, and attachment-hash list from the agent.
func DraftGet(client agentDoer, reveal passwordRevealer, getSess SessionGetter) func(ctx context.Context, args json.RawMessage) (any, error) {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		if client == nil || reveal == nil || getSess == nil {
			return nil, internalProblem("Draft/get is not wired")
		}
		var in draftGetIn
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, invalidArgs("Draft/get: malformed arguments")
		}
		if !validDraftID(in.DraftID) {
			return nil, invalidArgs("Draft/get: invalid draft id")
		}
		var out draftGetOut
		err := withAgent(ctx, reveal, getSess, func(cc context.Context) error {
			resp, doErr := client.Do(cc, http.MethodGet, "/api/drafts/"+in.DraftID, nil, nil)
			if doErr != nil {
				return agentRequestErr("GET agent draft", doErr)
			}
			defer drain(resp)
			switch resp.StatusCode {
			case http.StatusOK:
				body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxDraftBodyBytes+1))
				if readErr != nil {
					return agentRequestErr("read agent draft", readErr)
				}
				if len(body) > maxDraftBodyBytes {
					return errors.New("agent draft body too large")
				}
				out = draftGetOut{
					DraftID:          in.DraftID,
					Revision:         resp.Header.Get(headerRevision),
					MimeBodyBase64:   base64.StdEncoding.EncodeToString(body),
					AttachmentHashes: resp.Header.Values(headerAttachSHA),
				}
				return nil
			case http.StatusNotFound:
				return errNotFound
			default:
				return agentStatusErr("GET draft", resp.StatusCode)
			}
		})
		if err != nil {
			return nil, mapErr(err)
		}
		return out, nil
	}
}

func withAgent(ctx context.Context, reveal passwordRevealer, getSess SessionGetter, fn func(ctx context.Context) error) error {
	sess, ok := getSess(ctx)
	if !ok || sess.ID == uuid.Nil {
		return errUnauthenticated
	}
	mailbox := strings.TrimSpace(sess.OwnerEmail)
	if mailbox == "" {
		return errNoMailbox
	}
	return reveal.WithRevealedPassword(ctx, sess.ID, func(_ session.Session, pw []byte) error {
		credCtx := davclient.ContextWithCredential(ctx, davclient.Credential{
			Mailbox:       mailbox,
			PasswordBytes: pw,
		})
		return fn(credCtx)
	})
}

// missingBlobs HEAD-checks each attachment hash against the agent blob
// store and returns those that are absent (404). The agent's draft PUT
// does not report missing blobs, so this is where the SPA's
// upload-then-retry loop gets its signal.
func missingBlobs(ctx context.Context, client agentDoer, hashes []string) ([]string, error) {
	var missing []string
	for _, h := range hashes {
		resp, err := client.Do(ctx, http.MethodHead, "/api/drafts/blob/"+h, nil, nil)
		if err != nil {
			return nil, agentRequestErr("HEAD agent blob", err)
		}
		status := resp.StatusCode
		drain(resp)
		switch status {
		case http.StatusOK:
			// present
		case http.StatusNotFound:
			missing = append(missing, h)
		default:
			return nil, agentStatusErr("HEAD blob", status)
		}
	}
	return missing, nil
}

func putDraft(ctx context.Context, client agentDoer, draftID, ifMatch string, mime []byte, hashes []string) (string, error) {
	header := http.Header{}
	header.Set("Content-Type", contentTypeRFC822)
	if rev := strings.TrimSpace(ifMatch); rev != "" {
		header.Set("If-Match", rev)
	}
	for _, h := range hashes {
		header.Add(headerAttachSHA, h)
	}
	resp, err := client.Do(ctx, http.MethodPut, "/api/drafts/"+draftID, bytes.NewReader(mime), header)
	if err != nil {
		return "", agentRequestErr("PUT agent draft", err)
	}
	defer drain(resp)
	switch resp.StatusCode {
	case http.StatusOK, http.StatusCreated:
		rev := resp.Header.Get(headerRevision)
		if rev == "" {
			return "", errors.New("agent draft save omitted revision")
		}
		return rev, nil
	case http.StatusPreconditionFailed:
		return "", errRevisionConflict
	case http.StatusNotFound:
		return "", errNotFound
	default:
		return "", agentStatusErr("PUT draft", resp.StatusCode)
	}
}

func deleteDraft(ctx context.Context, client agentDoer, draftID string) error {
	resp, err := client.Do(ctx, http.MethodDelete, "/api/drafts/"+draftID, nil, nil)
	if err != nil {
		return agentRequestErr("DELETE agent draft", err)
	}
	status := resp.StatusCode
	drain(resp)
	switch status {
	case http.StatusOK, http.StatusNoContent, http.StatusNotFound:
		// 404 means the draft is already gone; destroy is idempotent.
		return nil
	default:
		return agentStatusErr("DELETE draft", status)
	}
}

func drain(resp *http.Response) {
	if resp == nil || resp.Body == nil {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	_ = resp.Body.Close()
}

// validDraftID requires the canonical UUID form the SPA embeds in
// the MIME envelope. The agent canonicalises the route UUID before
// comparing it with X-PHPanel-Draft-ID, so accepting alternate UUID
// spellings here would only fail after revealing the password.
func validDraftID(id string) bool {
	parsed, err := uuid.Parse(id)
	return err == nil && parsed != uuid.Nil && parsed.String() == id
}

func validIfMatch(rev string) bool {
	rev = strings.TrimSpace(rev)
	if rev == "" {
		return true
	}
	uv, uid, ok := strings.Cut(rev, ":")
	if !ok {
		return false
	}
	uvN, err := strconv.ParseUint(uv, 10, 32)
	if err != nil || uvN == 0 {
		return false
	}
	uidN, err := strconv.ParseUint(uid, 10, 32)
	return err == nil && uidN != 0
}

// normaliseHashes lowercases, validates (64 hex chars), and de-duplicates
// the attachment hashes so HEAD checks and PUT headers stay canonical.
func normaliseHashes(in []string) ([]string, error) {
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, h := range in {
		lower := strings.ToLower(strings.TrimSpace(h))
		if !isSHA256Hex(lower) {
			return nil, invalidArgs("Draft/set: invalid attachment hash")
		}
		if _, dup := seen[lower]; dup {
			continue
		}
		seen[lower] = struct{}{}
		out = append(out, lower)
		if len(out) > maxDraftAttachments {
			return nil, invalidArgs("Draft/set: too many attachment hashes")
		}
	}
	return out, nil
}

func decodeMimeBody(encoded string) ([]byte, error) {
	if len(encoded) > base64.StdEncoding.EncodedLen(maxDraftBodyBytes) {
		return nil, invalidArgs("Draft/set: draft body too large")
	}
	mime, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, invalidArgs("Draft/set: mime_body_base64 is not valid base64")
	}
	if len(mime) == 0 {
		return nil, invalidArgs("Draft/set: mime_body_base64 is empty")
	}
	if len(mime) > maxDraftBodyBytes {
		return nil, invalidArgs("Draft/set: draft body too large")
	}
	return mime, nil
}

func isSHA256Hex(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, r := range s {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

// ----- error mapping -----

var (
	errUnauthenticated  = errors.New("draftbridge: no authenticated session")
	errNoMailbox        = errors.New("draftbridge: session has no mailbox identity")
	errNotFound         = errors.New("draftbridge: draft not found")
	errRevisionConflict = errors.New("draftbridge: draft revision conflict")
	errAgentUnavailable = errors.New("draftbridge: agent unavailable")
)

type agentStatusError struct {
	op     string
	status int
}

func (e *agentStatusError) Error() string {
	return fmt.Sprintf("draftbridge: %s unexpected agent status %d", e.op, e.status)
}

func agentStatusErr(op string, status int) error {
	return &agentStatusError{op: op, status: status}
}

func agentRequestErr(op string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%w: %s: %w", errAgentUnavailable, op, err)
}

// mapErr converts internal errors into the wmhttp.Problem shapes the RPC
// dispatcher renders. *wmhttp.Problem values pass through unchanged.
func mapErr(err error) error {
	var p *wmhttp.Problem
	if errors.As(err, &p) {
		return p
	}
	var statusErr *agentStatusError
	if errors.As(err, &statusErr) {
		return mapAgentStatusErr(statusErr)
	}
	switch {
	case errors.Is(err, errUnauthenticated):
		return &wmhttp.Problem{
			Type:   "urn:phpanel:webmail:problem:unauthenticated",
			Title:  "unauthenticated",
			Status: http.StatusUnauthorized,
			Detail: "request has no active webmail session",
		}
	case errors.Is(err, session.ErrNotFound):
		return &wmhttp.Problem{
			Type:   "urn:phpanel:webmail:problem:unauthenticated",
			Title:  "unauthenticated",
			Status: http.StatusUnauthorized,
			Detail: "session expired",
		}
	case errors.Is(err, errNoMailbox):
		return &wmhttp.Problem{
			Type:   "urn:phpanel:webmail:problem:unauthenticated",
			Title:  "unauthenticated",
			Status: http.StatusUnauthorized,
			Detail: "session has no mailbox identity",
		}
	case errors.Is(err, errNotFound):
		return &wmhttp.Problem{
			Type:   "urn:phpanel:webmail:problem:notFound",
			Title:  "draft not found",
			Status: http.StatusNotFound,
		}
	case errors.Is(err, errRevisionConflict):
		return &wmhttp.Problem{
			Type:   "urn:phpanel:webmail:problem:conflict",
			Title:  "draft revision conflict",
			Status: http.StatusConflict,
			Detail: "the draft was modified elsewhere; reload before saving",
		}
	case errors.Is(err, errAgentUnavailable):
		return agentUnavailableProblem()
	default:
		return internalProblem(err.Error())
	}
}

func mapAgentStatusErr(err *agentStatusError) error {
	switch err.status {
	case http.StatusBadRequest:
		return invalidArgs("Draft request was rejected by the agent")
	case http.StatusRequestEntityTooLarge:
		return &wmhttp.Problem{
			Type:   wmhttp.ProblemRequestTooLarge,
			Title:  "draft body too large",
			Status: http.StatusRequestEntityTooLarge,
			Detail: "draft body exceeds the agent size limit",
		}
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusServiceUnavailable:
		return agentUnavailableProblem()
	default:
		if err.status >= http.StatusInternalServerError {
			return agentUnavailableProblem()
		}
		return internalProblem(err.Error())
	}
}

func agentUnavailableProblem() error {
	return &wmhttp.Problem{
		Type:   "urn:phpanel:webmail:problem:agentUnavailable",
		Title:  "agent unavailable",
		Status: http.StatusServiceUnavailable,
		Detail: "agent draft API is unavailable",
	}
}

func invalidArgs(detail string) error {
	return &wmhttp.Problem{
		Type:   wmhttp.ProblemInvalidArgs,
		Title:  "invalid arguments",
		Status: http.StatusBadRequest,
		Detail: detail,
	}
}

func internalProblem(detail string) error {
	return &wmhttp.Problem{
		Type:   wmhttp.ProblemInternal,
		Title:  "internal error",
		Status: http.StatusInternalServerError,
		Detail: detail,
	}
}
