package methods

import (
	"context"
	"encoding/json"
	"errors"
	"mime"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	maildom "github.com/pidginhost/ph-panel/apps/webmail/internal/domain/mail"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/thread"
	wmhttp "github.com/pidginhost/ph-panel/apps/webmail/internal/http"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/mailaddr"
)

// emailIDPrefix is the leading marker every Email/* identifier carries.
// The wire shape is "m:<mailbox_id>:<uidvalidity>:<uid>". Keeping the
// prefix in a single constant lets parseFullEmailID and formatEmailID
// stay in lockstep -- a future rename only has to touch this file.
const emailIDPrefix = "m:"

// Operator names the boolean combinator at a filter tree node.
//
// JMAP §4.4.1 keeps terminal conditions and boolean operators in two
// distinct shapes (FilterCondition vs FilterOperator). The webmail
// wire collapses them into a single Filter struct that carries either
// terminal fields or a Conditions slice + Operator. validateFilter
// enforces the mutual exclusion at the API boundary.
type Operator string

const (
	OperatorAND Operator = "AND"
	OperatorOR  Operator = "OR"
	OperatorNOT Operator = "NOT"
)

// Phase 2 filter limits. Exported so validateFilter tests can assert
// the boundary conditions instead of hard-coding magic numbers.
const (
	// MaxFilterDepth caps recursion through Filter.Conditions so a
	// pathological client cannot OOM the validator. Eight levels
	// is plenty for "free-text OR + chips AND + saved-search wrap".
	MaxFilterDepth = 8

	// MaxFilterNodes caps the total nodes (terminal + operator)
	// across the filter tree. Pairs with MaxFilterDepth to bound
	// validator work without leaning on depth alone.
	MaxFilterNodes = 64

	// MaxSearchTermBytes caps the length of any single search-term
	// string (from/to/cc/bcc/subject/body/text). Past this length
	// IMAP servers tend to error or truncate inconsistently; the
	// API rejects the call instead.
	MaxSearchTermBytes = 512

	// MaxSearchMatches caps the candidate UID set returned by the
	// pre-attachment IMAP SEARCH for filtered queries. Past this,
	// Email/query returns an invalid-arguments problem telling the
	// caller to narrow the filter, so EmailQueryOut.Total stays
	// safely under uint32.
	MaxSearchMatches = 100000
)

const (
	emailQueryDefaultLimit = 50
	emailQueryMaxLimit     = 200

	// SearchErrorTooManyMatches is the stable problem detail returned
	// when a filtered Email/query exceeds MaxSearchMatches.
	SearchErrorTooManyMatches = "too_many_search_matches"
)

// ErrTooManySearchMatches lets adapters signal the MaxSearchMatches
// guard without depending on HTTP problem types.
var ErrTooManySearchMatches = errors.New(SearchErrorTooManyMatches)

// ClampEmailQueryLimit applies the Email/query default and ceiling used
// by both the handler and direct adapter tests.
func ClampEmailQueryLimit(limit uint32) uint32 {
	if limit == 0 || limit > emailQueryMaxLimit {
		return emailQueryDefaultLimit
	}
	return limit
}

// Filter is the EmailQueryIn filter argument. Terminal fields and
// the (Operator + Conditions) pair are mutually exclusive at any
// given node except root has_attachment, which is a whole-result
// post-filter. validateFilter is the single source of truth for that
// rule.
//
// JSON field naming: filter fields are optional on the wire. The
// Email/query handler still requires filter.in_mailbox on the root
// node, while nested filter conditions can omit it.
type Filter struct {
	InMailbox     string     `json:"in_mailbox,omitempty"`
	Text          string     `json:"text,omitempty"`
	From          string     `json:"from,omitempty"`
	To            string     `json:"to,omitempty"`
	Cc            string     `json:"cc,omitempty"`
	Bcc           string     `json:"bcc,omitempty"`
	Subject       string     `json:"subject,omitempty"`
	Body          string     `json:"body,omitempty"`
	HasAttachment *bool      `json:"has_attachment,omitempty"`
	Before        *time.Time `json:"before,omitempty"`
	After         *time.Time `json:"after,omitempty"`
	Operator      Operator   `json:"operator,omitempty"`
	Conditions    []Filter   `json:"conditions,omitempty"`
}

// EmailQueryIn mirrors the JMAP-shape Email/query arguments. Limit is
// clamped server-side to a default + ceiling so unbounded scrolls don't
// drag the whole mailbox into a single response.
type EmailQueryIn struct {
	Filter Filter `json:"filter"`
	Sort   []struct {
		Property    string `json:"property"`
		IsAscending bool   `json:"is_ascending"`
	} `json:"sort"`
	Position        uint32 `json:"position"`
	Limit           uint32 `json:"limit"`
	CollapseThreads bool   `json:"collapse_threads"`
}

// EmailQueryOut is the JMAP-shape Email/query response. ThreadIDs is
// populated only when CollapseThreads=true; the SPA uses it to hydrate
// thread headers in a follow-up Thread/get call.
type EmailQueryOut struct {
	IDs       []string `json:"ids"`
	ThreadIDs []string `json:"thread_ids,omitempty"`
	State     string   `json:"state"`
	Total     uint32   `json:"total"`
}

// EmailQuerier is the narrow surface Email/query consumes. Query
// returns the flat list of email IDs for non-collapsed reads;
// ListHeadersForThreading returns the full mailbox header set so the
// JWZ algorithm can group every UID, not just the visible page. The
// caller is expected to enforce tenant scoping inside these methods --
// the handler only forwards the accountID stamped onto the session.
type EmailQuerier interface {
	Query(ctx context.Context, accountID uuid.UUID, in EmailQueryIn) (EmailQueryOut, error)
	// SearchMatches returns the full UID set matching the filter in the
	// requested mailbox, unpaged, so the collapsed read can decide which
	// threads contain a hit. It enforces the same MaxSearchMatches
	// ceiling as Query and signals ErrTooManySearchMatches when exceeded.
	SearchMatches(ctx context.Context, accountID uuid.UUID, in EmailQueryIn) ([]uint32, error)
	ListHeadersForThreading(ctx context.Context, accountID uuid.UUID, mailboxID string) ([]maildom.Header, error)
	MailboxUIDValidity(ctx context.Context, accountID uuid.UUID, mailboxID string) (uint32, error)
	StateToken(ctx context.Context, accountID uuid.UUID, mailboxID string) (string, error)
}

