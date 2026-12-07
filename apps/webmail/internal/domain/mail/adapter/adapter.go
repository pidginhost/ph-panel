// Package adapter hosts the domain-typed RPC adapters that wrap a
// *mailclient.MailClient to satisfy the interfaces consumed by
// internal/http/methods (EmailQuerier, EmailFetcher, EmailFlagger,
// Sender, ThreadLookup, MailboxLister, IdentityGetter, FolderLister,
// AttachmentFetcher).
//
// Adapter bodies live in their own subpackage rather than alongside
// domain/mail.Service because methods imports domain/mail; if these
// types were in domain/mail too, domain/mail -> methods -> domain/mail
// would be a cycle. Splitting the adapters one level deeper keeps the
// import graph linear (adapter -> methods -> domain/mail).
package adapter

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/identity"
	maildom "github.com/pidginhost/ph-panel/apps/webmail/internal/domain/mail"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/receipts"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/smime"
	wmhttp "github.com/pidginhost/ph-panel/apps/webmail/internal/http"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/http/methods"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/mailclient"
)

// ErrUIDValidityMismatch is returned when a persisted UID's mailbox
// generation no longer matches the live IMAP state. Callers translate
// it to a "stale id" wire problem so the SPA reloads the affected
// mailbox.
var ErrUIDValidityMismatch = errors.New("mail/adapter: uidvalidity mismatch")

// ErrMailclientUnavailable is returned when no MailClient is bound to
// the request context (sweeper evicted the session, or Logout raced
// the RPC). The handler surfaces it as an internalError so the SPA
// reloads.
var ErrMailclientUnavailable = errors.New("mail/adapter: mail client not available for session")

// ErrUnknownMailbox is returned when the slug supplied by the SPA does
// not resolve to a real IMAP folder for the active session. The
// handler returns this as an internalError so the SPA refreshes
// Mailbox/get.
var ErrUnknownMailbox = errors.New("mail/adapter: unknown mailbox slug")

// ErrInvalidAccountID is returned when an adapter method is invoked
// with uuid.Nil. The T15 lesson: every tenant-scoped surface rejects
// the all-zero UUID at the boundary so the SQL layer never scans the
// implicit "no account" rows.
var ErrInvalidAccountID = errors.New("mail/adapter: invalid account id")

// ErrTooManySearchMatches is returned when a filtered Email/query
// produces a candidate UID superset larger than methods.MaxSearchMatches.
// The handler maps this to a JMAP invalid-arguments problem that asks
// the caller to narrow the search; failing early keeps EmailQueryOut.Total
// safely under uint32 and avoids fetching attachment MIME for tens of
// thousands of candidates.
var ErrTooManySearchMatches = methods.ErrTooManySearchMatches

// MailclientProvider returns the *mailclient.MailClient associated with
// the active session. The router wires this through a per-session pool;
// adapters call Get() at the top of every method so a reconnected
// mailclient is picked up automatically. Get returns (nil, error) when
// the session no longer has an attached mailclient (e.g. after Logout
// or sweeper eviction).
type MailclientProvider interface {
	Get(ctx context.Context) (*mailclient.MailClient, error)
}

// MailClientI is the narrow surface every IMAP-backed adapter consumes.
// The real *mailclient.MailClient satisfies it; tests substitute a
// fake without spinning up a TLS Dovecot. Method signatures mirror the
// production type exactly so the compile-time check below is a single
// blank-identifier assertion.
type MailClientI interface {
	ListFolders(ctx context.Context) ([]mailclient.Folder, error)
	ListMessages(ctx context.Context, folder string, opts mailclient.ListMessagesOptions) ([]mailclient.MessageSummary, error)
	SearchUIDs(ctx context.Context, folder string, criteria *imap.SearchCriteria) ([]uint32, error)
	FetchSummariesByUIDs(ctx context.Context, folder string, uids []uint32) ([]mailclient.MessageSummary, error)
	FetchMessage(ctx context.Context, folder string, uid uint32, markSeen bool) (*mailclient.Message, error)
	StreamAttachment(ctx context.Context, folder string, uidvalidity, uid uint32, partIndex int, fn func(mailclient.AttachmentMeta, io.Reader) error) error
	SetFlag(ctx context.Context, folder string, uid uint32, flag string, on bool) error
	Move(ctx context.Context, folder string, uid uint32, target string) error
	Delete(ctx context.Context, folder string, uid uint32, permanent bool) error
	Send(ctx context.Context, opts mailclient.SendOptions) (mailclient.SentCopy, error)
	FetchHeadersForThreading(ctx context.Context, mailbox string, uidFrom, uidTo uint32) ([]mailclient.ThreadingHeader, error)
	SpecialFolders() (sent, trash, drafts, junk string)
	CurrentFolder() (name string, uidvalidity uint32, ok bool)
	HierarchyDelimiter() rune
	CreateFolder(ctx context.Context, name string) error
	RenameFolder(ctx context.Context, oldName, newName string) error
	DeleteFolder(ctx context.Context, name string) error
}

// Compile-time check: the production *mailclient.MailClient satisfies
// the narrow surface adapters call into. Catches a drift between the
// mailclient API and this interface at build time rather than at
// dispatch.
var _ MailClientI = (*mailclient.MailClient)(nil)

// IdentityRepo is the narrow surface the IdentityGetter adapter uses
// to check that a given identity belongs to the active session's
// account. Production wires this to *identity.Service.Get.
type IdentityRepo interface {
	Get(ctx context.Context, accountID uuid.UUID, id uuid.UUID) (identity.Identity, error)
}

// AgentBlobFetcher returns an attachment blob from the tenant agent's
// content-addressed draft blob store. The active session and mailbox
// are carried by ctx in production.
type AgentBlobFetcher interface {
	FetchAttachmentBlob(ctx context.Context, sha256Hex string, maxBytes int64) ([]byte, error)
}

// clientGetter is the unified production+test plumbing every adapter
// calls. In production NewX(provider) wraps the MailclientProvider
// into a getter that returns the live *MailClient plus its slug map.
// In tests newXWithClient(client, slugs) supplies the pair directly so
// the unit test can drive the adapter without a real IMAP connection.
//
// The error result mirrors MailclientProvider.Get -- a missing
// mailclient surfaces as ErrMailclientUnavailable.
type clientGetter func(ctx context.Context) (MailClientI, *slugMap, error)

// providerGetter wraps a MailclientProvider into the unified
// clientGetter the adapters consume. The returned getter looks up the
// matching slug map in the package-level registry so every adapter in
// the same session shares the same slug<->name view.
func providerGetter(p MailclientProvider) clientGetter {
	return func(ctx context.Context) (MailClientI, *slugMap, error) {
		if p == nil {
			return nil, nil, ErrMailclientUnavailable
		}
		mc, err := p.Get(ctx)
		if err != nil {
			return nil, nil, err
		}
		if mc == nil {
			return nil, nil, ErrMailclientUnavailable
		}
		return mc, slugMapFor(mc), nil
	}
}

// staticGetter wraps an explicit (client, slugMap) pair into a
// clientGetter for tests. The returned getter does not honour ctx
// cancellation because the wrapped client is expected to do that
// itself; tests that exercise cancellation supply a fake client whose
// methods check ctx.
func staticGetter(client MailClientI, slugs *slugMap) clientGetter {
	if slugs == nil {
		slugs = newSlugMap()
	}
	return func(ctx context.Context) (MailClientI, *slugMap, error) {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		if client == nil {
			return nil, nil, ErrMailclientUnavailable
		}
		return client, slugs, nil
	}
}

// validateAccountID rejects uuid.Nil at the boundary. The T15 lesson:
// every adapter that touches the IMAP/Postgres layer must refuse the
// all-zero UUID so the storage layer never scans the rows that have
// it as their implicit default.
func validateAccountID(accountID uuid.UUID) error {
	if accountID == uuid.Nil {
		return ErrInvalidAccountID
	}
	return nil
}

// Querier is the EmailQuerier adapter. The struct exposes its
// dependencies as exported fields so wiring code can re-stitch the
// adapter without going through the constructor (e.g. swapping the
// underlying provider during tests of the wider RPC stack).
type Querier struct {
	get clientGetter
}

// NewQuerier builds the production adapter wired through the session
// mailclient provider.
func NewQuerier(mc MailclientProvider) *Querier { return &Querier{get: providerGetter(mc)} }

func newQuerierWithClient(client MailClientI, slugs *slugMap) *Querier {
	return &Querier{get: staticGetter(client, slugs)}
}

