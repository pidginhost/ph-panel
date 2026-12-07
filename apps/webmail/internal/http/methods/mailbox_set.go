package methods

import (
	"context"
	"encoding/json"
	"errors"

	wmhttp "github.com/pidginhost/ph-panel/apps/webmail/internal/http"
)

// Mailbox-management errors. The MailboxManager (the adapter that talks
// IMAP) returns these so the handler can map a failure to a stable
// per-id problem type without parsing IMAP error text.
var (
	// ErrMailboxNotFound is returned when an update/destroy slug does
	// not resolve to a known folder for the session.
	ErrMailboxNotFound = errors.New("methods: mailbox not found")
	// ErrMailboxProtected is returned when the target is a special-use
	// folder (INBOX / Sent / Drafts / Trash / Junk) that must not be
	// renamed or deleted from the webmail UI.
	ErrMailboxProtected = errors.New("methods: mailbox is protected")
	// ErrMailboxNameInvalid is returned when a create/rename name is
	// empty or contains the server hierarchy delimiter.
	ErrMailboxNameInvalid = errors.New("methods: invalid mailbox name")
)

// MailboxManager is the narrow surface Mailbox/set consumes. The
// adapter resolves slug <-> raw IMAP name, joins a parent path with the
// server hierarchy delimiter on create, preserves the parent path on
// rename, and guards special-use folders. Each method maps to a single
// IMAP folder command.
type MailboxManager interface {
	CreateMailbox(ctx context.Context, name, parentID string) (Mailbox, error)
	RenameMailbox(ctx context.Context, id, newName string) (Mailbox, error)
	DestroyMailbox(ctx context.Context, id string) error
}

// MailboxCreate is one entry in the Mailbox/set create map. Name is the
// leaf display name (no hierarchy delimiter); ParentID is the slug of
// the parent folder, or empty for a top-level folder.
type MailboxCreate struct {
	Name     string `json:"name"`
	ParentID string `json:"parent_id"`
}

// MailboxUpdate is one entry in the Mailbox/set update map. Only the
// leaf name may change; the folder keeps its place in the hierarchy.
type MailboxUpdate struct {
	Name string `json:"name"`
}

// MailboxSetIn is the JMAP-shape Mailbox/set arguments. Create is keyed
// by a client-chosen temporary id echoed back under created; Update is
// keyed by mailbox slug; Destroy carries slugs to delete.
type MailboxSetIn struct {
	Create  map[string]MailboxCreate `json:"create"`
	Update  map[string]MailboxUpdate `json:"update"`
	Destroy []string                 `json:"destroy"`
}

// MailboxSetOut is the JMAP-shape Mailbox/set response. Created and
// Updated carry the resulting mailbox (with its computed slug) so the
// SPA can drop the row into its cache without a full refetch; the Not*
// maps carry the per-id failure reason.
type MailboxSetOut struct {
	Created      map[string]Mailbox        `json:"created"`
	NotCreated   map[string]map[string]any `json:"not_created"`
	Updated      map[string]Mailbox        `json:"updated"`
	NotUpdated   map[string]map[string]any `json:"not_updated"`
	Destroyed    []string                  `json:"destroyed"`
	NotDestroyed map[string]map[string]any `json:"not_destroyed"`
}

// MailboxSet returns the Mailbox/set dispatcher handler. Each subop is
// processed independently: a failed create does not stop the next, and
// the failing id lands in the matching Not* map with a stable type.
func MailboxSet(mgr MailboxManager) wmhttp.Handler {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		if _, ok := SessionFromContext(ctx); !ok {
			return nil, notAuthenticatedProblem()
		}
		if mgr == nil {
			return nil, internalProblem("Mailbox/set is not wired")
		}
		var in MailboxSetIn
		if len(raw) > 0 && !looksLikeEmptyObject(raw) {
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, &wmhttp.Problem{
					Type:   wmhttp.ProblemInvalidArgs,
					Title:  "malformed Mailbox/set arguments",
					Status: 400,
					Detail: err.Error(),
				}
			}
		}
		out := MailboxSetOut{
			Created:      map[string]Mailbox{},
			NotCreated:   map[string]map[string]any{},
			Updated:      map[string]Mailbox{},
			NotUpdated:   map[string]map[string]any{},
			Destroyed:    []string{},
			NotDestroyed: map[string]map[string]any{},
		}

		for _, tempID := range sortedKeys(in.Create) {
			spec := in.Create[tempID]
			box, err := mgr.CreateMailbox(ctx, spec.Name, spec.ParentID)
			if err != nil {
				out.NotCreated[tempID] = mailboxProblem(err)
				continue
			}
			out.Created[tempID] = box
		}

		for _, id := range sortedKeys(in.Update) {
			box, err := mgr.RenameMailbox(ctx, id, in.Update[id].Name)
			if err != nil {
				out.NotUpdated[id] = mailboxProblem(err)
				continue
			}
			out.Updated[id] = box
		}

		for _, id := range in.Destroy {
			if err := mgr.DestroyMailbox(ctx, id); err != nil {
				out.NotDestroyed[id] = mailboxProblem(err)
				continue
			}
			out.Destroyed = append(out.Destroyed, id)
		}

		return out, nil
	}
}

// mailboxProblem maps a MailboxManager error to a stable per-id problem.
// object. Sentinel errors get a specific type; anything else is an
// opaque server error so an IMAP message never leaks to the client.
func mailboxProblem(err error) map[string]any {
	switch {
	case errors.Is(err, ErrMailboxNotFound):
		return map[string]any{"type": "notFound"}
	case errors.Is(err, ErrMailboxProtected):
		return map[string]any{"type": "forbidden", "detail": "this folder cannot be changed"}
	case errors.Is(err, ErrMailboxNameInvalid):
		return map[string]any{"type": "invalidName", "detail": "the folder name is empty or contains a path separator"}
	default:
		return map[string]any{"type": "serverError"}
	}
}