// EmailQuery returns the dispatcher handler for Email/query. The
// returned function authenticates the request via SessionFromContext,
// rejects uuid.Nil accountIDs explicitly (tenant scoping leak guard),
// and either runs a flat query or a JWZ-threaded query depending on
// in.CollapseThreads. The thread.Cache short-circuits repeat
// collapsed reads while the mailbox state token is unchanged.
func EmailQuery(q EmailQuerier, cache *thread.Cache) wmhttp.Handler {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		s, ok := SessionFromContext(ctx)
		if !ok {
			return nil, notAuthenticatedProblem()
		}
		if s.EmailAccountID == uuid.Nil {
			return nil, internalProblem("session has no account id")
		}
		if q == nil {
			return nil, internalProblem("Email/query is not wired")
		}
		if cache == nil {
			return nil, internalProblem("Email/query is not wired")
		}
		var in EmailQueryIn
		if len(raw) > 0 && !looksLikeEmptyObject(raw) {
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, &wmhttp.Problem{
					Type:   wmhttp.ProblemInvalidArgs,
					Title:  "malformed Email/query arguments",
					Status: 400,
					Detail: err.Error(),
				}
			}
		}
		if err := validateFilter(in.Filter); err != nil {
			return nil, emailQueryFilterProblem(err)
		}
		if !isCanonicalMailboxID(in.Filter.InMailbox) {
			return nil, &wmhttp.Problem{
				Type:   wmhttp.ProblemInvalidArgs,
				Title:  "Email/query requires a canonical mailbox id",
				Status: 400,
			}
		}
		if detail := validateEmailSort(in); detail != "" {
			return nil, &wmhttp.Problem{
				Type:   wmhttp.ProblemInvalidArgs,
				Title:  "Email/query sort is invalid",
				Status: 400,
				Detail: detail,
			}
		}
		in.Limit = ClampEmailQueryLimit(in.Limit)
		state, err := q.StateToken(ctx, s.EmailAccountID, in.Filter.InMailbox)
		if err != nil {
			return nil, internalProblem("could not read mailbox state")
		}
		if strings.TrimSpace(state) == "" {
			return nil, internalProblem("mailbox state unavailable")
		}
		if !in.CollapseThreads {
			out, err := q.Query(ctx, s.EmailAccountID, in)
			if err != nil {
				if errors.Is(err, ErrTooManySearchMatches) {
					return nil, emailQueryTooManySearchMatchesProblem()
				}
				return nil, internalProblem("could not query mailbox")
			}
			if out.IDs == nil {
				out.IDs = []string{}
			}
			for _, id := range out.IDs {
				if !emailIDBelongsToMailbox(id, in.Filter.InMailbox) {
					return nil, internalProblem("query returned malformed email id")
				}
			}
			out.State = state
			return out, nil
		}
		// A collapsed read carrying a search filter threads only the
		// matched result set: the matched UID set decides which threads
		// qualify and which message represents each. A plain folder
		// view (no filter) threads the whole mailbox and caches it.
		filtered := emailQueryHasCollapsedFilter(in)
		uidvalidity, err := q.MailboxUIDValidity(ctx, s.EmailAccountID, in.Filter.InMailbox)
		if err != nil {
			return nil, internalProblem("could not read mailbox uidvalidity")
		}
		if uidvalidity == 0 {
			return nil, internalProblem("mailbox uidvalidity unavailable")
		}
		var threads []thread.Thread
		if filtered {
			matched, err := q.SearchMatches(ctx, s.EmailAccountID, in)
			if err != nil {
				if errors.Is(err, ErrTooManySearchMatches) {
					return nil, emailQueryTooManySearchMatchesProblem()
				}
				return nil, internalProblem("could not search mailbox")
			}
			if len(matched) == 0 {
				return EmailQueryOut{IDs: []string{}, ThreadIDs: []string{}, State: state, Total: 0}, nil
			}
			headers, err := q.ListHeadersForThreading(ctx, s.EmailAccountID, in.Filter.InMailbox)
			if err != nil {
				return nil, internalProblem("could not load mailbox headers")
			}
			built, err := thread.BuildThreadsContext(ctx, in.Filter.InMailbox, uidvalidity, headers)
			if err != nil {
				return nil, internalProblem("could not build mailbox threads")
			}
			threads, err = collapseFilteredThreads(ctx, built, headers, matched, in)
			if err != nil {
				return nil, internalProblem("could not collapse search threads")
			}
		} else {
			key := thread.CacheKey{
				AccountID: s.EmailAccountID.String(),
				MailboxID: threadCacheMailboxKey(s.EmailAccountID, in.Filter.InMailbox),
				StateTok:  collapsedThreadCacheState(state, in),
			}
			cached, hit := cache.Get(key)
			if hit {
				threads = cached
			} else {
				headers, err := q.ListHeadersForThreading(ctx, s.EmailAccountID, in.Filter.InMailbox)
				if err != nil {
					return nil, internalProblem("could not load mailbox headers")
				}
				threads, err = thread.BuildThreadsContext(ctx, in.Filter.InMailbox, uidvalidity, headers)
				if err != nil {
					return nil, internalProblem("could not build mailbox threads")
				}
				threads, err = sortCollapsedThreads(ctx, threads, headers, in)
				if err != nil {
					return nil, internalProblem("could not sort mailbox threads")
				}
				cache.Put(key, threads)
			}
		}
		ids := make([]string, 0, len(threads))
		tids := make([]string, 0, len(threads))
		// #nosec G115 -- len(ids) bounded by in.Limit (uint32) above.
		for i := int(in.Position); i < len(threads) && uint32(len(ids)) < in.Limit; i++ {
			if len(threads[i].EmailUIDs) == 0 {
				continue
			}
			rootUID := threads[i].EmailUIDs[0]
			if rootUID == 0 {
				return nil, internalProblem("thread contained invalid uid")
			}
			ids = append(ids, formatEmailID(in.Filter.InMailbox, uidvalidity, rootUID))
			tids = append(tids, threads[i].ID)
		}
		return EmailQueryOut{
			IDs:       ids,
			ThreadIDs: tids,
			State:     state,
			// #nosec G115 -- mailbox thread count realistically far below uint32 max.
			Total: uint32(len(threads)),
		}, nil
	}
}

func emailQueryTooManySearchMatchesProblem() *wmhttp.Problem {
	return &wmhttp.Problem{
		Type:   wmhttp.ProblemInvalidArgs,
		Title:  "Email/query search is too broad",
		Status: 400,
		Detail: SearchErrorTooManyMatches,
	}
}

func emailQueryFilterProblem(err error) *wmhttp.Problem {
	detail := err.Error()
	if ferr, ok := AsFilterValidationError(err); ok {
		detail = ferr.Code
		if ferr.Detail != "" {
			detail += ": " + ferr.Detail
		}
	}
	return &wmhttp.Problem{
		Type:   wmhttp.ProblemInvalidArgs,
		Title:  "Email/query filter is invalid",
		Status: 400,
		Detail: detail,
	}
}

// EmailGetIn is the JMAP-shape Email/get arguments. Properties is
// passed through to the fetcher so the backend can short-circuit
// expensive body-fetches when the caller only asked for headers.
type EmailGetIn struct {
	IDs        []string `json:"ids"`
	Properties []string `json:"properties"`
}

// EmailGetOut is the JMAP-shape Email/get response. NotFound carries
// every id that failed to parse OR that the fetcher refused; per the
// JMAP spec, missing ids are not an error -- they land in not_found.
type EmailGetOut struct {
	List     []map[string]any `json:"list"`
	NotFound []string         `json:"not_found"`
	State    string           `json:"state"`
}