// Query implements methods.EmailQuerier.Query. The slug is resolved
// to a real folder name, ListMessages pages through summaries, and
// each summary is rendered into the canonical "m:<slug>:<uv>:<uid>"
// wire id. The state token belongs to the parallel StateToken call;
// Query leaves it unset because the handler always asks separately.
func (q *Querier) Query(ctx context.Context, accountID uuid.UUID, in methods.EmailQueryIn) (methods.EmailQueryOut, error) {
	if err := validateAccountID(accountID); err != nil {
		return methods.EmailQueryOut{}, err
	}
	mc, slugs, err := q.get(ctx)
	if err != nil {
		return methods.EmailQueryOut{}, err
	}
	folder, ok := slugs.Resolve(in.Filter.InMailbox)
	if !ok {
		return methods.EmailQueryOut{}, ErrUnknownMailbox
	}

	// Folder view (no other terminal fields, no operator tree)
	// stays on the existing ListMessages path so plain mailbox
	// pagination keeps the IMAP-native count + ordering. Any
	// filtered query — including Phase 1 legacy text/from/subject
	// payloads and every Phase 2 operator tree — flows through the
	// unified SEARCH path.
	if !filterIsFolderView(in.Filter) {
		return q.queryFiltered(ctx, mc, folder, in)
	}

	opts := mailclient.ListMessagesOptions{
		Limit:  int(methods.ClampEmailQueryLimit(in.Limit)),
		Offset: int(in.Position),
	}
	summaries, err := mc.ListMessages(ctx, folder, opts)
	if err != nil {
		return methods.EmailQueryOut{}, fmt.Errorf("mail/adapter: list messages: %w", err)
	}
	_, uidvalidity, hasFolder := mc.CurrentFolder()
	if !hasFolder || uidvalidity == 0 {
		return methods.EmailQueryOut{}, fmt.Errorf("mail/adapter: mailbox uidvalidity unavailable after list")
	}
	ids := make([]string, 0, len(summaries))
	for _, s := range summaries {
		if s.UID == 0 {
			continue
		}
		ids = append(ids, formatEmailID(in.Filter.InMailbox, uidvalidity, s.UID))
	}
	// #nosec G115 -- total bounded by ListMessages' 200-message ceiling.
	return methods.EmailQueryOut{IDs: ids, Total: uint32(len(summaries))}, nil
}

// queryFiltered runs the Phase 2 unified search pipeline:
//
//  1. Translate Filter to imap.SearchCriteria via buildSearchCriteria.
//  2. Run mc.SearchUIDs to get the candidate UID set newest-first.
//  3. Enforce MaxSearchMatches against that pre-attachment superset so
//     a runaway query fails before any MIME fetch.
//  4. If has_attachment is set, apply the MIME post-filter.
//  5. Compute total against the post-filter set so EmailQueryOut.Total
//     matches what the SPA will paginate over.
//  6. Page the UID slice and call FetchSummariesByUIDs for the page.
//
// Phase 1 callers that send only root-level text/from/subject/has_attachment
// land here too: their Filter has terminal fields, no Conditions, and
// buildSearchCriteria emits the equivalent IMAP search.
func (q *Querier) queryFiltered(ctx context.Context, mc MailClientI, folder string, in methods.EmailQueryIn) (methods.EmailQueryOut, error) {
	uids, uidvalidity, err := q.searchMatchUIDs(ctx, mc, folder, in)
	if err != nil {
		return methods.EmailQueryOut{}, err
	}
	total := len(uids)
	pageUIDs := pageUIDSlice(uids, in.Position, in.Limit)
	summaries, err := mc.FetchSummariesByUIDs(ctx, folder, pageUIDs)
	if err != nil {
		return methods.EmailQueryOut{}, fmt.Errorf("mail/adapter: fetch summaries: %w", err)
	}
	ids := make([]string, 0, len(summaries))
	for _, s := range summaries {
		if s.UID == 0 {
			continue
		}
		ids = append(ids, formatEmailID(in.Filter.InMailbox, uidvalidity, s.UID))
	}
	// #nosec G115 -- total bounded by MaxSearchMatches above.
	return methods.EmailQueryOut{IDs: ids, Total: uint32(total)}, nil
}

// searchMatchUIDs runs steps 1-4 of the unified search pipeline and
// returns the full matched UID set together with the selected folder's
// uidvalidity. queryFiltered pages it for flat reads; SearchMatches
// hands the whole set to the collapsed-thread path.
func (q *Querier) searchMatchUIDs(ctx context.Context, mc MailClientI, folder string, in methods.EmailQueryIn) ([]uint32, uint32, error) {
	criteria, needsAttachmentPostFilter, err := buildSearchCriteria(in.Filter)
	if err != nil {
		return nil, 0, fmt.Errorf("mail/adapter: build search criteria: %w", err)
	}
	if in.Filter.HasAttachment != nil {
		needsAttachmentPostFilter = true
	}
	uids, err := mc.SearchUIDs(ctx, folder, &criteria)
	if err != nil {
		return nil, 0, fmt.Errorf("mail/adapter: search uids: %w", err)
	}
	_, uidvalidity, hasFolder := mc.CurrentFolder()
	if !hasFolder || uidvalidity == 0 {
		return nil, 0, fmt.Errorf("mail/adapter: mailbox uidvalidity unavailable after search")
	}
	if len(uids) > methods.MaxSearchMatches {
		return nil, 0, fmt.Errorf("mail/adapter: %w", ErrTooManySearchMatches)
	}
	if needsAttachmentPostFilter && in.Filter.HasAttachment == nil {
		return nil, 0, fmt.Errorf("mail/adapter: has_attachment must be root-level")
	}
	if needsAttachmentPostFilter {
		uids, err = applyAttachmentFilter(ctx, mc, folder, uids, *in.Filter.HasAttachment)
		if err != nil {
			return nil, 0, fmt.Errorf("mail/adapter: attachment filter: %w", err)
		}
	}
	return uids, uidvalidity, nil
}

// SearchMatches implements methods.EmailQuerier.SearchMatches: it
// resolves the mailbox slug and returns the unpaged matched UID set the
// collapsed-thread reader filters threads against. The MaxSearchMatches
// ceiling surfaces as ErrTooManySearchMatches, matching Query.
func (q *Querier) SearchMatches(ctx context.Context, accountID uuid.UUID, in methods.EmailQueryIn) ([]uint32, error) {
	if err := validateAccountID(accountID); err != nil {
		return nil, err
	}
	mc, slugs, err := q.get(ctx)
	if err != nil {
		return nil, err
	}
	folder, ok := slugs.Resolve(in.Filter.InMailbox)
	if !ok {
		return nil, ErrUnknownMailbox
	}
	uids, _, err := q.searchMatchUIDs(ctx, mc, folder, in)
	if err != nil {
		return nil, err
	}
	return uids, nil
}

// filterIsFolderView is true when every terminal field is empty and
// the filter has no operator tree. The root in_mailbox is part of
// every filter; this helper looks at whether anything other than
// in_mailbox is set.
func filterIsFolderView(f methods.Filter) bool {
	if len(f.Conditions) > 0 || f.Operator != "" {
		return false
	}
	if strings.TrimSpace(f.Text) != "" ||
		strings.TrimSpace(f.From) != "" ||
		strings.TrimSpace(f.To) != "" ||
		strings.TrimSpace(f.Cc) != "" ||
		strings.TrimSpace(f.Bcc) != "" ||
		strings.TrimSpace(f.Subject) != "" ||
		strings.TrimSpace(f.Body) != "" {
		return false
	}
	if f.HasAttachment != nil {
		return false
	}
	if f.Before != nil || f.After != nil {
		return false
	}
	return true
}

// pageUIDSlice returns the UIDs visible at (position, limit).
func pageUIDSlice(uids []uint32, position, limit uint32) []uint32 {
	if uint64(position) >= uint64(len(uids)) {
		return []uint32{}
	}
	limit = methods.ClampEmailQueryLimit(limit)
	start64 := uint64(position)
	end64 := start64 + uint64(limit)
	if end64 > uint64(len(uids)) {
		end64 = uint64(len(uids))
	}
	// #nosec G115 -- start64 <= uint64(len(uids)) (an int) so the cast cannot overflow.
	start := int(start64)
	// #nosec G115 -- end64 <= uint64(len(uids)) (an int) so the cast cannot overflow.
	end := int(end64)
	out := make([]uint32, end-start)
	copy(out, uids[start:end])
	return out
}

