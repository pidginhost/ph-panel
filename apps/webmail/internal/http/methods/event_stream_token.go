// EventStreamToken/create — Phase 3 RPC that mints an AEAD-sealed
// token authorizing the SPA's EventSource("/api/events?...") for one
// session + mailbox. Native EventSource cannot set headers, so this
// is the only safe way to authorize that endpoint without putting
// the CSRF cookie value or session id in the URL.
//
// The RPC requires the existing session cookie + X-CSRF-Token header
// per the standard /api/rpc gate; the mailbox id is validated to
// resolve for the session's email_account_id. The token itself
// expires in 120 s; the SPA mints a new one whenever EventSource
// surfaces a permanent disconnect.

package methods

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/google/uuid"

	wmhttp "github.com/pidginhost/ph-panel/apps/webmail/internal/http"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/push"
)

// EventStreamTokenCreateIn carries the mailbox the SPA wants to
// stream events for.
type EventStreamTokenCreateIn struct {
	MailboxID string `json:"mailbox_id"`
}

// EventStreamTokenCreateOut returns the opaque base64url token + an
// absolute expiry the SPA uses to schedule the next mint.
type EventStreamTokenCreateOut struct {
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expires_at"`
}

// StreamTokenMinter is the narrow seam EventStreamToken/create
// consumes; production wires *push.StreamTokenSealer.
type StreamTokenMinter interface {
	Mint(claims push.StreamClaims) (string, error)
}

// EventStreamTokenCreate returns the EventStreamToken/create
// dispatcher handler.
func EventStreamTokenCreate(minter StreamTokenMinter, mailboxes MailboxLister) wmhttp.Handler {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		s, ok := SessionFromContext(ctx)
		if !ok {
			return nil, notAuthenticatedProblem()
		}
		if s.EmailAccountID == uuid.Nil {
			return nil, internalProblem("session has no account id")
		}
		if minter == nil {
			return nil, internalProblem("EventStreamToken/create is not wired")
		}
		if mailboxes == nil {
			return nil, internalProblem("EventStreamToken/create is not wired")
		}
		var in EventStreamTokenCreateIn
		if len(raw) > 0 && !looksLikeEmptyObject(raw) {
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, &wmhttp.Problem{
					Type:   wmhttp.ProblemInvalidArgs,
					Title:  "malformed EventStreamToken/create arguments",
					Status: 400,
					Detail: err.Error(),
				}
			}
		}
		mailbox := strings.TrimSpace(in.MailboxID)
		if mailbox == "" {
			return nil, &wmhttp.Problem{
				Type:   wmhttp.ProblemInvalidArgs,
				Title:  "EventStreamToken/create requires mailbox_id",
				Status: 400,
			}
		}
		if !isCanonicalMailboxID(mailbox) {
			return nil, &wmhttp.Problem{
				Type:   wmhttp.ProblemInvalidArgs,
				Title:  "EventStreamToken/create requires a canonical mailbox id",
				Status: 400,
			}
		}
		known, err := mailboxIDExists(ctx, mailboxes, mailbox)
		if err != nil {
			return nil, internalProblem("EventStreamToken/create: could not list mailboxes")
		}
		if !known {
			return nil, &wmhttp.Problem{
				Type:   wmhttp.ProblemInvalidArgs,
				Title:  "EventStreamToken/create requires a known mailbox id",
				Status: 400,
			}
		}
		expiresAt := time.Now().UTC().Add(push.EventStreamTokenTTL)
		claims := push.StreamClaims{
			SessionID:      s.ID,
			EmailAccountID: s.EmailAccountID,
			MailboxID:      mailbox,
			Exp:            expiresAt,
		}
		token, err := minter.Mint(claims)
		if err != nil {
			return nil, internalProblem("EventStreamToken/create: mint failed")
		}
		return EventStreamTokenCreateOut{
			Token:     token,
			ExpiresAt: expiresAt,
		}, nil
	}
}

func mailboxIDExists(ctx context.Context, mailboxes MailboxLister, mailboxID string) (bool, error) {
	boxes, err := mailboxes.ListMailboxes(ctx)
	if err != nil {
		return false, err
	}
	for _, box := range normalizeMailboxesForWire(boxes) {
		if box.ID == mailboxID {
			return true, nil
		}
	}
	return false, nil
}