// EmailAttachment is one entry of an Email/get message's "attachments"
// list. PartID is the 1-based MIME leaf index the download route takes;
// Name and Type are the sender's declared filename and media type, so
// the SPA renders them as text only. DownloadURL is the same-origin path
// that serves the part as a forced download.
type EmailAttachment struct {
	PartID      string `json:"part_id"`
	Name        string `json:"name"`
	Type        string `json:"type"`
	Size        int64  `json:"size"`
	DownloadURL string `json:"download_url"`
}

// EmailFetcher fetches one message at a time, addressed by mailbox +
// uid + uidvalidity. The accountID is forwarded for tenant scoping
// inside the production adapter. StateToken returns the same opaque
// state token Email/query emits, so the SPA can pair the two calls.
type EmailFetcher interface {
	FetchMessage(ctx context.Context, accountID uuid.UUID, mailboxID string, uid, uidvalidity uint32, properties []string) (map[string]any, error)
	StateToken(ctx context.Context, accountID uuid.UUID, mailboxID string) (string, error)
}

// EmailGet returns the Email/get dispatcher handler. Each id is
// parsed independently; invalid ids and fetch failures both land in
// not_found, never as a method-level problem. The State token is the
// one belonging to the LAST successfully fetched mailbox -- the SPA
// cross-checks it against the Email/query state to detect stale
// pages.
func EmailGet(f EmailFetcher) wmhttp.Handler {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		s, ok := SessionFromContext(ctx)
		if !ok {
			return nil, notAuthenticatedProblem()
		}
		if s.EmailAccountID == uuid.Nil {
			return nil, internalProblem("session has no account id")
		}
		if f == nil {
			return nil, internalProblem("Email/get is not wired")
		}
		var in EmailGetIn
		if len(raw) > 0 && !looksLikeEmptyObject(raw) {
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, &wmhttp.Problem{
					Type:   wmhttp.ProblemInvalidArgs,
					Title:  "malformed Email/get arguments",
					Status: 400,
					Detail: err.Error(),
				}
			}
		}
		out := EmailGetOut{List: []map[string]any{}, NotFound: []string{}}
		var lastMailbox string
		for _, id := range in.IDs {
			mb, uidvalidity, uid, ok := parseFullEmailID(id)
			if !ok {
				out.NotFound = append(out.NotFound, id)
				continue
			}
			msg, err := f.FetchMessage(ctx, s.EmailAccountID, mb, uid, uidvalidity, in.Properties)
			if err != nil {
				out.NotFound = append(out.NotFound, id)
				continue
			}
			out.List = append(out.List, msg)
			lastMailbox = mb
		}
		if lastMailbox != "" {
			tok, err := f.StateToken(ctx, s.EmailAccountID, lastMailbox)
			if err != nil {
				return nil, internalProblem("could not read mailbox state")
			}
			if strings.TrimSpace(tok) == "" {
				return nil, internalProblem("mailbox state unavailable")
			}
			out.State = tok
		}
		return out, nil
	}
}

// EmailSetIn is the JMAP-shape Email/set arguments. Update is keyed
// by emailID; the patch is a sparse map with "keywords" (flag toggles)
// and "mailbox_ids" (the move target). Destroy carries ids to delete.
type EmailSetIn struct {
	Update  map[string]map[string]any `json:"update"`
	Destroy []string                  `json:"destroy"`
}

// EmailSetOut is the JMAP-shape Email/set response. Each list +
// problem-map pair keeps the per-id success/failure split the SPA
// renders inline in the message list.
type EmailSetOut struct {
	Updated      []string                  `json:"updated"`
	NotUpdated   map[string]map[string]any `json:"not_updated"`
	Destroyed    []string                  `json:"destroyed"`
	NotDestroyed map[string]map[string]any `json:"not_destroyed"`
}

// EmailFlagger is the narrow surface Email/set consumes. Each method
// addresses a single message by (accountID, mailbox, uid); the
// dispatcher uses these to compose flag toggles, moves, and deletes.
type EmailFlagger interface {
	SetFlag(ctx context.Context, accountID uuid.UUID, mailboxID string, uid, uidvalidity uint32, flag string, value bool) error
	Move(ctx context.Context, accountID uuid.UUID, fromMailbox string, uid, uidvalidity uint32, toMailbox string) error
	Delete(ctx context.Context, accountID uuid.UUID, mailboxID string, uid, uidvalidity uint32, permanent bool) error
}

// EmailSet returns the Email/set dispatcher handler. Each subop is
// processed independently: a flag flip that fails on one id does not
// stop the next. Panic recovery wraps every iteration so a broken
// flagger cannot tear down the whole batch -- the panicking id lands
// in not_updated / not_destroyed with a generic detail message.
func EmailSet(f EmailFlagger) wmhttp.Handler {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		s, ok := SessionFromContext(ctx)
		if !ok {
			return nil, notAuthenticatedProblem()
		}
		if s.EmailAccountID == uuid.Nil {
			return nil, internalProblem("session has no account id")
		}
		if f == nil {
			return nil, internalProblem("Email/set is not wired")
		}
		var in EmailSetIn
		if len(raw) > 0 && !looksLikeEmptyObject(raw) {
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, &wmhttp.Problem{
					Type:   wmhttp.ProblemInvalidArgs,
					Title:  "malformed Email/set arguments",
					Status: 400,
					Detail: err.Error(),
				}
			}
		}
		out := EmailSetOut{
			Updated:      []string{},
			NotUpdated:   map[string]map[string]any{},
			Destroyed:    []string{},
			NotDestroyed: map[string]map[string]any{},
		}
		updateIDs := sortedKeys(in.Update)
		for _, id := range updateIDs {
			patch := in.Update[id]
			ok := applyEmailUpdate(ctx, f, s.EmailAccountID, id, patch, out.NotUpdated)
			if ok {
				out.Updated = append(out.Updated, id)
			}
		}
		for _, id := range in.Destroy {
			ok := applyEmailDestroy(ctx, f, s.EmailAccountID, id, out.NotDestroyed)
			if ok {
				out.Destroyed = append(out.Destroyed, id)
			}
		}
		return out, nil
	}
}

// applyEmailUpdate runs the flag toggles and (optional) move for one
// id and records any per-id failure in notUpdated. Returns true when
// every requested subop succeeded so EmailSet can append the id to
// Updated. The defer/recover keeps a flagger panic from killing the
// whole batch.
func applyEmailUpdate(ctx context.Context, f EmailFlagger, accountID uuid.UUID, id string, patch map[string]any, notUpdated map[string]map[string]any) (ok bool) {
	defer func() {
		if r := recover(); r != nil {
			notUpdated[id] = map[string]any{
				"type": "internalError",
			}
			ok = false
		}
	}()
	plan, valid := validateEmailUpdatePatch(id, patch, notUpdated)
	if !valid {
		return false
	}
	for _, flag := range plan.flags {
		if err := f.SetFlag(ctx, accountID, plan.mailboxID, plan.uid, plan.uidvalidity, flag.name, flag.value); err != nil {
			notUpdated[id] = map[string]any{
				"type":   "imapError",
				"detail": err.Error(),
			}
			return false
		}
	}
	if plan.hasMove {
		if err := f.Move(ctx, accountID, plan.mailboxID, plan.uid, plan.uidvalidity, plan.targetMailbox); err != nil {
			notUpdated[id] = map[string]any{
				"type":   "imapError",
				"detail": err.Error(),
			}
			return false
		}
	}
	return true
}