// ListHeadersForThreading implements methods.EmailQuerier.ListHeadersForThreading.
// It enumerates the selected mailbox with UID SEARCH so the JWZ pass
// sees the same UID range that filtered Email/query can return.
// Returns the empty slice when the mailbox has no messages.
func (q *Querier) ListHeadersForThreading(ctx context.Context, accountID uuid.UUID, mailboxID string) ([]maildom.Header, error) {
	if err := validateAccountID(accountID); err != nil {
		return nil, err
	}
	mc, slugs, err := q.get(ctx)
	if err != nil {
		return nil, err
	}
	folder, ok := slugs.Resolve(mailboxID)
	if !ok {
		return nil, ErrUnknownMailbox
	}
	headers, _, err := threadingHeadersForFolder(ctx, mc, folder)
	if err != nil {
		return nil, err
	}
	return headers, nil
}

// MailboxUIDValidity implements methods.EmailQuerier.MailboxUIDValidity.
// The adapter issues a read-only ListMessages with limit=0 to force
// the mailclient to SELECT (read-only) the folder, then reads the
// uidvalidity from CurrentFolder. The summary slice is discarded;
// callers that need both summaries and uidvalidity should use Query.
func (q *Querier) MailboxUIDValidity(ctx context.Context, accountID uuid.UUID, mailboxID string) (uint32, error) {
	if err := validateAccountID(accountID); err != nil {
		return 0, err
	}
	mc, slugs, err := q.get(ctx)
	if err != nil {
		return 0, err
	}
	folder, ok := slugs.Resolve(mailboxID)
	if !ok {
		return 0, ErrUnknownMailbox
	}
	if _, err := mc.ListMessages(ctx, folder, mailclient.ListMessagesOptions{Limit: 1}); err != nil {
		return 0, fmt.Errorf("mail/adapter: select folder: %w", err)
	}
	name, uidvalidity, hasFolder := mc.CurrentFolder()
	if !hasFolder || name != folder || uidvalidity == 0 {
		return 0, fmt.Errorf("mail/adapter: uidvalidity unavailable for %q", folder)
	}
	return uidvalidity, nil
}

// StateToken implements methods.EmailQuerier.StateToken and
// methods.EmailFetcher.StateToken. The token format is
// "state:<sha256-hex[0:12]>" of "slug|uidvalidity|count". Mailbox
// mutations bump count (mailclient's STATUS-based Messages counter)
// or, on rebuild, uidvalidity; either change flips the token so the
// SPA invalidates its cache.
//
// uidnext from the task spec is not exposed by mailclient and a wider
// IMAP STATUS round-trip is not justified for the Phase-1 SPA, so the
// token is derived from (uidvalidity, count). The two together still
// monotonically advance on any mailbox mutation we care about.
func (q *Querier) StateToken(ctx context.Context, accountID uuid.UUID, mailboxID string) (string, error) {
	if err := validateAccountID(accountID); err != nil {
		return "", err
	}
	mc, slugs, err := q.get(ctx)
	if err != nil {
		return "", err
	}
	folder, ok := slugs.Resolve(mailboxID)
	if !ok {
		return "", ErrUnknownMailbox
	}
	folders, err := mc.ListFolders(ctx)
	if err != nil {
		return "", fmt.Errorf("mail/adapter: list folders: %w", err)
	}
	var count uint32
	for _, f := range folders {
		if f.Name == folder {
			count = f.Messages
			break
		}
	}
	uidvalidity, err := q.MailboxUIDValidity(ctx, accountID, mailboxID)
	if err != nil {
		return "", err
	}
	return buildStateToken(mailboxID, uidvalidity, count), nil
}

// buildStateToken is the format used by Querier.StateToken and
// Fetcher.StateToken so both signatures agree on the wire shape.
func buildStateToken(slug string, uidvalidity, count uint32) string {
	raw := slug + "|" + strconv.FormatUint(uint64(uidvalidity), 10) + "|" + strconv.FormatUint(uint64(count), 10)
	sum := sha256.Sum256([]byte(raw))
	return "state:" + hex.EncodeToString(sum[:])[:12]
}

// Fetcher is the EmailFetcher adapter. The only state is the
// clientGetter; per-call slug resolution + uidvalidity validation keep
// every fetch tenant-safe even across reconnects.
type Fetcher struct {
	get            clientGetter
	verifier       SignatureVerifier
	receiptMatcher ReceiptMatcher
}

// ReceiptMatcher is the narrow surface Fetcher consumes to ingest an
// inbound MDN on the read path. Production wires *receipts.Matcher. The
// fetch path is the trigger because the metadata index consumer never
// carries raw bytes; a message is matched the first time the user opens
// it. ReceiptCreate is idempotent on (account, reporting_message_id), so
// re-opening the same MDN does not duplicate rows.
type ReceiptMatcher interface {
	Match(ctx context.Context, accountID uuid.UUID, raw []byte) (receipts.MessageReceipt, error)
}

// SignatureVerifier is the narrow surface Fetcher consumes to record
// inbound multipart/signed verification outcomes. Production wires
// *smime.Verifier together with *smime.SignatureRepo via a small
// adapter that does the persist. The Verify call runs on the fetch
// path, so implementations must keep verifier/persistence failures
// non-fatal and let the message render.
type SignatureVerifier interface {
	Verify(ctx context.Context, accountID uuid.UUID, mailbox string, uidvalidity, uid uint32, raw []byte)
}

// FetcherOption is the Fetcher's functional-options vehicle.
type FetcherOption func(*Fetcher)

// WithSignatureVerifier enables verify-on-read for inbound
// multipart/signed messages. The hook is best-effort: errors from
// Verify never propagate to FetchMessage.
func WithSignatureVerifier(v SignatureVerifier) FetcherOption {
	return func(f *Fetcher) {
		f.verifier = v
	}
}

// WithReceiptMatcher enables read-path MDN ingestion. When a fetched
// message is an MDN, the matcher links it to a pending receipt request
// and records a MessageReceipt. The hook is best-effort: a non-MDN
// message (ErrNotMDN) or any matcher error never blocks the fetch.
func WithReceiptMatcher(m ReceiptMatcher) FetcherOption {
	return func(f *Fetcher) {
		f.receiptMatcher = m
	}
}

// NewFetcher builds the production adapter wired through the session
// mailclient provider.
func NewFetcher(mc MailclientProvider, opts ...FetcherOption) *Fetcher {
	f := &Fetcher{get: providerGetter(mc)}
	for _, opt := range opts {
		if opt != nil {
			opt(f)
		}
	}
	return f
}

func newFetcherWithClient(client MailClientI, slugs *slugMap) *Fetcher {
	return &Fetcher{get: staticGetter(client, slugs)}
}

// FetchMessage implements methods.EmailFetcher.FetchMessage. The slug
// is resolved to a real folder, the folder is read-only SELECTed via
// the underlying mailclient (FetchMessage calls selectLocked), and
// the uidvalidity is validated before the message bytes are touched.
// The mailclient.Message is then translated to the JMAP-style
// map[string]any wire payload the SPA renders.
func (f *Fetcher) FetchMessage(ctx context.Context, accountID uuid.UUID, mailboxID string, uid, uidvalidity uint32, properties []string) (map[string]any, error) {
	if err := validateAccountID(accountID); err != nil {
		return nil, err
	}
	mc, slugs, err := f.get(ctx)
	if err != nil {
		return nil, err
	}
	folder, ok := slugs.Resolve(mailboxID)
	if !ok {
		return nil, ErrUnknownMailbox
	}
	// FetchMessage with markSeen=false uses BODY.PEEK and a read-only
	// selection, leaving flags untouched until the SPA explicitly flips
	// them via Email/set.
	msg, err := mc.FetchMessage(ctx, folder, uid, false)
	if err != nil {
		return nil, fmt.Errorf("mail/adapter: fetch message: %w", err)
	}
	name, currentUV, hasFolder := mc.CurrentFolder()
	if !hasFolder || name != folder {
		return nil, fmt.Errorf("mail/adapter: folder %q not selected after fetch", folder)
	}
	if currentUV != uidvalidity {
		return nil, ErrUIDValidityMismatch
	}
	if f.verifier != nil && len(msg.Raw) > 0 {
		f.verifier.Verify(ctx, accountID, mailboxID, uidvalidity, uid, msg.Raw)
	}
	if f.receiptMatcher != nil && len(msg.Raw) > 0 {
		f.matchReceipt(ctx, accountID, msg.Raw)
	}
	return messageToWire(msg, mailboxID, uidvalidity, properties), nil
}

