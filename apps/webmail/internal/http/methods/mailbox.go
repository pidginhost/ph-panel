package methods

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"strings"

	wmhttp "github.com/pidginhost/ph-panel/apps/webmail/internal/http"
)

// Mailbox is the wire shape Mailbox/get returns. ID is the path-safe
// slug the SPA uses in URLs (it never leaks the raw IMAP folder name,
// which can contain slashes and non-ASCII characters). Role normalises
// the special-use slugs the mail server reports.
type Mailbox struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Role       string `json:"role"`
	Total      uint32 `json:"total"`
	Unread     uint32 `json:"unread"`
	SpecialUse string `json:"special_use,omitempty"`
}

// MailboxLister returns the full mailbox list for the active session.
// The current handler has no filter or pagination: the SPA caches the
// result and re-fetches on Session/me or Mailbox/changes events.
type MailboxLister interface {
	ListMailboxes(ctx context.Context) ([]Mailbox, error)
}

// MailboxState returns the opaque state token Mailbox/changes compares
// against. The first implementation may return an empty token while the
// IMAP change-tracking source is not wired.
type MailboxState interface {
	CurrentState(ctx context.Context) (string, error)
}

// MailboxGetIn is the JMAP-shape argument for Mailbox/get. The current
// handler ignores ids and properties: the lister always returns every
// mailbox with every property. The wire shape is accepted so the
// dispatcher does not reject the call when the SPA passes the
// JMAP-standard arguments.
type MailboxGetIn struct {
	IDs        []string `json:"ids"`
	Properties []string `json:"properties"`
}

// MailboxGetOut is the JMAP-shape response for Mailbox/get. State is
// the same opaque token Mailbox/changes consumes; the SPA stores it on
// every Mailbox/get response so the next changes call can compute a
// delta.
type MailboxGetOut struct {
	List     []Mailbox `json:"list"`
	NotFound []string  `json:"not_found"`
	State    string    `json:"state"`
}

// MailboxChangesIn carries the prior state token. An empty SinceState
// means the caller has never synced before; the handler returns the
// current state and an empty change set in that case. A non-empty
// SinceState requires mailbox change tracking and triggers a
// notImplemented method-level problem until that is wired.
type MailboxChangesIn struct {
	SinceState     string `json:"since_state"`
	MaxChanges     uint32 `json:"max_changes"`
	CollapseChange bool   `json:"collapse_change"`
}

// MailboxChangesOut returns empty created / updated / destroyed sets plus
// the current state token. Full change tracking fills the diff sets from
// the IMAP CONDSTORE / NOTIFY stream.
type MailboxChangesOut struct {
	OldState       string   `json:"old_state"`
	NewState       string   `json:"new_state"`
	HasMoreChanges bool     `json:"has_more_changes"`
	Created        []string `json:"created"`
	Updated        []string `json:"updated"`
	Destroyed      []string `json:"destroyed"`
	UpdatedFolders []string `json:"updated_folders,omitempty"`
}

// notImplementedProblem is the marker the dispatcher surfaces when the
// SPA requests a method path the server cannot compute yet. The type
// field uses the spec-recommended "notImplemented" suffix so the SPA can
// branch on it without parsing the title text.
func notImplementedProblem(detail string) *wmhttp.Problem {
	return &wmhttp.Problem{
		Type:   "urn:phpanel:webmail:problem:notImplemented",
		Title:  "method not implemented",
		Status: 501,
		Detail: detail,
	}
}

// MailboxGet returns the Mailbox/get dispatcher handler. The handler
// always lists every mailbox -- the ids filter from the wire shape is
// accepted but ignored. The State token comes from the
// MailboxState surface, which mirrors the lister's current snapshot.
func MailboxGet(lister MailboxLister, state MailboxState) wmhttp.Handler {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		if _, ok := SessionFromContext(ctx); !ok {
			return nil, notAuthenticatedProblem()
		}
		if lister == nil {
			return nil, internalProblem("Mailbox/get is not wired")
		}
		var in MailboxGetIn
		if len(raw) > 0 && !looksLikeEmptyObject(raw) {
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, &wmhttp.Problem{
					Type:   wmhttp.ProblemInvalidArgs,
					Title:  "malformed Mailbox/get arguments",
					Status: 400,
					Detail: err.Error(),
				}
			}
		}
		// The current contract is unconditional: every Mailbox/get
		// returns the full list regardless of in.IDs. We still decode
		// the field so filtered reads can be added without a wire-shape
		// break.
		_ = in
		boxes, err := lister.ListMailboxes(ctx)
		if err != nil {
			return nil, internalProblem("could not list mailboxes")
		}
		if boxes == nil {
			boxes = []Mailbox{}
		}
		boxes = normalizeMailboxesForWire(boxes)
		out := MailboxGetOut{List: boxes, NotFound: []string{}}
		if state != nil {
			tok, err := state.CurrentState(ctx)
			if err != nil {
				return nil, internalProblem("could not read mailbox state")
			}
			out.State = tok
		}
		return out, nil
	}
}