type emailUpdatePatchPlan struct {
	mailboxID     string
	uidvalidity   uint32
	uid           uint32
	flags         []emailFlagPatch
	targetMailbox string
	hasMove       bool
}

type emailFlagPatch struct {
	name  string
	value bool
}

func validateEmailUpdatePatch(id string, patch map[string]any, notUpdated map[string]map[string]any) (emailUpdatePatchPlan, bool) {
	mb, uidvalidity, uid, parseOK := parseFullEmailID(id)
	if !parseOK {
		notUpdated[id] = map[string]any{"type": "invalidId"}
		return emailUpdatePatchPlan{}, false
	}
	plan := emailUpdatePatchPlan{
		mailboxID:   mb,
		uidvalidity: uidvalidity,
		uid:         uid,
	}
	for _, key := range sortedKeys(patch) {
		if key != "keywords" && key != "mailbox_ids" {
			notUpdated[id] = map[string]any{
				"type":   "invalidPatch",
				"detail": "unsupported patch key: " + key,
			}
			return emailUpdatePatchPlan{}, false
		}
	}
	if rawFlags, hasFlags := patch["keywords"]; hasFlags {
		flags, ok := rawFlags.(map[string]any)
		if !ok {
			notUpdated[id] = map[string]any{
				"type":   "invalidPatch",
				"detail": "keywords must be an object",
			}
			return emailUpdatePatchPlan{}, false
		}
		flagKeys := sortedKeys(flags)
		plan.flags = make([]emailFlagPatch, 0, len(flagKeys))
		for _, flag := range flagKeys {
			if !validEmailFlag(flag) {
				notUpdated[id] = map[string]any{
					"type":   "invalidPatch",
					"detail": "invalid or unsupported keyword",
				}
				return emailUpdatePatchPlan{}, false
			}
			on, ok := flags[flag].(bool)
			if !ok {
				notUpdated[id] = map[string]any{
					"type":   "invalidPatch",
					"detail": "keyword values must be boolean",
				}
				return emailUpdatePatchPlan{}, false
			}
			plan.flags = append(plan.flags, emailFlagPatch{name: flag, value: on})
		}
	}
	if rawNewMailbox, hasMove := patch["mailbox_ids"]; hasMove {
		newMailbox, ok := rawNewMailbox.(string)
		if !ok || !isCanonicalMailboxID(newMailbox) {
			notUpdated[id] = map[string]any{
				"type":   "invalidPatch",
				"detail": "mailbox_ids must be a canonical mailbox id",
			}
			return emailUpdatePatchPlan{}, false
		}
		plan.targetMailbox = newMailbox
		plan.hasMove = true
	}
	if len(plan.flags) == 0 && !plan.hasMove {
		notUpdated[id] = map[string]any{
			"type":   "invalidPatch",
			"detail": "patch must include a supported operation",
		}
		return emailUpdatePatchPlan{}, false
	}
	return plan, true
}

// applyEmailDestroy deletes one id with the same panic-isolation
// envelope EmailSet uses for updates. The permanent flag is false in
// Phase 1: deletes route through Trash, never bypass it. Phase 2 will
// add an explicit "expunge_permanently" knob.
func applyEmailDestroy(ctx context.Context, f EmailFlagger, accountID uuid.UUID, id string, notDestroyed map[string]map[string]any) (ok bool) {
	defer func() {
		if r := recover(); r != nil {
			notDestroyed[id] = map[string]any{
				"type": "internalError",
			}
			ok = false
		}
	}()
	mb, uidvalidity, uid, parseOK := parseFullEmailID(id)
	if !parseOK {
		notDestroyed[id] = map[string]any{"type": "invalidId"}
		return false
	}
	if err := f.Delete(ctx, accountID, mb, uid, uidvalidity, false); err != nil {
		notDestroyed[id] = map[string]any{
			"type":   "imapError",
			"detail": err.Error(),
		}
		return false
	}
	return true
}

// EmailSendIn is the JMAP-shape Email/send arguments. IdentityID is
// required: every outgoing message is associated with exactly one
// identity row so the From + signature + Reply-To are deterministic.
// References is the historical RFC 5322 References chain; in_reply_to
// is the Message-ID of the message being replied to.
type EmailSendIn struct {
	IdentityID  uuid.UUID        `json:"identity_id"`
	To          []string         `json:"to"`
	Cc          []string         `json:"cc"`
	Bcc         []string         `json:"bcc"`
	Subject     string           `json:"subject"`
	BodyHTML    string           `json:"body_html"`
	BodyText    string           `json:"body_text"`
	InReplyTo   string           `json:"in_reply_to"`
	References  []string         `json:"references"`
	Attachments []SendAttachment `json:"attachments"`
	// SignSmime is the compose-time S/MIME sign toggle. The Sender
	// honours it by wrapping the envelope in multipart/signed before
	// SMTP submission. It fails closed: if the runtime has no S/MIME
	// signer wired, the send is rejected rather than going out unsigned.
	SignSmime bool `json:"sign_smime,omitempty"`
	// SignOpenpgp + EncryptOpenpgp are the OpenPGP compose-time toggles.
	// Sign-only and sign+encrypt bodies are armored by the browser before
	// posting, so the Sender refuses cleartext bodies and sign+encrypt
	// attachments the inline path cannot protect. Encrypt-only sends post
	// plaintext and are encrypted server-side as PGP/MIME after the MIME
	// entity is built.
	SignOpenpgp    bool `json:"sign_openpgp,omitempty"`
	EncryptOpenpgp bool `json:"encrypt_openpgp,omitempty"`
	// RequestReceipt is the compose-time "request a read receipt"
	// toggle. When set, the Sender stamps a Disposition-Notification-To
	// header and records a pending receipt expectation.
	RequestReceipt bool `json:"request_receipt,omitempty"`
}

// SendAttachment refers to an already-uploaded panel blob by id or an
// agent-locality content-addressed blob by SHA-256. The filename +
// mime fields are echoed back to the recipient so the
// Content-Disposition matches what the SPA showed during compose.
type SendAttachment struct {
	BlobID   uuid.UUID `json:"blob_id"`
	SHA256   string    `json:"sha256,omitempty"`
	Filename string    `json:"filename"`
	MIME     string    `json:"mime"`
	Size     int64     `json:"size,omitempty"`
}