// matchReceipt feeds a fetched message's raw bytes to the receipt
// matcher. Non-MDN messages (ErrNotMDN), MDNs with no Original-Message-ID
// (ErrMissingOriginatingID), and malformed reports (ErrMalformedMDN) are
// expected for ordinary mail and dropped silently; anything else is
// logged but never blocks the fetch.
func (f *Fetcher) matchReceipt(ctx context.Context, accountID uuid.UUID, raw []byte) {
	if _, err := f.receiptMatcher.Match(ctx, accountID, raw); err != nil {
		if errors.Is(err, receipts.ErrNotMDN) ||
			errors.Is(err, receipts.ErrMissingOriginatingID) ||
			errors.Is(err, receipts.ErrMalformedMDN) {
			return
		}
		slog.WarnContext(ctx, "mail/adapter: receipt match", "error", err)
	}
}

// StateToken implements methods.EmailFetcher.StateToken. The fetcher
// composes the same token Querier.StateToken emits so the SPA can
// cross-check Email/get + Email/query against one opaque token.
func (f *Fetcher) StateToken(ctx context.Context, accountID uuid.UUID, mailboxID string) (string, error) {
	if err := validateAccountID(accountID); err != nil {
		return "", err
	}
	mc, slugs, err := f.get(ctx)
	if err != nil {
		return "", err
	}
	folder, ok := slugs.Resolve(mailboxID)
	if !ok {
		return "", ErrUnknownMailbox
	}
	folders, err := mc.ListFolders(ctx)
	if err != nil {
		return "", fmt.Errorf("mail/adapter: list folders: %w", err)
	}
	var count uint32
	for _, fld := range folders {
		if fld.Name == folder {
			count = fld.Messages
			break
		}
	}
	if _, err := mc.ListMessages(ctx, folder, mailclient.ListMessagesOptions{Limit: 1}); err != nil {
		return "", fmt.Errorf("mail/adapter: select folder: %w", err)
	}
	name, uidvalidity, hasFolder := mc.CurrentFolder()
	if !hasFolder || name != folder || uidvalidity == 0 {
		return "", fmt.Errorf("mail/adapter: uidvalidity unavailable for %q", folder)
	}
	return buildStateToken(mailboxID, uidvalidity, count), nil
}

// Flagger is the EmailFlagger adapter. Each method resolves the slug,
// validates the uidvalidity, and forwards to the matching mailclient
// call. Flag toggles, moves, and deletes go through one common
// validation helper so a single drift between mailclient's wire shape
// and the adapter's contract is caught in one place.
type Flagger struct {
	get clientGetter
}

// NewFlagger builds the production adapter wired through the session
// mailclient provider.
func NewFlagger(mc MailclientProvider) *Flagger { return &Flagger{get: providerGetter(mc)} }

func newFlaggerWithClient(client MailClientI, slugs *slugMap) *Flagger {
	return &Flagger{get: staticGetter(client, slugs)}
}

// SetFlag implements methods.EmailFlagger.SetFlag.
func (f *Flagger) SetFlag(ctx context.Context, accountID uuid.UUID, mailboxID string, uid, uidvalidity uint32, flag string, value bool) error {
	if err := validateAccountID(accountID); err != nil {
		return err
	}
	mc, slugs, err := f.get(ctx)
	if err != nil {
		return err
	}
	folder, ok := slugs.Resolve(mailboxID)
	if !ok {
		return ErrUnknownMailbox
	}
	if err := selectAndValidateUIDValidity(ctx, mc, folder, uidvalidity); err != nil {
		return err
	}
	if err := mc.SetFlag(ctx, folder, uid, flag, value); err != nil {
		return fmt.Errorf("mail/adapter: set flag: %w", err)
	}
	return nil
}

// Move implements methods.EmailFlagger.Move.
func (f *Flagger) Move(ctx context.Context, accountID uuid.UUID, fromMailbox string, uid, uidvalidity uint32, toMailbox string) error {
	if err := validateAccountID(accountID); err != nil {
		return err
	}
	mc, slugs, err := f.get(ctx)
	if err != nil {
		return err
	}
	source, ok := slugs.Resolve(fromMailbox)
	if !ok {
		return ErrUnknownMailbox
	}
	target, ok := slugs.Resolve(toMailbox)
	if !ok {
		return ErrUnknownMailbox
	}
	if err := selectAndValidateUIDValidity(ctx, mc, source, uidvalidity); err != nil {
		return err
	}
	if err := mc.Move(ctx, source, uid, target); err != nil {
		return fmt.Errorf("mail/adapter: move: %w", err)
	}
	return nil
}

// Delete implements methods.EmailFlagger.Delete.
func (f *Flagger) Delete(ctx context.Context, accountID uuid.UUID, mailboxID string, uid, uidvalidity uint32, permanent bool) error {
	if err := validateAccountID(accountID); err != nil {
		return err
	}
	mc, slugs, err := f.get(ctx)
	if err != nil {
		return err
	}
	folder, ok := slugs.Resolve(mailboxID)
	if !ok {
		return ErrUnknownMailbox
	}
	if err := selectAndValidateUIDValidity(ctx, mc, folder, uidvalidity); err != nil {
		return err
	}
	if err := mc.Delete(ctx, folder, uid, permanent); err != nil {
		return fmt.Errorf("mail/adapter: delete: %w", err)
	}
	return nil
}

// selectAndValidateUIDValidity is the shared helper that resolves a
// folder by name, runs a small read-only SELECT (via ListMessages
// limit=0) to make the mailclient cache the UIDVALIDITY, and compares
// against the caller's expected value. A mismatch surfaces as
// ErrUIDValidityMismatch so the dispatcher can route the response to
// the SPA's "stale id" branch.
func selectAndValidateUIDValidity(ctx context.Context, mc MailClientI, folder string, expectedUIDValidity uint32) error {
	if expectedUIDValidity == 0 {
		return ErrUIDValidityMismatch
	}
	if _, err := mc.ListMessages(ctx, folder, mailclient.ListMessagesOptions{Limit: 1}); err != nil {
		return fmt.Errorf("mail/adapter: select folder: %w", err)
	}
	name, current, ok := mc.CurrentFolder()
	if !ok || name != folder || current == 0 {
		return fmt.Errorf("mail/adapter: uidvalidity unavailable for %q", folder)
	}
	if current != expectedUIDValidity {
		return ErrUIDValidityMismatch
	}
	return nil
}

// Sender is the production methods.Sender adapter. It resolves the
// identity, appends the signature, dispatches via mailclient.Send,
// and synthesises the returned email id from the Sent-folder
// coordinates the underlying client reports.
type Sender struct {
	get        clientGetter
	identities IdentityRepo
	agentBlobs AgentBlobFetcher
	smimeSign  SmimeSigner
	openpgpEnc OpenpgpEncryptor
	receipts   ReceiptRequester
}

// OpenpgpEncryptor rewrites a built MIME message into an RFC 3156
// multipart/encrypted message addressed to the trusted public keys of
// the given recipients. It resolves keys from the sender's ring and must
// fail closed (returning methods.ErrOpenpgpNoRecipientKey) when any
// recipient lacks a trusted key, so a message the user asked to encrypt
// never goes out in the clear. Encryption needs no private key, so this
// runs server-side without weakening the key-custody model.
type OpenpgpEncryptor interface {
	EncryptForRecipients(ctx context.Context, accountID uuid.UUID, recipients []string, raw []byte) ([]byte, error)
}

// SmimeSigner is the narrow surface Sender consumes to honour the
// compose-time SignSmime bit. Production wires *smime.Signer.
type SmimeSigner interface {
	Sign(ctx context.Context, accountID, identityID uuid.UUID, body []byte) ([]byte, error)
}

// ReceiptRequester records a pending read-receipt expectation after a
// successful send. Production wires *receipts.Repo. Recording is
// best-effort: the message already went out, so a recording failure is
// logged, not surfaced to the caller.
type ReceiptRequester interface {
	RequestCreate(ctx context.Context, in receipts.ReceiptRequest) (receipts.ReceiptRequest, error)
}

type SenderOption func(*Sender)

func WithAgentBlobFetcher(fetcher AgentBlobFetcher) SenderOption {
	return func(s *Sender) {
		s.agentBlobs = fetcher
	}
}

// WithSmimeSigner enables the SignSmime compose toggle by wiring the
// Sender to the domain smime.Signer. When the SendMessage carries
// SignSmime=true and the signer is present, the raw MIME envelope is
// wrapped in multipart/signed before SMTP submission.
func WithSmimeSigner(signer SmimeSigner) SenderOption {
	return func(s *Sender) {
		s.smimeSign = signer
	}
}

// WithOpenpgpEncryptor enables the server-side PGP/MIME encrypt path.
// When the SendMessage carries EncryptOpenpgp without SignOpenpgp, the
// fully built MIME message (body plus attachments) is encrypted to the
// recipients' trusted public keys and wrapped in multipart/encrypted
// before SMTP submission. Without it, an encrypt-only send fails closed
// with methods.ErrOpenpgpEncryptUnavailable.
func WithOpenpgpEncryptor(enc OpenpgpEncryptor) SenderOption {
	return func(s *Sender) {
		s.openpgpEnc = enc
	}
}

