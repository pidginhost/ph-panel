package methods

import (
	"context"
	"encoding/json"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/thread"
	wmhttp "github.com/pidginhost/ph-panel/apps/webmail/internal/http"
)

// ThreadGetIn is the JMAP-shape Thread/get arguments. Properties is
// accepted for forward compatibility -- the current handler returns
// the full {id, email_ids[]} shape unconditionally.
type ThreadGetIn struct {
	IDs        []string `json:"ids"`
	Properties []string `json:"properties"`
}

// ThreadGetOut is the JMAP-shape Thread/get response. NotFound is
// omitted intentionally per the plan note: ids that resolve to no
// thread in the user's visible mailboxes are silently dropped from
// the response rather than echoed back as errors.
type ThreadGetOut struct {
	List []ThreadGetEntry `json:"list"`
}

// ThreadGetEntry is the per-thread payload. EmailIDs are the
// canonical "m:<mailbox>:<uidvalidity>:<uid>" wire form so the SPA
// can hand them straight to Email/get for hydration.
type ThreadGetEntry struct {
	ID       string   `json:"id"`
	EmailIDs []string `json:"email_ids"`
}

// ThreadLookupResult is the per-id payload the ThreadLookup adapter
// returns. MailboxID + UIDValidity are required when Thread is
// non-empty: the handler refuses to emit a placeholder 0 uidvalidity,
// preventing a stale-mailbox-state ID from ever reaching the SPA.
//
// An empty MailboxID with a non-empty Thread signals a lookup bug;
// the handler treats it the same as "not found" and drops the entry.
type ThreadLookupResult struct {
	ID          string
	Thread      thread.Thread
	MailboxID   string
	UIDValidity uint32
}

// ThreadLookup is the narrow surface Thread/get consumes. The
// production adapter scans the session's mailboxes and returns the
// first match per thread id, alongside the mailbox the match came
// from. AccountID is forwarded so the adapter can enforce tenant
// scoping.
type ThreadLookup interface {
	LookupByIDs(ctx context.Context, accountID uuid.UUID, ids []string) ([]ThreadLookupResult, error)
}

// ThreadGet returns the Thread/get dispatcher handler. The handler
// rejects sessions without an accountID outright (uuid.Nil is a known
// tenant-scoping leak shape) and forwards the request to the
// ThreadLookup adapter. Empty id lists produce an empty list response
// rather than an error so the SPA can use Thread/get as a probe.
func ThreadGet(l ThreadLookup) wmhttp.Handler {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		s, ok := SessionFromContext(ctx)
		if !ok {
			return nil, notAuthenticatedProblem()
		}
		if s.EmailAccountID == uuid.Nil {
			return nil, internalProblem("session has no account id")
		}
		if l == nil {
			return nil, internalProblem("Thread/get is not wired")
		}
		var in ThreadGetIn
		if len(raw) > 0 && !looksLikeEmptyObject(raw) {
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, &wmhttp.Problem{
					Type:   wmhttp.ProblemInvalidArgs,
					Title:  "malformed Thread/get arguments",
					Status: 400,
					Detail: err.Error(),
				}
			}
		}
		out := ThreadGetOut{List: []ThreadGetEntry{}}
		if len(in.IDs) == 0 {
			return out, nil
		}
		requested := make(map[string]struct{}, len(in.IDs))
		for _, id := range in.IDs {
			if id == "" {
				continue
			}
			requested[id] = struct{}{}
		}
		results, err := l.LookupByIDs(ctx, s.EmailAccountID, in.IDs)
		if err != nil {
			return nil, internalProblem("could not look up threads")
		}
		for _, r := range results {
			id := r.ID
			if id == "" {
				id = r.Thread.ID
			}
			if id == "" {
				continue
			}
			if _, ok := requested[id]; !ok {
				continue
			}
			// Drop entries that violate the uidvalidity contract: a
			// non-empty thread without a known mailbox state would
			// produce stale m:<...>:0:<uid> ids that downstream
			// Email/get cannot disambiguate after a mailbox rebuild.
			if !isCanonicalMailboxID(r.MailboxID) || r.UIDValidity == 0 || len(r.Thread.EmailUIDs) == 0 {
				continue
			}
			emailIDs := make([]string, 0, len(r.Thread.EmailUIDs))
			for _, uid := range r.Thread.EmailUIDs {
				if uid == 0 {
					emailIDs = nil
					break
				}
				emailIDs = append(emailIDs, formatEmailID(r.MailboxID, r.UIDValidity, uid))
			}
			if len(emailIDs) == 0 {
				continue
			}
			out.List = append(out.List, ThreadGetEntry{
				ID:       id,
				EmailIDs: emailIDs,
			})
		}
		return out, nil
	}
}