// SendMessage is the assembled wire payload the Sender hands to SMTP.
// It mirrors EmailSendIn minus the identity (the Sender resolves the
// identity to From + signature internally).
type SendMessage struct {
	To          []string
	Cc          []string
	Bcc         []string
	Subject     string
	BodyHTML    string
	BodyText    string
	InReplyTo   string
	References  []string
	Attachments []SendAttachment
	// SignSmime is the same compose-time bit that arrived on
	// EmailSendIn. The Sender wraps the MIME body in a multipart/signed
	// envelope before SMTP submission, and fails closed when no signer
	// is wired rather than sending unsigned.
	SignSmime bool
	// SignOpenpgp + EncryptOpenpgp echo the OpenPGP compose-time toggles.
	// Sign-only and sign+encrypt sends stay on the browser-armored inline
	// path and are refused when the body is not armored or sign+encrypt
	// attachments would ride outside the armor. Encrypt-only sends are
	// encrypted server-side as PGP/MIME after the MIME entity is built.
	SignOpenpgp    bool
	EncryptOpenpgp bool
	// RequestReceipt asks the Sender to request a read receipt for
	// this message: it stamps a Disposition-Notification-To header and
	// records a pending receipt expectation so an inbound MDN can be
	// matched back to this send.
	RequestReceipt bool
}

// ErrSentCopyNotSaved comes with a valid sentAt: the message was delivered,
// but its copy is not in the Sent folder.
var ErrSentCopyNotSaved = errors.New("methods: message sent, but its Sent copy was not saved")

// Sender wraps the SMTP submission + Sent-folder APPEND. The returned
// emailID is the canonical "m:<mailbox>:<uidvalidity>:<uid>" of the
// new Sent-folder message so the SPA can navigate to it. It is empty when
// the server did not tell the id.
type Sender interface {
	Send(ctx context.Context, accountID, identityID uuid.UUID, msg SendMessage) (sentAt int64, emailID string, err error)
}

// IdentityGetter is the narrow surface Email/send consumes to confirm
// the requested identity belongs to the session's account. Production
// wires this to identity.Service.Get with tenant scoping.
type IdentityGetter interface {
	IdentityGet(ctx context.Context, accountID, identityID uuid.UUID) (bool, error)
}

// AttachmentOwnership is the narrow surface Email/send consumes to
// confirm the referenced blob belongs to the session's account.
// Production wires this to upload.Repo.Exists or equivalent.
type AttachmentOwnership interface {
	BlobOwnedBy(ctx context.Context, accountID, blobID uuid.UUID) (bool, error)
}

// EmailSendDeps bundles every collaborator Email/send consumes. A
// single struct keeps the wiring mechanical (one constructor call)
// and makes the test setup match the production setup field-for-field.
type EmailSendDeps struct {
	Sender      Sender
	Identities  IdentityGetter
	Attachments AttachmentOwnership
	// HashAttachments enables agent-locality SHA-256 attachment
	// references. Panel locality keeps requiring blob_id references
	// because the SMTP sender has no agent blob store wired there.
	HashAttachments bool
	// Recorder is optional. When non-nil the handler reports every
	// To and Cc address on a successful send so composer auto-complete
	// can surface recent contacts. Bcc is excluded by privacy decision.
	Recorder RecipientRecorder
}

// RecipientRecorder is the post-success hook Email/send fires for
// each To+Cc address. Best-effort: the handler does not propagate
// recorder errors because send already succeeded.
type RecipientRecorder interface {
	RecordSentRecipients(ctx context.Context, accountID uuid.UUID, addresses []string)
}