// WithReceiptRecorder enables the request-read-receipt compose toggle by
// wiring the Sender to a receipts request store. Without it, the toggle
// still stamps the Disposition-Notification-To header but no pending
// expectation is recorded (so inbound MDNs cannot be matched).
func WithReceiptRecorder(rr ReceiptRequester) SenderOption {
	return func(s *Sender) {
		s.receipts = rr
	}
}

// NewSender builds the production sender.
func NewSender(mc MailclientProvider, ids IdentityRepo, opts ...SenderOption) *Sender {
	s := &Sender{get: providerGetter(mc), identities: ids}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	return s
}

func newSenderWithClient(client MailClientI, slugs *slugMap, ids IdentityRepo) *Sender {
	return &Sender{get: staticGetter(client, slugs), identities: ids}
}

// Send implements methods.Sender.Send. The flow:
//
//  1. Resolve the identity (tenant-scoped, by accountID).
//  2. Append the signature to body_text + body_html.
//  3. Resolve uploaded blobs to byte-bearing SMTP attachments.
//  4. Hand the SendOptions to mailclient.Send.
//  5. Return the canonical id mailclient resolved for the Sent copy.
func (s *Sender) Send(ctx context.Context, accountID, identityID uuid.UUID, msg methods.SendMessage) (int64, string, error) {
	if err := validateAccountID(accountID); err != nil {
		return 0, "", err
	}
	if identityID == uuid.Nil {
		return 0, "", ErrInvalidAccountID
	}
	if s.identities == nil {
		return 0, "", errors.New("mail/adapter: sender identities not wired")
	}
	ident, err := s.identities.Get(ctx, accountID, identityID)
	if err != nil {
		return 0, "", fmt.Errorf("mail/adapter: load identity: %w", err)
	}
	if ident.ID == uuid.Nil {
		return 0, "", errors.New("mail/adapter: identity not found")
	}
	mc, slugs, err := s.get(ctx)
	if err != nil {
		return 0, "", err
	}
	_, sentSlug, err := ensureSentMailbox(ctx, mc, slugs)
	if err != nil {
		return 0, "", err
	}
	// serverSidePGPMIME is the encrypt-without-sign path: the browser
	// posts plaintext and the server encrypts the whole built entity
	// (body + attachments) to recipient public keys. Encrypt-with-sign and
	// sign-only stay on the inline-armor path, where the browser has
	// already produced the PGP armor.
	serverSidePGPMIME := msg.EncryptOpenpgp && !msg.SignOpenpgp

	bodyText := msg.BodyText
	bodyHTML := msg.BodyHTML
	// The identity signature is appended to the cleartext body for every
	// path except inline armor (signing): on the server-side PGP/MIME path
	// the signature is plaintext now and gets encrypted with the rest, and
	// for plain / S/MIME sends it goes out as usual. Appending to an
	// already-armored body would corrupt the PGP block.
	if !msg.SignOpenpgp {
		bodyText = appendTextSignature(bodyText, ident.SignatureText)
		bodyHTML = appendHTMLSignature(bodyHTML, ident.SignatureHTML)
	}
	// Fail closed on a crypto intent that cannot be honoured rather than
	// transmitting a message the user believes is protected.
	if msg.SignSmime && s.smimeSign == nil {
		return 0, "", methods.ErrSmimeSigningUnavailable
	}
	if serverSidePGPMIME {
		if s.openpgpEnc == nil {
			return 0, "", methods.ErrOpenpgpEncryptUnavailable
		}
		// S/MIME signing then PGP/MIME encryption cannot both be honoured
		// through the single post-build hook; rather than silently drop
		// the requested S/MIME signature, refuse the combination.
		if msg.SignSmime {
			return 0, "", methods.ErrSmimeSigningUnavailable
		}
	} else if msg.SignOpenpgp || msg.EncryptOpenpgp {
		if !openpgpBodyArmored(bodyText, bodyHTML, msg.SignOpenpgp, msg.EncryptOpenpgp) {
			return 0, "", methods.ErrOpenpgpBodyNotArmored
		}
		if msg.EncryptOpenpgp && len(msg.Attachments) > 0 {
			return 0, "", methods.ErrOpenpgpEncryptWithAttachments
		}
	}
	atts, err := s.materializeAttachments(ctx, accountID, msg.Attachments)
	if err != nil {
		return 0, "", err
	}
	sendOpts := mailclient.SendOptions{
		To:          msg.To,
		Cc:          msg.Cc,
		Bcc:         msg.Bcc,
		Subject:     msg.Subject,
		Body:        bodyText,
		HTML:        bodyHTML,
		InReplyTo:   msg.InReplyTo,
		References:  msg.References,
		Attachments: atts,
	}
	// Read-receipt requests need a stable Message-ID to correlate the
	// eventual MDN. Stamp one we control so the value we record matches
	// the header on the wire; without the toggle the SMTP server keeps
	// assigning the Message-ID as before.
	var receiptMessageID string
	if msg.RequestReceipt {
		receiptMessageID = newReceiptMessageID(ident.FromEmail)
		sendOpts.MessageID = receiptMessageID
		sendOpts.RequestReceipt = true
		sendOpts.ReceiptTo = ident.FromEmail
	}
	switch {
	case serverSidePGPMIME:
		// Encrypt the fully built entity (body + attachments) to the
		// recipients' trusted public keys. Bcc recipients are included so
		// they can decrypt even though the header is omitted from the
		// message.
		recipients := append(append(append([]string{}, msg.To...), msg.Cc...), msg.Bcc...)
		sendOpts.PostBuildHook = func(raw []byte) ([]byte, error) {
			return s.openpgpEnc.EncryptForRecipients(ctx, accountID, recipients, raw)
		}
	case msg.SignSmime && s.smimeSign != nil:
		sendOpts.PostBuildHook = func(raw []byte) ([]byte, error) {
			signed, signErr := s.smimeSign.Sign(ctx, accountID, identityID, raw)
			if signErr != nil {
				if errors.Is(signErr, smime.ErrNotFound) {
					return nil, methods.ErrSmimeSigningUnavailable
				}
				return nil, signErr
			}
			return signed, nil
		}
	}
	sent, err := mc.Send(ctx, sendOpts)
	if err != nil {
		return 0, "", fmt.Errorf("mail/adapter: send: %w", err)
	}
	sentAt := nowUnix()
	uidvalidity, uid, err := s.resolveSentCopy(sent)
	if err != nil {
		return 0, "", err
	}
	if msg.RequestReceipt && s.receipts != nil {
		s.recordReceiptRequest(ctx, accountID, identityID, receiptMessageID, msg, sentAt)
	}
	return sentAt, formatEmailID(sentSlug, uidvalidity, uid), nil
}

// resolveSentCopy returns the (uidvalidity, uid) of the Sent-folder copy. It
// trusts only mailclient's APPENDUID or Message-ID fallback result.
func (s *Sender) resolveSentCopy(sent mailclient.SentCopy) (uidvalidity uint32, uid uint32, err error) {
	if sent.UIDValidity != 0 && sent.UID != 0 {
		return sent.UIDValidity, sent.UID, nil
	}
	if !sent.Saved {
		return 0, 0, errors.New("mail/adapter: sent copy was not visible after send")
	}
	return 0, 0, errors.New("mail/adapter: sent copy uid was not resolved")
}

// openpgpBodyArmored reports whether the body carries only the PGP armor
// the requested operation produces in the browser. Encryption (with or
// without an inline signature) yields a "PGP MESSAGE" block; a sign-only
// send yields a "PGP SIGNED MESSAGE" cleartext block. A body missing the
// expected armor, or a parallel HTML alternative carrying cleartext,
// means the in-browser crypto never covered the full outgoing content.
func openpgpBodyArmored(bodyText, bodyHTML string, sign, encrypt bool) bool {
	if strings.TrimSpace(bodyHTML) != "" {
		return false
	}
	bodyText = strings.TrimSpace(bodyText)
	if encrypt {
		return hasOpenpgpArmor(bodyText, "PGP MESSAGE", "PGP MESSAGE")
	}
	if sign {
		return hasOpenpgpArmor(bodyText, "PGP SIGNED MESSAGE", "PGP SIGNATURE")
	}
	return true
}

func hasOpenpgpArmor(body, beginType, endType string) bool {
	return strings.HasPrefix(body, "-----BEGIN "+beginType+"-----") &&
		strings.HasSuffix(body, "-----END "+endType+"-----")
}