// MailboxChanges returns the Mailbox/changes handler. It returns an empty
// diff when SinceState is empty (treating the call as a "what is the
// current token?" probe) and a notImplemented problem otherwise until
// mailbox change tracking is available.
func MailboxChanges(state MailboxState) wmhttp.Handler {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		if _, ok := SessionFromContext(ctx); !ok {
			return nil, notAuthenticatedProblem()
		}
		if state == nil {
			return nil, internalProblem("Mailbox/changes is not wired")
		}
		var in MailboxChangesIn
		if len(raw) > 0 && !looksLikeEmptyObject(raw) {
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, &wmhttp.Problem{
					Type:   wmhttp.ProblemInvalidArgs,
					Title:  "malformed Mailbox/changes arguments",
					Status: 400,
					Detail: err.Error(),
				}
			}
		}
		if strings.TrimSpace(in.SinceState) != "" {
			// TODO(Phase 2): when since_state == current state, return an empty
			// delta instead of notImplemented so steady-state polling does not
			// degrade into a full refresh. Real change-tracking arrives with
			// CONDSTORE/NOTIFY in Phase 2.
			return nil, notImplementedProblem("Mailbox/changes since a prior state requires mailbox change tracking")
		}
		current, err := state.CurrentState(ctx)
		if err != nil {
			return nil, internalProblem("could not read mailbox state")
		}
		return MailboxChangesOut{
			OldState:  "",
			NewState:  current,
			Created:   []string{},
			Updated:   []string{},
			Destroyed: []string{},
		}, nil
	}
}

// MailboxSlug computes the path-safe slug Mailbox/get returns as the
// mailbox id. The slug is "mbox-" plus the first 12 chars of the
// base64url-encoded sha256 of the raw IMAP folder name. We never expose
// the raw folder name in routing because IMAP folder names can contain
// '/', non-ASCII characters, and other tokens that would force the SPA
// to URL-escape every navigation event.
func MailboxSlug(rawName string) string {
	sum := sha256.Sum256([]byte(rawName))
	digest := base64.RawURLEncoding.EncodeToString(sum[:])
	if len(digest) > 12 {
		digest = digest[:12]
	}
	return "mbox-" + digest
}

func normalizeMailboxesForWire(boxes []Mailbox) []Mailbox {
	out := make([]Mailbox, len(boxes))
	for i, box := range boxes {
		box.ID = normalizeMailboxID(box.ID, box.Name)
		box.Role = normalizeMailboxRole(box.Role, box.SpecialUse)
		out[i] = box
	}
	return out
}

func normalizeMailboxID(id, name string) string {
	if isCanonicalMailboxID(id) {
		return id
	}
	return MailboxSlug(name)
}

func isCanonicalMailboxID(id string) bool {
	if !strings.HasPrefix(id, "mbox-") || len(id) <= len("mbox-") {
		return false
	}
	for _, r := range id[len("mbox-"):] {
		if r == '-' || r == '_' ||
			(r >= 'a' && r <= 'z') ||
			(r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') {
			continue
		}
		return false
	}
	return true
}

func normalizeMailboxRole(role, specialUse string) string {
	role = strings.ToLower(strings.TrimSpace(role))
	if isKnownMailboxRole(role) {
		return role
	}
	specialUse = strings.ToLower(strings.TrimSpace(specialUse))
	if isKnownMailboxRole(specialUse) {
		return specialUse
	}
	return "other"
}

func isKnownMailboxRole(role string) bool {
	switch role {
	case "inbox", "sent", "drafts", "trash", "archive", "junk", "other":
		return true
	default:
		return false
	}
}

// looksLikeEmptyObject reports whether raw is the literal "{}" with
// optional whitespace. The dispatcher always hands us a non-empty
// object (it rejects scalars and arrays in resolveRefs), but JSON
// allows extra whitespace, and decoding "{}" through Unmarshal sets
// every field to its zero value -- exactly what the no-args methods
// want. Treating "{}" as a fast path keeps the decode-error branch
// reserved for genuine malformed args.
func looksLikeEmptyObject(raw json.RawMessage) bool {
	stripped := strings.TrimSpace(string(raw))
	return stripped == "{}"
}