// EmailSend returns the Email/send dispatcher handler. The handler
// validates the identity, every recipient address, and every
// attachment before invoking the Sender. Invalid arguments produce a
// method-level 400 problem with a precise detail field so the SPA can
// highlight the offending row in the composer.
func EmailSend(deps EmailSendDeps) wmhttp.Handler {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		s, ok := SessionFromContext(ctx)
		if !ok {
			return nil, notAuthenticatedProblem()
		}
		if s.EmailAccountID == uuid.Nil {
			return nil, internalProblem("session has no account id")
		}
		if deps.Sender == nil || deps.Identities == nil {
			return nil, internalProblem("Email/send is not wired")
		}
		var in EmailSendIn
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, &wmhttp.Problem{
				Type:   wmhttp.ProblemInvalidArgs,
				Title:  "malformed Email/send arguments",
				Status: 400,
				Detail: err.Error(),
			}
		}
		if in.IdentityID == uuid.Nil {
			return nil, &wmhttp.Problem{
				Type:   wmhttp.ProblemInvalidArgs,
				Title:  "Email/send requires identity_id",
				Status: 400,
			}
		}
		if len(in.To)+len(in.Cc)+len(in.Bcc) == 0 {
			return nil, &wmhttp.Problem{
				Type:   wmhttp.ProblemInvalidArgs,
				Title:  "Email/send requires at least one recipient",
				Status: 400,
			}
		}
		// Validate every address up-front so a malformed recipient does
		// not trip the SMTP transaction mid-send. ParseAddress accepts
		// the "Display Name <user@host>" form as well as bare addresses.
		if bad, ok := firstInvalidAddress(in.To, in.Cc, in.Bcc); !ok {
			return nil, &wmhttp.Problem{
				Type:   wmhttp.ProblemInvalidArgs,
				Title:  "invalid recipient address",
				Status: 400,
				Detail: bad,
			}
		}
		if bad := firstUnsafeHeaderValue(in.InReplyTo, in.References); bad != "" {
			return nil, &wmhttp.Problem{
				Type:   wmhttp.ProblemInvalidArgs,
				Title:  "invalid message header",
				Status: 400,
				Detail: bad,
			}
		}
		owned, err := deps.Identities.IdentityGet(ctx, s.EmailAccountID, in.IdentityID)
		if err != nil {
			return nil, internalProblem("could not look up identity")
		}
		if !owned {
			return nil, &wmhttp.Problem{
				Type:   wmhttp.ProblemInvalidArgs,
				Title:  "identity does not belong to this account",
				Status: 400,
			}
		}
		for i := range in.Attachments {
			att := &in.Attachments[i]
			sha := strings.ToLower(strings.TrimSpace(att.SHA256))
			hasBlobID := att.BlobID != uuid.Nil
			hasSHA := sha != ""
			if hasBlobID == hasSHA {
				return nil, &wmhttp.Problem{
					Type:   wmhttp.ProblemInvalidArgs,
					Title:  "attachment must include exactly one blob reference",
					Status: 400,
				}
			}
			if hasSHA {
				if !deps.HashAttachments {
					return nil, &wmhttp.Problem{
						Type:   wmhttp.ProblemInvalidArgs,
						Title:  "hash attachments are not enabled",
						Status: 400,
					}
				}
				if !looksLikeSHA256(sha) {
					return nil, &wmhttp.Problem{
						Type:   wmhttp.ProblemInvalidArgs,
						Title:  "invalid attachment hash",
						Status: 400,
						Detail: att.SHA256,
					}
				}
				att.SHA256 = sha
			}
			if bad := firstUnsafeHeaderValue(att.Filename, nil); bad != "" {
				return nil, &wmhttp.Problem{
					Type:   wmhttp.ProblemInvalidArgs,
					Title:  "invalid attachment filename",
					Status: 400,
					Detail: bad,
				}
			}
			normalizedMIME, ok := normalizeAttachmentMIME(att.MIME)
			if !ok {
				return nil, &wmhttp.Problem{
					Type:   wmhttp.ProblemInvalidArgs,
					Title:  "invalid attachment MIME type",
					Status: 400,
					Detail: att.MIME,
				}
			}
			att.MIME = normalizedMIME
			if hasBlobID {
				if deps.HashAttachments {
					return nil, &wmhttp.Problem{
						Type:   wmhttp.ProblemInvalidArgs,
						Title:  "blob attachments are not enabled",
						Status: 400,
					}
				}
				if deps.Attachments == nil {
					return nil, internalProblem("Email/send attachment ownership is not wired")
				}
				ownedBlob, err := deps.Attachments.BlobOwnedBy(ctx, s.EmailAccountID, att.BlobID)
				if err != nil {
					return nil, internalProblem("could not verify attachment ownership")
				}
				if !ownedBlob {
					return nil, &wmhttp.Problem{
						Type:   wmhttp.ProblemInvalidArgs,
						Title:  "attachment does not belong to this account",
						Status: 400,
						Detail: att.BlobID.String(),
					}
				}
			}
		}
		var recordableRecipients []string
		if deps.Recorder != nil {
			recordableRecipients = make([]string, 0, len(in.To)+len(in.Cc))
			recordableRecipients = append(recordableRecipients, in.To...)
			recordableRecipients = append(recordableRecipients, in.Cc...)
		}
		sentAt, emailID, err := deps.Sender.Send(ctx, s.EmailAccountID, in.IdentityID, SendMessage{
			To:             in.To,
			Cc:             in.Cc,
			Bcc:            in.Bcc,
			Subject:        in.Subject,
			BodyHTML:       in.BodyHTML,
			BodyText:       in.BodyText,
			InReplyTo:      in.InReplyTo,
			References:     in.References,
			Attachments:    in.Attachments,
			SignSmime:      in.SignSmime,
			SignOpenpgp:    in.SignOpenpgp,
			EncryptOpenpgp: in.EncryptOpenpgp,
			RequestReceipt: in.RequestReceipt,
		})
		copyMissing := errors.Is(err, ErrSentCopyNotSaved)
		if err != nil && !copyMissing {
			switch {
			case errors.Is(err, ErrSmimeSigningUnavailable):
				return nil, &wmhttp.Problem{
					Type:   wmhttp.ProblemInvalidArgs,
					Title:  "S/MIME signing is not configured for this mailbox",
					Status: 400,
					Detail: "smime_signing_unavailable",
				}
			case errors.Is(err, ErrOpenpgpBodyNotArmored):
				return nil, &wmhttp.Problem{
					Type:   wmhttp.ProblemInvalidArgs,
					Title:  "message body is not OpenPGP-armored",
					Status: 400,
					Detail: "openpgp_body_not_armored",
				}
			case errors.Is(err, ErrOpenpgpEncryptWithAttachments):
				return nil, &wmhttp.Problem{
					Type:   wmhttp.ProblemInvalidArgs,
					Title:  "signed-and-encrypted messages cannot include attachments",
					Status: 400,
					Detail: "openpgp_encrypt_attachments_unsupported",
				}
			case errors.Is(err, ErrOpenpgpEncryptUnavailable):
				return nil, &wmhttp.Problem{
					Type:   wmhttp.ProblemInvalidArgs,
					Title:  "OpenPGP encryption is not configured for this mailbox",
					Status: 400,
					Detail: "openpgp_encrypt_unavailable",
				}
			case errors.Is(err, ErrOpenpgpNoRecipientKey):
				return nil, &wmhttp.Problem{
					Type:   wmhttp.ProblemInvalidArgs,
					Title:  "no trusted OpenPGP key for a recipient",
					Status: 400,
					Detail: "openpgp_no_recipient_key",
				}
			default:
				return nil, internalProblem("could not send message")
			}
		}
		if emailID != "" && !emailIDLooksValid(emailID) {
			return nil, internalProblem("sender returned malformed email id")
		}
		if deps.Recorder != nil {
			deps.Recorder.RecordSentRecipients(ctx, s.EmailAccountID, recordableRecipients)
		}
		return map[string]any{
			"sent_at":         sentAt,
			"email_id":        emailID,
			"sent_copy_saved": !copyMissing,
		}, nil
	}
}

// EmailImport returns the Email/import dispatcher handler. Phase 1
// only ships the wire shape so the SPA can branch on the
// notImplemented problem; the IMAP APPEND-from-blob flow lands in
// Phase 2 alongside the upload-to-mailbox path.
func EmailImport() wmhttp.Handler {
	return func(ctx context.Context, _ json.RawMessage) (any, error) {
		s, ok := SessionFromContext(ctx)
		if !ok {
			return nil, notAuthenticatedProblem()
		}
		if s.EmailAccountID == uuid.Nil {
			return nil, internalProblem("session has no account id")
		}
		return nil, notImplementedProblem("Email/import lands in Phase 2")
	}
}

// formatEmailID builds the canonical "m:<mailbox>:<uidvalidity>:<uid>"
// id used across every Email/* method. The uidvalidity argument is
// required: callers that lack it must refuse to construct an id
// (parseFullEmailID also rejects zero uidvalidity for safety).
func formatEmailID(mailboxID string, uidvalidity, uid uint32) string {
	return emailIDPrefix + mailboxID + ":" + uintToStr(uidvalidity) + ":" + uintToStr(uid)
}

// parseFullEmailID splits an Email/* id into (mailbox, uidvalidity, uid).
// The function is intentionally strict: any deviation (wrong prefix,
// wrong field count, non-numeric uidvalidity/uid, zero uidvalidity)
// returns ok=false so callers can route the id to NotFound instead of
// addressing the wrong mailbox.
func parseFullEmailID(id string) (mailboxID string, uidvalidity uint32, uid uint32, ok bool) {
	if !strings.HasPrefix(id, emailIDPrefix) {
		return "", 0, 0, false
	}
	rest := id[len(emailIDPrefix):]
	// Split from the right so mailbox slugs that happen to contain ':'
	// keep working. The wire shape guarantees uidvalidity and uid are
	// the last two segments; a mailbox slug never carries digits-only
	// tail segments by accident because MailboxSlug always starts with
	// "mbox-".
	lastColon := strings.LastIndexByte(rest, ':')
	if lastColon <= 0 {
		return "", 0, 0, false
	}
	uidStr := rest[lastColon+1:]
	before := rest[:lastColon]
	prevColon := strings.LastIndexByte(before, ':')
	if prevColon <= 0 {
		return "", 0, 0, false
	}
	uvStr := before[prevColon+1:]
	mb := before[:prevColon]
	if !isCanonicalMailboxID(mb) {
		return "", 0, 0, false
	}
	uv, err := parseUint32(uvStr)
	if err != nil {
		return "", 0, 0, false
	}
	if uv == 0 {
		return "", 0, 0, false
	}
	u, err := parseUint32(uidStr)
	if err != nil {
		return "", 0, 0, false
	}
	if u == 0 {
		return "", 0, 0, false
	}
	return mb, uv, u, true
}