// recordReceiptRequest persists a pending read-receipt expectation. It
// runs only after the send succeeded, so failures are logged and
// swallowed: the message already went out, and a missing expectation
// only means an inbound MDN will show up unmatched (the matcher keeps
// unmatched rows for exactly this case).
func (s *Sender) recordReceiptRequest(ctx context.Context, accountID, identityID uuid.UUID, messageID string, msg methods.SendMessage, sentAt int64) {
	requestedTo := make([]string, 0, len(msg.To)+len(msg.Cc))
	requestedTo = append(requestedTo, msg.To...)
	requestedTo = append(requestedTo, msg.Cc...)
	id := identityID
	if _, err := s.receipts.RequestCreate(ctx, receipts.ReceiptRequest{
		EmailAccountID:       accountID,
		IdentityID:           &id,
		OriginatingMessageID: messageID,
		RequestedTo:          requestedTo,
		SentAt:               time.Unix(sentAt, 0).UTC(),
	}); err != nil {
		slog.WarnContext(ctx, "mail/adapter: record receipt request",
			"error", err, "message_id", messageID)
	}
}

// newReceiptMessageID mints an RFC 5322 Message-ID for a receipt-tracked
// send. The domain part follows the sender's address so the id reads as
// belonging to this mailbox; a random local part keeps it unique.
func newReceiptMessageID(fromEmail string) string {
	domain := "localhost"
	if at := strings.LastIndex(fromEmail, "@"); at >= 0 && at+1 < len(fromEmail) {
		domain = fromEmail[at+1:]
	}
	return fmt.Sprintf("<%s@%s>", uuid.NewString(), domain)
}

// materializeAttachments turns the agent content-addressed
// SendAttachment values into the byte-bearing mailclient.SendAttachment
// shape the SMTP path needs.
func (s *Sender) materializeAttachments(ctx context.Context, _ uuid.UUID, in []methods.SendAttachment) ([]mailclient.SendAttachment, error) {
	if len(in) == 0 {
		return nil, nil
	}
	out := make([]mailclient.SendAttachment, 0, len(in))
	for _, att := range in {
		filename := att.Filename
		mimeType := att.MIME
		var body []byte
		if att.BlobID != uuid.Nil {
			return nil, errors.New("mail/adapter: panel upload attachments are not available under agent storage")
		}
		var err error
		body, err = readAgentBlob(ctx, s.agentBlobs, att.SHA256)
		if err != nil {
			return nil, err
		}
		if mimeType == "" {
			mimeType = "application/octet-stream"
		}
		out = append(out, mailclient.SendAttachment{
			Filename:    filename,
			ContentType: mimeType,
			Body:        body,
		})
	}
	return out, nil
}

func ensureSentMailbox(ctx context.Context, mc MailClientI, slugs *slugMap) (string, string, error) {
	sentName, _, _, _ := mc.SpecialFolders()
	if sentName == "" {
		folders, err := mc.ListFolders(ctx)
		if err != nil {
			return "", "", fmt.Errorf("mail/adapter: list folders: %w", err)
		}
		slugs.RegisterFolders(folders)
		sentName, _, _, _ = mc.SpecialFolders()
	}
	if sentName == "" {
		return "", "", errors.New("mail/adapter: sent folder is not available")
	}
	sentSlug, ok := slugs.SlugFor(sentName)
	if !ok {
		sentSlug = slugFor(sentName)
		slugs.Set(sentSlug, sentName)
	}
	return sentName, sentSlug, nil
}

const maxSendAttachmentBytes int64 = 100 * 1024 * 1024

func readAgentBlob(ctx context.Context, blobs AgentBlobFetcher, sha256Hex string) ([]byte, error) {
	if blobs == nil {
		return nil, errors.New("mail/adapter: agent attachment storage not wired")
	}
	body, err := blobs.FetchAttachmentBlob(ctx, sha256Hex, maxSendAttachmentBytes)
	if err != nil {
		return nil, fmt.Errorf("mail/adapter: fetch agent attachment blob: %w", err)
	}
	if int64(len(body)) > maxSendAttachmentBytes {
		return nil, errors.New("mail/adapter: attachment size is out of bounds")
	}
	return body, nil
}

// appendTextSignature concatenates the plain-text signature onto the
// body. An empty signature is a no-op; a non-empty signature is
// preceded by a blank line so the body and signature do not merge
// visually.
func appendTextSignature(body, signature string) string {
	signature = strings.TrimRight(signature, " \t\r\n")
	if signature == "" {
		return body
	}
	if body == "" {
		return signature
	}
	if strings.HasSuffix(body, "\n") {
		return body + "\n" + signature
	}
	return body + "\n\n" + signature
}

// appendHTMLSignature concatenates the HTML signature onto the HTML
// body. Empty signatures are no-ops. Two HTML fragments are joined by
// a paragraph break so the rendered output mirrors the plaintext
// behaviour without leaking unbalanced tags.
func appendHTMLSignature(body, signature string) string {
	signature = strings.TrimSpace(signature)
	if signature == "" {
		return body
	}
	if body == "" {
		return signature
	}
	return body + "<br><br>" + signature
}

// ThreadLookup is the production methods.ThreadLookup adapter. It
// rebuilds the JWZ thread set for every known mailbox the session can
// see and returns the matches for the requested ids. Mailboxes with
// zero matches are skipped; the per-mailbox UIDVALIDITY is reported
// alongside so the SPA can construct valid email ids for hydration.
type ThreadLookup struct {
	get clientGetter
}

// NewThreadLookup builds the production adapter.
func NewThreadLookup(mc MailclientProvider) *ThreadLookup {
	return &ThreadLookup{get: providerGetter(mc)}
}

func newThreadLookupWithClient(client MailClientI, slugs *slugMap) *ThreadLookup {
	return &ThreadLookup{get: staticGetter(client, slugs)}
}

// LookupByIDs implements methods.ThreadLookup.LookupByIDs. Phase 1
// runs the thread builder once per mailbox; a future enhancement
// would consult a session-scoped thread cache so repeated Thread/get
// calls do not re-execute the JWZ pass. The cost is bounded by the
// session's mailbox count which is small for typical users.
func (l *ThreadLookup) LookupByIDs(ctx context.Context, accountID uuid.UUID, ids []string) ([]methods.ThreadLookupResult, error) {
	if err := validateAccountID(accountID); err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return nil, nil
	}
	mc, slugs, err := l.get(ctx)
	if err != nil {
		return nil, err
	}
	wanted := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if id == "" {
			continue
		}
		wanted[id] = struct{}{}
	}
	if len(wanted) == 0 {
		return nil, nil
	}
	// ListFolders refreshes the special-folder cache. Register the
	// returned folders locally too so Thread/get works even if the SPA
	// asks for a thread before a fresh Mailbox/get call.
	folders, err := mc.ListFolders(ctx)
	if err != nil {
		return nil, fmt.Errorf("mail/adapter: list folders: %w", err)
	}
	slugs.RegisterFolders(folders)
	out := make([]methods.ThreadLookupResult, 0, len(ids))
	for slug, folder := range slugs.Snapshot() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		threads, uidvalidity, err := buildThreadsForFolder(ctx, mc, folder)
		if err != nil {
			return nil, err
		}
		for _, th := range threads {
			if _, want := wanted[th.ID]; !want {
				continue
			}
			out = append(out, methods.ThreadLookupResult{
				ID:          th.ID,
				Thread:      th,
				MailboxID:   slug,
				UIDValidity: uidvalidity,
			})
			delete(wanted, th.ID)
			if len(wanted) == 0 {
				return out, nil
			}
		}
	}
	return out, nil
}

// MailboxLister is the production methods.MailboxLister adapter. The
// adapter is the canonical source for the per-session slug map; every
// other adapter's resolve call works because this method has been
// invoked at least once (the SPA calls Mailbox/get before any
// Email/* method).
type MailboxLister struct {
	get clientGetter
}

// NewMailboxLister builds the production adapter.
func NewMailboxLister(mc MailclientProvider) *MailboxLister {
	return &MailboxLister{get: providerGetter(mc)}
}

func newMailboxListerWithClient(client MailClientI, slugs *slugMap) *MailboxLister {
	return &MailboxLister{get: staticGetter(client, slugs)}
}