// parseUint32 parses a base-10 unsigned 32-bit integer. Returning a
// sentinel error keeps the call-site code simple: anything other than
// a clean digit run is rejected, including empty strings, signs, and
// leading zeros longer than 10 digits.
func parseUint32(s string) (uint32, error) {
	if s == "" {
		return 0, errInvalid
	}
	if len(s) > 10 {
		return 0, errInvalid
	}
	var u uint32
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0, errInvalid
		}
		digit := uint32(c - '0')
		const maxUint32 = ^uint32(0)
		if u > (maxUint32-digit)/10 {
			return 0, errInvalid
		}
		u = u*10 + digit
	}
	return u, nil
}

// uintToStr formats a uint32 as decimal without pulling strconv in for
// one call. The buffer is sized for the widest base-10 uint32 value.
func uintToStr(u uint32) string {
	if u == 0 {
		return "0"
	}
	const digits = "0123456789"
	buf := [10]byte{}
	pos := len(buf)
	for u > 0 {
		pos--
		buf[pos] = digits[u%10]
		u /= 10
	}
	return string(buf[pos:])
}

// firstInvalidAddress returns the first address across (to, cc, bcc)
// that fails recipient validation. ok=true means every address parsed
// cleanly. Empty entries are invalid because the SPA never sends a
// deliberately-empty recipient.
func firstInvalidAddress(groups ...[]string) (string, bool) {
	for _, g := range groups {
		for _, addr := range g {
			trimmed := strings.TrimSpace(addr)
			if trimmed == "" {
				return addr, false
			}
			if containsHeaderBoundaryControl(addr) {
				return addr, false
			}
			if _, err := mailaddr.ParseMailbox(trimmed); err != nil {
				return addr, false
			}
		}
	}
	return "", true
}

func firstUnsafeHeaderValue(single string, refs []string) string {
	if containsHeaderControl(single) {
		return single
	}
	for _, ref := range refs {
		if containsHeaderControl(ref) {
			return ref
		}
	}
	return ""
}

func containsHeaderControl(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

func containsHeaderBoundaryControl(s string) bool {
	return strings.ContainsAny(s, "\r\n\x00")
}

func normalizeAttachmentMIME(value string) (string, bool) {
	if containsHeaderBoundaryControl(value) {
		return "", false
	}
	value = strings.TrimSpace(value)
	if value == "" {
		return "", true
	}
	if containsHeaderBoundaryControl(value) {
		return "", false
	}
	mediaType, _, err := mime.ParseMediaType(value)
	if err != nil {
		return "", false
	}
	if !strings.Contains(mediaType, "/") {
		return "", false
	}
	return value, true
}

func looksLikeSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= '0' && c <= '9':
		case c >= 'a' && c <= 'f':
		default:
			return false
		}
	}
	return true
}

func validEmailFlag(flag string) bool {
	if strings.TrimSpace(flag) != flag || flag == "" || containsHeaderControl(flag) || strings.ContainsAny(flag, " \t") {
		return false
	}
	if strings.EqualFold(flag, `\Deleted`) {
		return false
	}
	for i, r := range flag {
		if r == '\\' {
			if i != 0 {
				return false
			}
			continue
		}
		if !isEmailFlagAtomChar(r) {
			return false
		}
	}
	return true
}

func isEmailFlagAtomChar(r rune) bool {
	return r == '$' || r == '-' || r == '_' || r == '.' ||
		(r >= '0' && r <= '9') ||
		(r >= 'A' && r <= 'Z') ||
		(r >= 'a' && r <= 'z')
}

func emailIDLooksValid(id string) bool {
	_, _, _, ok := parseFullEmailID(id)
	return ok
}

func emailIDBelongsToMailbox(id, mailboxID string) bool {
	mb, _, _, ok := parseFullEmailID(id)
	return ok && mb == mailboxID
}

func emailQueryHasCollapsedFilter(in EmailQueryIn) bool {
	return strings.TrimSpace(in.Filter.Text) != "" ||
		strings.TrimSpace(in.Filter.From) != "" ||
		strings.TrimSpace(in.Filter.To) != "" ||
		strings.TrimSpace(in.Filter.Cc) != "" ||
		strings.TrimSpace(in.Filter.Bcc) != "" ||
		strings.TrimSpace(in.Filter.Subject) != "" ||
		strings.TrimSpace(in.Filter.Body) != "" ||
		in.Filter.HasAttachment != nil ||
		in.Filter.Before != nil ||
		in.Filter.After != nil ||
		strings.TrimSpace(string(in.Filter.Operator)) != "" ||
		len(in.Filter.Conditions) > 0
}

// maxEmailSortComparators caps the Email/query sort list. Only the
// supported properties are accepted, so a longer list can only repeat
// one of them.
const maxEmailSortComparators = 3

const (
	sortErrorUnsupportedProperty = "unsupported_sort_property"
	sortErrorTooManyComparators  = "too_many_sort_comparators"
)

// validateEmailSort returns the problem detail for a sort list the
// server cannot honour, or "" when it is valid. Unknown properties are
// rejected rather than ignored, as JMAP's unsupportedSort does, so a
// client cannot mint unbounded cache variants from free-form names.
func validateEmailSort(in EmailQueryIn) string {
	if len(in.Sort) > maxEmailSortComparators {
		return sortErrorTooManyComparators
	}
	for _, s := range in.Sort {
		if normalizedEmailSortProperty(s.Property) == "" {
			return sortErrorUnsupportedProperty
		}
	}
	return ""
}

func collapsedThreadCacheState(state string, in EmailQueryIn) string {
	return state + "\x00sort=" + collapsedThreadSortSignature(in)
}

// collapsedThreadSortSignature names the order a collapsed list is
// cached in. Only the primary comparator orders threads, so later
// comparators stay out of the key and cannot multiply cache entries.
func collapsedThreadSortSignature(in EmailQueryIn) string {
	spec, ok := primaryCollapsedThreadSort(in)
	if !ok {
		return "default"
	}
	if spec.ascending {
		return spec.property + ":asc"
	}
	return spec.property + ":desc"
}

type collapsedThreadSort struct {
	property  string
	ascending bool
}

type collapsedThreadRow struct {
	thread         thread.Thread
	representative *maildom.Header
}

func sortCollapsedThreads(ctx context.Context, threads []thread.Thread, headers []maildom.Header, in EmailQueryIn) ([]thread.Thread, error) {
	sortSpec, ok := primaryCollapsedThreadSort(in)
	if !ok {
		return threads, nil
	}
	headerByUID := make(map[uint32]*maildom.Header, len(headers))
	for i := range headers {
		headerByUID[headers[i].UID] = &headers[i]
	}
	rows := make([]collapsedThreadRow, 0, len(threads))
	for _, th := range threads {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		rep := representativeHeaderForThread(th.EmailUIDs, headerByUID, sortSpec)
		if rep != nil {
			th = threadWithRepresentative(th, rep.UID)
		}
		rows = append(rows, collapsedThreadRow{thread: th, representative: rep})
	}
	sort.Slice(rows, func(i, j int) bool {
		return collapsedThreadRowLess(rows[i], rows[j], sortSpec)
	})
	out := make([]thread.Thread, 0, len(rows))
	for _, row := range rows {
		out = append(out, row.thread)
	}
	return out, nil
}