// ListMailboxes implements methods.MailboxLister.ListMailboxes. The
// adapter stamps slugs onto every returned mailbox and writes them
// into the per-session slug map as a side effect so subsequent
// Email/* adapters can translate slug -> folder name.
func (l *MailboxLister) ListMailboxes(ctx context.Context) ([]methods.Mailbox, error) {
	mc, slugs, err := l.get(ctx)
	if err != nil {
		return nil, err
	}
	folders, err := mc.ListFolders(ctx)
	if err != nil {
		return nil, fmt.Errorf("mail/adapter: list folders: %w", err)
	}
	slugs.RegisterFolders(folders)
	out := make([]methods.Mailbox, 0, len(folders))
	for _, f := range folders {
		if f.NoSelect {
			continue
		}
		slug := slugFor(f.Name)
		slugs.Set(slug, f.Name)
		out = append(out, methods.Mailbox{
			ID:         slug,
			Name:       f.Name,
			Role:       f.SpecialUse,
			Total:      f.Messages,
			Unread:     f.Unseen,
			SpecialUse: f.SpecialUse,
		})
	}
	return out, nil
}

// MailboxState reports a state token covering the whole mailbox set.
// The token combines every folder's (slug, uidvalidity, message
// count) so a change in any one folder flips the global state. The
// SPA polls this from Mailbox/changes; a change forces a refresh of
// Mailbox/get + Email/query for the affected folder.
type MailboxState struct {
	get clientGetter
}

// NewMailboxState builds the production adapter. The state token is
// computed lazily on every CurrentState call -- callers (Mailbox/get,
// Mailbox/changes) only invoke it once per RPC.
func NewMailboxState(mc MailclientProvider) *MailboxState {
	return &MailboxState{get: providerGetter(mc)}
}

func newMailboxStateWithClient(client MailClientI, slugs *slugMap) *MailboxState {
	return &MailboxState{get: staticGetter(client, slugs)}
}

// CurrentState implements methods.MailboxState.CurrentState. Returns
// a stable Phase-1 placeholder when no MailClient is bound to the
// context yet (e.g. the SPA is probing immediately after login) so
// the Mailbox/changes handler does not surface notImplemented on a
// steady-state poll.
func (s *MailboxState) CurrentState(ctx context.Context) (string, error) {
	mc, slugs, err := s.get(ctx)
	if err != nil {
		// Pre-session probe: fall back to the deterministic Phase-1
		// placeholder so the SPA's first changes poll sees a stable
		// token. A real change-tracking source lands in Phase 2.
		return "phase-1", nil //nolint:nilerr // documented: pre-session probe must not surface ErrMailclientUnavailable
	}
	folders, err := mc.ListFolders(ctx)
	if err != nil {
		return "", fmt.Errorf("mail/adapter: list folders: %w", err)
	}
	slugs.RegisterFolders(folders)
	var b strings.Builder
	for _, f := range folders {
		if f.NoSelect {
			continue
		}
		uidvalidity, err := currentFolderUIDValidity(ctx, mc, f.Name)
		if err != nil {
			return "", err
		}
		b.WriteString(slugFor(f.Name))
		b.WriteByte('|')
		b.WriteString(strconv.FormatUint(uint64(uidvalidity), 10))
		b.WriteByte('|')
		b.WriteString(strconv.FormatUint(uint64(f.Messages), 10))
		b.WriteByte('\n')
	}
	sum := sha256.Sum256([]byte(b.String()))
	return "state:" + hex.EncodeToString(sum[:])[:12], nil
}

func currentFolderUIDValidity(ctx context.Context, mc MailClientI, folder string) (uint32, error) {
	if _, err := mc.ListMessages(ctx, folder, mailclient.ListMessagesOptions{Limit: 1}); err != nil {
		return 0, fmt.Errorf("mail/adapter: select folder: %w", err)
	}
	name, uidvalidity, ok := mc.CurrentFolder()
	if !ok || name != folder || uidvalidity == 0 {
		return 0, fmt.Errorf("mail/adapter: uidvalidity unavailable for %q", folder)
	}
	return uidvalidity, nil
}

// IdentityGetter satisfies the methods.IdentityGetter contract over an
// IdentityRepo. The production wiring stamps *identity.Service here;
// tests pass a fake.
type IdentityGetter struct{ Identities IdentityRepo }

// NewIdentityGetter builds the adapter.
func NewIdentityGetter(ids IdentityRepo) *IdentityGetter {
	return &IdentityGetter{Identities: ids}
}

// IdentityGet returns true when the identity row exists and belongs to
// accountID. The repo enforces tenant scoping at the SQL boundary; the
// adapter only translates the (row, error) result to the (owned, error)
// shape methods.IdentityGetter expects.
func (a *IdentityGetter) IdentityGet(ctx context.Context, accountID, identityID uuid.UUID) (bool, error) {
	if a == nil || a.Identities == nil {
		return false, errors.New("mail/adapter: identity getter not wired")
	}
	if err := validateAccountID(accountID); err != nil {
		return false, err
	}
	ident, err := a.Identities.Get(ctx, accountID, identityID)
	if err != nil {
		if errors.Is(err, identity.ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	if ident.ID == uuid.Nil {
		return false, nil
	}
	return true, nil
}

// AttachmentFetcher is the production wmhttp.AttachmentFetcher. It
// resolves the mailbox slug against the session's own folder list and
// streams the part through mailclient.StreamAttachment, which checks
// UIDVALIDITY and reads the part under one connection lock. Every way the
// tuple can fail to name an attachment wraps wmhttp.ErrAttachmentNotFound.
type AttachmentFetcher struct {
	get clientGetter
}

// NewAttachmentFetcher builds the production adapter.
func NewAttachmentFetcher(mc MailclientProvider) *AttachmentFetcher {
	return &AttachmentFetcher{get: providerGetter(mc)}
}

func newAttachmentFetcherWithClient(client MailClientI, slugs *slugMap) *AttachmentFetcher {
	return &AttachmentFetcher{get: staticGetter(client, slugs)}
}

// StreamAttachment implements wmhttp.AttachmentFetcher. fn's own error
// stays detectable with errors.Is and is never classed as not found.
func (f *AttachmentFetcher) StreamAttachment(ctx context.Context, accountID uuid.UUID, mailboxID string, uidvalidity, uid uint32, part int, fn func(mailclient.AttachmentMeta, io.Reader) error) error {
	if err := validateAccountID(accountID); err != nil {
		return err
	}
	mc, slugs, err := f.get(ctx)
	if err != nil {
		return err
	}
	folder, ok := slugs.Resolve(mailboxID)
	if !ok {
		// A restored session has a fresh client and no folder cache, but
		// the browser may still hold download URLs issued before redial.
		folders, err := mc.ListFolders(ctx)
		if err != nil {
			return fmt.Errorf("mail/adapter: discover attachment mailbox: %w", err)
		}
		slugs.RegisterFolders(folders)
		folder, ok = slugs.Resolve(mailboxID)
	}
	if !ok {
		return fmt.Errorf("%w: %w", wmhttp.ErrAttachmentNotFound, ErrUnknownMailbox)
	}
	err = mc.StreamAttachment(ctx, folder, uidvalidity, uid, part, fn)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, mailclient.ErrUIDValidityMismatch):
		return fmt.Errorf("%w: %w", wmhttp.ErrAttachmentNotFound, ErrUIDValidityMismatch)
	case errors.Is(err, mailclient.ErrAttachmentNotFound):
		return fmt.Errorf("%w: %w", wmhttp.ErrAttachmentNotFound, err)
	default:
		return fmt.Errorf("mail/adapter: stream attachment: %w", err)
	}
}

// FolderLister exposes the discovered (sent, drafts, trash, junk)
// special-folder names so Session/me can pre-populate the SPA. The
// adapter forces a ListFolders pass on first call so the underlying
// mailclient.SpecialFolders cache is warm.
type FolderLister struct {
	get clientGetter
}

// NewFolderLister builds the adapter.
func NewFolderLister(mc MailclientProvider) *FolderLister {
	return &FolderLister{get: providerGetter(mc)}
}

func newFolderListerWithClient(client MailClientI, slugs *slugMap) *FolderLister {
	return &FolderLister{get: staticGetter(client, slugs)}
}

// ListSpecialFolders implements methods.FolderLister.ListSpecialFolders.
// Returns a non-nil map even on the empty-mailbox path so the
// Session/me handler can emit the field unconditionally.
func (l *FolderLister) ListSpecialFolders(ctx context.Context) (map[string]any, error) {
	mc, slugs, err := l.get(ctx)
	if err != nil {
		// Pre-session probe: keep the wire shape stable.
		return map[string]any{}, nil //nolint:nilerr // pre-session probe must not surface ErrMailclientUnavailable
	}
	folders, err := mc.ListFolders(ctx)
	if err != nil {
		return nil, fmt.Errorf("mail/adapter: list folders: %w", err)
	}
	slugs.RegisterFolders(folders)
	sent, trash, drafts, junk := mc.SpecialFolders()
	out := map[string]any{}
	for role, name := range map[string]string{
		"sent":   sent,
		"trash":  trash,
		"drafts": drafts,
		"junk":   junk,
	} {
		if name == "" {
			continue
		}
		slug, ok := slugs.SlugFor(name)
		if !ok {
			slug = slugFor(name)
			slugs.Set(slug, name)
		}
		out[role] = map[string]any{
			"id":   slug,
			"name": name,
		}
	}
	return out, nil
}

type accountLookupDB interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// AccountLookup resolves a login address to the active panel
// email_accounts row it belongs to.
type AccountLookup struct {
	db accountLookupDB
}

// NewAccountLookup builds the Postgres-backed lookup.
func NewAccountLookup(db accountLookupDB) *AccountLookup { return &AccountLookup{db: db} }

// ErrAccountLookupNotWired is returned when the wiring forgets to
// provide the panel database handle.
var ErrAccountLookupNotWired = errors.New("mail/adapter: account lookup not wired")

// FindByEmail returns the mailbox id, owner email and revocation version
// for active mailbox rows only. A deleted mailbox, one whose login is
// suspended, and a suspended or deleted domain or hosting account are
// treated the same as missing rows so login does not leak which part of
// the ownership chain failed.
func (l *AccountLookup) FindByEmail(ctx context.Context, email string) (uuid.UUID, string, uuid.UUID, error) {
	if l == nil || l.db == nil {
		return uuid.Nil, "", uuid.Nil, ErrAccountLookupNotWired
	}
	normalized := strings.ToLower(strings.TrimSpace(email))
	if normalized == "" {
		return uuid.Nil, "", uuid.Nil, nil
	}
	row := l.db.QueryRow(ctx, `
		SELECT e.id, lower(e.local_part || '@' || d.name), e.webmail_auth_version
		FROM email_accounts e
		JOIN domains d ON d.id = e.domain_id
		JOIN accounts a ON a.id = e.account_id
		WHERE lower(e.local_part || '@' || d.name) = $1
		  AND e.status = 'active'
		  AND NOT e.login_suspended
		  AND d.status = 'active'
		  AND a.status = 'active'
		LIMIT 1`, normalized)
	var accountID uuid.UUID
	var ownerEmail string
	var authVersion uuid.UUID
	if err := row.Scan(&accountID, &ownerEmail, &authVersion); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return uuid.Nil, "", uuid.Nil, nil
		}
		return uuid.Nil, "", uuid.Nil, fmt.Errorf("mail/adapter: lookup account: %w", err)
	}
	ownerEmail = strings.ToLower(strings.TrimSpace(ownerEmail))
	if accountID == uuid.Nil || ownerEmail == "" || authVersion == uuid.Nil {
		return uuid.Nil, "", uuid.Nil, nil
	}
	return accountID, ownerEmail, authVersion, nil
}

// MailclientFactory is the methods.MailclientFactory adapter the
// dispatcher hands Session/login. The factory dials IMAP and SMTP
// using the configured server and credentials and either stamps the
// live connection into the session pool (via the OnDial hook) or, for
// callers that only want a password check, closes the connection.
type MailclientFactory struct {
	IMAPHost    string
	IMAPPort    string
	SMTPHost    string
	SMTPPort    string
	InsecureTLS bool
	// RootCAFile verifies the IMAP/SMTP server certs against an internal
	// CA instead of disabling verification. Empty uses the system roots.
	RootCAFile string
	// TLSServerName verifies the IMAP/SMTP cert against this name instead
	// of the dial host. Set it to the mail host FQDN so an IP-dialed
	// bare-VM verifies the managed cert's DNS SAN without
	// InsecureTLS. Empty verifies against the dial host.
	TLSServerName string
	// SMTPImplicitTLS selects SMTPS for non-standard ports such as
	// GreenMail's 3465 fixture. Port 465 is implicit TLS regardless.
	SMTPImplicitTLS bool
	dial            func(context.Context, mailclient.Config) (*mailclient.MailClient, error)
	closeClient     func(*mailclient.MailClient) error
	// OnDial, when non-nil, is invoked with the live mailclient before
	// Dial returns. The wiring uses this to attach the connection to
	// the per-session pool so subsequent Email/* calls can reuse it.
	// Returning a non-nil error causes Dial to close the mailclient
	// and surface the error.
	OnDial func(ctx context.Context, mc *mailclient.MailClient) error
}

// NewMailclientFactory builds the production factory.
func NewMailclientFactory(imapHost, imapPort, smtpHost, smtpPort string, insecureTLS bool, rootCAFile string) *MailclientFactory {
	return &MailclientFactory{
		IMAPHost:    imapHost,
		IMAPPort:    imapPort,
		SMTPHost:    smtpHost,
		SMTPPort:    smtpPort,
		InsecureTLS: insecureTLS,
		RootCAFile:  rootCAFile,
		dial:        mailclient.Dial,
		closeClient: func(mc *mailclient.MailClient) error { return mc.Close() },
	}
}

// DialClient authenticates against IMAP and returns the live connection
// to the caller. Unlike Dial it neither runs the OnDial handoff nor
// closes the result: the caller owns the connection.
//
// The session pool uses this to rebuild a connection for a session whose
// cached client was lost (a webmail restart), so a valid session does not
// have to be signed out and back in. Recovered clients pass an empty password
// and a PasswordSource so decrypted credentials remain callback-scoped.
func (f *MailclientFactory) DialClient(
	ctx context.Context,
	email string,
	password string,
	passwordSource mailclient.PasswordSource,
) (*mailclient.MailClient, error) {
	if f == nil {
		return nil, errors.New("mail/adapter: nil mailclient factory")
	}
	dial := f.dial
	if dial == nil {
		dial = mailclient.Dial
	}
	return dial(ctx, f.ClientConfig(email, password, passwordSource))
}

// ClientConfig returns the mailclient.Config this factory dials with. The
// wiring layer uses it to open the second connection an IMAP IDLE watcher
// needs against the same server, with the same TLS settings, without
// duplicating the host configuration.
func (f *MailclientFactory) ClientConfig(
	email string,
	password string,
	passwordSource mailclient.PasswordSource,
) mailclient.Config {
	return mailclient.Config{
		IMAPHost:        f.IMAPHost,
		IMAPPort:        f.IMAPPort,
		SMTPHost:        f.SMTPHost,
		SMTPPort:        f.SMTPPort,
		Username:        email,
		Password:        password,
		PasswordSource:  passwordSource,
		InsecureTLS:     f.InsecureTLS,
		RootCAFile:      f.RootCAFile,
		TLSServerName:   f.TLSServerName,
		SMTPImplicitTLS: f.SMTPImplicitTLS,
	}
}

// Dial authenticates against IMAP using the configured server and the
// supplied credentials. When OnDial is set the live connection is
// handed off to the caller (typically the session pool); otherwise the
// connection is closed before Dial returns so the IMAP server sees a
// clean LOGOUT and the connection count stays predictable.
func (f *MailclientFactory) Dial(ctx context.Context, email, password string) error {
	if f == nil {
		return errors.New("mail/adapter: nil mailclient factory")
	}
	closeClient := f.closeClient
	if closeClient == nil {
		closeClient = func(mc *mailclient.MailClient) error { return mc.Close() }
	}
	mc, err := f.DialClient(ctx, email, password, nil)
	if err != nil {
		return err
	}
	if f.OnDial != nil {
		if hookErr := f.OnDial(ctx, mc); hookErr != nil {
			_ = closeClient(mc)
			return hookErr
		}
		return nil
	}
	// No pool hook wired -- the dialled client served only as a
	// password check. Closing keeps the IMAP connection count
	// predictable; the next Email/* call dials fresh.
	_ = closeClient(mc)
	return nil
}

// Compile-time guards confirming every adapter satisfies the matching
// methods.* interface. Production wiring relies on these; a drift in
// the methods package fails the build instead of a runtime panic.
var (
	_ methods.EmailQuerier   = (*Querier)(nil)
	_ methods.EmailFetcher   = (*Fetcher)(nil)
	_ methods.EmailFlagger   = (*Flagger)(nil)
	_ methods.Sender         = (*Sender)(nil)
	_ methods.ThreadLookup   = (*ThreadLookup)(nil)
	_ methods.MailboxLister  = (*MailboxLister)(nil)
	_ methods.MailboxState   = (*MailboxState)(nil)
	_ methods.IdentityGetter = (*IdentityGetter)(nil)

	_ wmhttp.AttachmentFetcher = (*AttachmentFetcher)(nil)
)