// collapseFilteredThreads keeps only the threads that contain at least
// one matched UID and collapses each to a representative drawn from its
// matched messages: the search hit, not an unmatched sibling, is what
// the row opens. When a sort is requested the surviving threads are
// ranked by their representative; otherwise the JWZ build order is
// preserved so the result stays deterministic.
func collapseFilteredThreads(ctx context.Context, threads []thread.Thread, headers []maildom.Header, matchedUIDs []uint32, in EmailQueryIn) ([]thread.Thread, error) {
	matched := make(map[uint32]bool, len(matchedUIDs))
	for _, uid := range matchedUIDs {
		if uid != 0 {
			matched[uid] = true
		}
	}
	headerByUID := make(map[uint32]*maildom.Header, len(headers))
	for i := range headers {
		headerByUID[headers[i].UID] = &headers[i]
	}
	sortSpec, hasSort := primaryCollapsedThreadSort(in)
	rows := make([]collapsedThreadRow, 0, len(threads))
	for _, th := range threads {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		repUID := representativeMatchedUID(th.EmailUIDs, matched, headerByUID, sortSpec, hasSort)
		if repUID == 0 {
			continue
		}
		rows = append(rows, collapsedThreadRow{
			thread:         threadWithRepresentative(th, repUID),
			representative: headerByUID[repUID],
		})
	}
	if hasSort {
		sort.SliceStable(rows, func(i, j int) bool {
			return collapsedThreadRowLess(rows[i], rows[j], sortSpec)
		})
	}
	out := make([]thread.Thread, 0, len(rows))
	for _, row := range rows {
		out = append(out, row.thread)
	}
	return out, nil
}

// representativeMatchedUID picks the matched UID that should represent a
// thread. Without a sort it returns the first matched UID in the
// thread's date-ordered list (mirroring the unfiltered EmailUIDs[0]
// convention); with a sort it returns the matched UID whose header ranks
// best. Returns 0 when the thread holds no matched message.
func representativeMatchedUID(uids []uint32, matched map[uint32]bool, headerByUID map[uint32]*maildom.Header, sortSpec collapsedThreadSort, hasSort bool) uint32 {
	var best uint32
	var bestHeader *maildom.Header
	for _, uid := range uids {
		if uid == 0 || !matched[uid] {
			continue
		}
		if !hasSort {
			return uid
		}
		h := headerByUID[uid]
		if h == nil {
			if best == 0 {
				best = uid
			}
			continue
		}
		if bestHeader == nil || emailHeaderLess(h, bestHeader, sortSpec) {
			best = uid
			bestHeader = h
		}
	}
	return best
}

func primaryCollapsedThreadSort(in EmailQueryIn) (collapsedThreadSort, bool) {
	if len(in.Sort) == 0 {
		return collapsedThreadSort{}, false
	}
	property := normalizedEmailSortProperty(in.Sort[0].Property)
	if property == "" {
		return collapsedThreadSort{}, false
	}
	return collapsedThreadSort{property: property, ascending: in.Sort[0].IsAscending}, true
}

// normalizedEmailSortProperty maps the accepted sort property spellings
// to their canonical name, or "" for a property the server does not
// support.
func normalizedEmailSortProperty(property string) string {
	switch strings.ToLower(strings.TrimSpace(property)) {
	case "receivedat", "received_at", "date":
		return "received_at"
	case "from":
		return "from"
	case "subject":
		return "subject"
	default:
		return ""
	}
}

func representativeHeaderForThread(uids []uint32, headerByUID map[uint32]*maildom.Header, sortSpec collapsedThreadSort) *maildom.Header {
	var rep *maildom.Header
	for _, uid := range uids {
		h := headerByUID[uid]
		if h == nil {
			continue
		}
		if rep == nil || emailHeaderLess(h, rep, sortSpec) {
			rep = h
		}
	}
	return rep
}

func threadWithRepresentative(th thread.Thread, representativeUID uint32) thread.Thread {
	if representativeUID == 0 || len(th.EmailUIDs) == 0 || th.EmailUIDs[0] == representativeUID {
		return th
	}
	out := thread.Thread{
		ID:        th.ID,
		EmailUIDs: make([]uint32, 0, len(th.EmailUIDs)),
	}
	out.EmailUIDs = append(out.EmailUIDs, representativeUID)
	for _, uid := range th.EmailUIDs {
		if uid != representativeUID {
			out.EmailUIDs = append(out.EmailUIDs, uid)
		}
	}
	return out
}

func collapsedThreadRowLess(a, b collapsedThreadRow, sortSpec collapsedThreadSort) bool {
	if a.representative == nil || b.representative == nil {
		return b.representative != nil
	}
	if emailHeaderLess(a.representative, b.representative, sortSpec) {
		return true
	}
	if emailHeaderLess(b.representative, a.representative, sortSpec) {
		return false
	}
	return a.thread.ID < b.thread.ID
}

func emailHeaderLess(a, b *maildom.Header, sortSpec collapsedThreadSort) bool {
	cmp := compareEmailHeaderField(a, b, sortSpec.property)
	if cmp != 0 {
		if sortSpec.ascending {
			return cmp < 0
		}
		return cmp > 0
	}
	if a.UID != b.UID {
		if sortSpec.ascending {
			return a.UID < b.UID
		}
		return a.UID > b.UID
	}
	return a.MessageID < b.MessageID
}

func compareEmailHeaderField(a, b *maildom.Header, property string) int {
	switch property {
	case "received_at":
		if a.Date.Before(b.Date) {
			return -1
		}
		if a.Date.After(b.Date) {
			return 1
		}
	case "from":
		return compareEmailHeaderString(a.From, b.From)
	case "subject":
		return compareEmailHeaderString(a.Subject, b.Subject)
	}
	return 0
}

func compareEmailHeaderString(a, b string) int {
	left := strings.ToLower(strings.TrimSpace(a))
	right := strings.ToLower(strings.TrimSpace(b))
	if left < right {
		return -1
	}
	if left > right {
		return 1
	}
	return 0
}

func threadCacheMailboxKey(accountID uuid.UUID, mailboxID string) string {
	return accountID.String() + ":" + mailboxID
}

// sortedKeys returns the map's keys in lexical order. EmailSet uses
// this to give the iteration order a single canonical shape: the test
// suite then asserts deterministic order without depending on map
// iteration randomness.
func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	// Insertion sort is fine here -- update batches are small (~50)
	// and pulling sort + a comparator keeps the file dependency-light.
	for i := 1; i < len(keys); i++ {
		for j := i; j > 0 && keys[j-1] > keys[j]; j-- {
			keys[j-1], keys[j] = keys[j], keys[j-1]
		}
	}
	return keys
}

// errInvalid is the sentinel returned by parseUint32 on any malformed
// input. Wrapping the error keeps allocations zero on the happy path
// and stops callers from leaking implementation detail into the wire
// shape -- they only see ok=false from parseFullEmailID.
var errInvalid = errSentinel("invalid")

type errSentinel string

func (e errSentinel) Error() string { return string(e) }
