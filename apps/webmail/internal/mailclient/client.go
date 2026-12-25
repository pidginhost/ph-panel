// Package mailclient is the webmail backend's IMAP+SMTP layer.
// One MailClient is created per authenticated session and holds
// a long-lived IMAP connection to the user's mailbox plus a small
// helper for SMTP submission. The webmail HTTP layer never deals
// with raw IMAP commands -- it calls into the typed methods here.
package mailclient

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/smtp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"github.com/emersion/go-message/charset"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/mailaddr"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/tlsutil"
)

// ErrUIDValidityMismatch means a persisted UID no longer belongs to
// the selected mailbox generation.
var ErrUIDValidityMismatch = errors.New("mailclient: uidvalidity mismatch")

// IsAuthenticationError reports whether err is a confirmed IMAP credential
// rejection. Callers use this to invalidate stale authenticated sessions
// without treating transport and server failures as bad passwords.
func IsAuthenticationError(err error) bool {
	var imapErr *imap.Error
	if !errors.As(err, &imapErr) {
		return false
	}
	if imapErr.Code == imap.ResponseCodeAuthenticationFailed ||
		imapErr.Code == imap.ResponseCodeAuthorizationFailed {
		return true
	}
	return strings.Contains(strings.ToLower(imapErr.Text), "authentication failed")
}

// Compile-time guard for UID conversions exposed through the adapter contract.
const _ uint32 = uint32(^imap.UID(0))

// APPEND hooks let cancellation regression tests place ctx cancellation in
// otherwise unobservable gaps. afterAppendCommandClose runs after the final
// APPEND response so committed drafts can still return their UID pair.
var (
	afterAppendCommandOpen  = func() {}
	afterAppendLiteralWrite = func() {}
	afterAppendCommandClose = func() {}
)

// dialSMTPContext lets cancellation tests use net.Pipe while production uses
// the context-aware network dialer.
var dialSMTPContext = (&net.Dialer{}).DialContext

type appendCommand = interface {
	Write([]byte) (int, error)
	Close() error
	Wait() (*imap.AppendData, error)
}

var newAppendCommand = func(client *imapclient.Client, folder string, size int64, options *imap.AppendOptions) appendCommand {
	return client.Append(folder, size, options)
}

// Config is the per-session IMAP/SMTP target. All four host
// fields are required -- there's no implicit STARTTLS fallback
// because we want the user's traffic encrypted from byte zero,
// even on the local loopback.
type Config struct {
	IMAPHost string // e.g. "mail.example.com"
	IMAPPort string // typically "993"
	SMTPHost string // e.g. "mail.example.com"
	SMTPPort string // typically "587"
	Username string // full address: user@domain
	Password string
	// PasswordSource reveals a password only for the duration of fn. It is
	// used by clients recovered from an encrypted session so the decrypted
	// value is not retained in Config. Password is used when this is nil.
	PasswordSource PasswordSource

	// InsecureTLS skips certificate verification on the IMAP and
	// SMTP dialers. Explicit dev/bootstrap opt-in only; defaults
	// false so a production dial fails closed rather than trusting
	// an unverified certificate carrying mailbox credentials. Prefer
	// RootCAFile to trust an internal CA instead of disabling
	// verification.
	InsecureTLS bool

	// RootCAFile is an optional PEM bundle used to verify the IMAP and
	// SMTP server certificates. Empty uses the system roots. Set it to
	// the internal CA that signs the mail host cert so verification
	// succeeds without disabling it.
	RootCAFile string

	// TLSServerName decouples the verified certificate name from the
	// dial host. On an IP-dialed bare-VM the managed mail host cert
	// carries the host FQDN but no IP SAN, so dialing IMAPHost="<ip>"
	// would fail verification against the IP.
	// Set this to the host FQDN so the client connects to the IP but
	// verifies the cert's FQDN SAN — full verification, no InsecureTLS,
	// no custom CA. Empty falls back to the dial host (FQDN deployments
	// are unaffected).
	TLSServerName string

	// rootCAs is the parsed RootCAFile, resolved once at Dial. nil means
	// system roots.
	rootCAs *x509.CertPool

	// SMTPImplicitTLS forces SMTPS (TLS from byte zero) instead of the
	// STARTTLS upgrade, regardless of port. The conventional SMTPS port 465
	// implies it; this flag covers submission daemons that serve implicit TLS
	// on a non-standard port (e.g. the greenmail test fixture on 3465).
	SMTPImplicitTLS bool
}

// PasswordSource must call fn synchronously. fn must not retain the password
// after it returns; the source owns the plaintext lifetime.
type PasswordSource func(ctx context.Context, fn func(password string) error) error

func (c Config) withPassword(ctx context.Context, fn func(string) error) error {
	if c.PasswordSource != nil {
		return c.PasswordSource(ctx, func(password string) error {
			if password == "" {
				return errors.New("password is required")
			}
			return fn(password)
		})
	}
	if c.Password == "" {
		return errors.New("password is required")
	}
	return fn(c.Password)
}

func (c Config) imapTLS() *tls.Config {
	return &tls.Config{
		ServerName: c.tlsServerName(c.IMAPHost),
		MinVersion: tls.VersionTLS12,
		RootCAs:    c.rootCAs,
		// #nosec G402 -- InsecureTLS is an explicit opt-in dev flag, never set in production.
		InsecureSkipVerify: c.InsecureTLS,
	}
}

func (c Config) smtpTLS() *tls.Config {
	return &tls.Config{
		ServerName: c.tlsServerName(c.SMTPHost),
		MinVersion: tls.VersionTLS12,
		RootCAs:    c.rootCAs,
		// #nosec G402 -- InsecureTLS is an explicit opt-in dev flag, never set in production.
		InsecureSkipVerify: c.InsecureTLS,
	}
}

// tlsServerName returns the certificate name to verify: the explicit
// TLSServerName override when set, otherwise the dial host.
func (c Config) tlsServerName(dialHost string) string {
	if c.TLSServerName != "" {
		return c.TLSServerName
	}
	return unbracketHost(dialHost)
}

// loadRootCAs resolves the RootCAFile into a certificate pool, failing closed on
// a misconfigured bundle. Thin wrapper over tlsutil so the mailclient tests can
// exercise it directly.
func loadRootCAs(file string) (*x509.CertPool, error) {
	return tlsutil.LoadRootCAs(file)
}

// MailClient owns an authenticated IMAP connection plus the cached
// credentials needed to dial SMTP submissions on demand. SMTP is
// not held open because postfix's submission daemon is cheap to
// reconnect to and a stateful SMTP session would block the goroutine
// per session.
type MailClient struct {
	cfg Config

	mu                 sync.Mutex
	imap               *imapclient.Client
	currentFolder      string
	currentReadOnly    bool
	currentUIDValidity uint32
	// currentMessages is the count the last SELECT returned. Read it only
	// right after a fresh select; later deliveries do not update it.
	currentMessages uint32

	// Close must interrupt an RPC holding mu. Connection replacement holds
	// both mu and connMu; Close only needs connMu to stop the current socket
	// and any reconnect, without waiting for an IMAP command to finish.
	connMu          sync.Mutex
	closed          bool
	reconnectCancel context.CancelFunc

	// sentFolder is the discovered \Sent special-use mailbox so
	// outbound APPEND lands somewhere visible. Populated by the
	// first ListFolders; an empty string means "no Sent folder
	// configured" -- Send will skip the APPEND in that case.
	sentFolder  string
	trashFolder string
	draftFolder string
	junkFolder  string

	// hierarchyDelim is the IMAP folder hierarchy separator reported
	// by LIST (commonly '/' or '.'). Captured on the first ListFolders
	// so folder create/rename can join a parent path to a child name
	// without guessing the separator. Zero means "not yet observed";
	// HierarchyDelimiter falls back to '/' in that case.
	hierarchyDelim rune

	// Phase 3 IDLE pub-sub. Lazily allocated via Idle() so existing
	// callers that never subscribe pay zero overhead.
	idleMu     sync.Mutex
	idleBroker *IdleBroker
	idleClosed bool
}

// Dial connects to IMAP, authenticates, and returns a ready-to-use
// MailClient. Errors out of band so the HTTP handler can surface
// "wrong password" vs "host unreachable" distinctly.
func Dial(ctx context.Context, cfg Config) (*MailClient, error) {
	if cfg.Username == "" || (cfg.Password == "" && cfg.PasswordSource == nil) {
		return nil, errors.New("username and password are required")
	}
	pool, err := loadRootCAs(cfg.RootCAFile)
	if err != nil {
		return nil, err
	}
	cfg.rootCAs = pool
	addr := serverAddress(cfg.IMAPHost, cfg.IMAPPort)
	dialer := &tls.Dialer{Config: cfg.imapTLS()}
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("imap dial %s: %w", addr, err)
	}
	c := imapclient.New(conn, &imapclient.Options{})
	if err := cfg.withPassword(ctx, func(password string) error {
		return loginWithContext(ctx, c, cfg.Username, password)
	}); err != nil {
		_ = c.Close()
		return nil, fmt.Errorf("imap login: %w", err)
	}
	return &MailClient{cfg: cfg, imap: c}, nil
}

func serverAddress(host, port string) string {
	return net.JoinHostPort(unbracketHost(host), port)
}

func unbracketHost(host string) string {
	if len(host) >= 2 && host[0] == '[' && host[len(host)-1] == ']' {
		return host[1 : len(host)-1]
	}
	return host
}

// loginWithContext runs IMAP LOGIN but abandons it if ctx is cancelled,
// closing the connection so a server that accepts the TCP/TLS handshake
// then stalls mid-LOGIN cannot block past the caller's deadline. The
// imapclient command API has no native context hook, and command creation
// itself can block while writing to the server, so run Login and Wait
// behind the same ctx race.
func loginWithContext(ctx context.Context, c *imapclient.Client, username, password string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() {
		done <- c.Login(username, password).Wait()
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		select {
		case err := <-done:
			return err
		default:
		}
		_ = c.Close() // unblocks Login/Wait in the goroutine
		_ = <-done    // reap the goroutine so it cannot leak
		return ctx.Err()
	}
}

// Close interrupts the IMAP connection and any reconnect. It does not send
// LOGOUT: an unresponsive server must not stall session cleanup. Safe to call
// multiple times.
func (m *MailClient) Close() error {
	m.connMu.Lock()
	defer m.connMu.Unlock()
	if m.closed {
		return nil
	}
	m.closed = true
	if m.reconnectCancel != nil {
		m.reconnectCancel()
	}
	m.closeIdleBroker()
	if m.imap != nil {
		if err := m.imap.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			return fmt.Errorf("imap close: %w", err)
		}
	}
	return nil
}

// Folder is the webmail-friendly view of an IMAP mailbox.
//
// SpecialUse is a slug derived from RFC 6154 LIST attributes:
// "inbox", "sent", "drafts", "trash", "junk", "archive", "all",
// "flagged" -- or "" for "ordinary folder". The webmail UI uses it
// to render icons + sort INBOX first.
type Folder struct {
	Name       string `json:"name"`
	SpecialUse string `json:"special_use,omitempty"`
	Messages   uint32 `json:"messages"`
	Unseen     uint32 `json:"unseen"`
	UIDNext    uint32 `json:"-"`
	NoSelect   bool   `json:"no_select,omitempty"`
}

// ListFolders returns every mailbox the IMAP server lists for the
// authenticated user, enriched with STATUS counts and special-use
// flags. The first call also caches the discovered \Sent / \Trash
// / \Drafts folders so Send can APPEND, and Delete can move to
// Trash, without re-running LIST every time.
func (m *MailClient) ListFolders(ctx context.Context) ([]Folder, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkAlive(ctx); err != nil {
		return nil, err
	}
	// A server that only speaks IMAP4rev1 (greenmail, older Dovecot) does NOT
	// silently ignore an unexpected RETURN token -- it rejects the whole
	// command -- so gate each RETURN item on its advertised capability and fall
	// back to a plain LIST + per-folder STATUS below.
	// Flush anything the server has queued for the selected mailbox before
	// reading counts. RFC 5819 lets a server answer LIST-STATUS for the
	// currently selected mailbox from the view it has already reported to this
	// session, so a delivery this connection has not been told about yet is
	// simply not counted -- which is why the sidebar sat one message behind
	// the message list. IMAP IDLE runs on its own connection now, so nothing
	// else prompts the RPC connection to catch up.
	// go-imap can still report a nil Mailbox after EXAMINE completes.
	if m.currentFolder != "" {
		if err := m.withIMAPCancelLocked(ctx, func() error {
			return m.imap.Noop().Wait()
		}); err != nil {
			return nil, fmt.Errorf("imap noop: %w", err)
		}
	}
	caps := m.imap.Caps()
	listOpts := &imap.ListOptions{}
	if caps.Has(imap.CapSpecialUse) {
		listOpts.ReturnSpecialUse = true
	}
	if caps.Has(imap.CapListStatus) {
		listOpts.ReturnStatus = &imap.StatusOptions{
			NumMessages: true,
			NumUnseen:   true,
			UIDNext:     true,
		}
	}
	mailboxes, err := m.imap.List("", "*", listOpts).Collect()
	if err != nil {
		return nil, fmt.Errorf("imap list: %w", err)
	}
	out := make([]Folder, 0, len(mailboxes))
	for _, mb := range mailboxes {
		if mb.Delim != 0 && m.hierarchyDelim == 0 {
			m.hierarchyDelim = mb.Delim
		}
		f := Folder{Name: mb.Mailbox}
		for _, attr := range mb.Attrs {
			switch attr {
			case imap.MailboxAttrNoSelect, imap.MailboxAttrNonExistent:
				f.NoSelect = true
			case imap.MailboxAttrSent:
				f.SpecialUse = "sent"
				if m.sentFolder == "" {
					m.sentFolder = mb.Mailbox
				}
			case imap.MailboxAttrTrash:
				f.SpecialUse = "trash"
				if m.trashFolder == "" {
					m.trashFolder = mb.Mailbox
				}
			case imap.MailboxAttrDrafts:
				f.SpecialUse = "drafts"
				if m.draftFolder == "" {
					m.draftFolder = mb.Mailbox
				}
			case imap.MailboxAttrJunk:
				f.SpecialUse = "junk"
				if m.junkFolder == "" {
					m.junkFolder = mb.Mailbox
				}
			case imap.MailboxAttrArchive:
				f.SpecialUse = "archive"
			case imap.MailboxAttrAll:
				f.SpecialUse = "all"
			case imap.MailboxAttrFlagged:
				f.SpecialUse = "flagged"
			}
		}
		// INBOX is special -- recognised by name (RFC 3501) rather
		// than by attribute. Always promoted so the UI sorts it
		// first and renders the right icon.
		if strings.EqualFold(mb.Mailbox, "INBOX") {
			f.SpecialUse = "inbox"
		}
		if mb.Status != nil {
			if mb.Status.NumMessages != nil {
				f.Messages = *mb.Status.NumMessages
			}
			if mb.Status.NumUnseen != nil {
				f.Unseen = *mb.Status.NumUnseen
			}
			f.UIDNext = uint32(mb.Status.UIDNext)
		} else if !f.NoSelect {
			// Server didn't honour LIST-STATUS -- issue a STATUS for
			// the folder. Best-effort: failures are logged but don't
			// block the whole listing.
			if st, sErr := m.imap.Status(mb.Mailbox, &imap.StatusOptions{
				NumMessages: true,
				NumUnseen:   true,
				UIDNext:     true,
			}).Wait(); sErr == nil && st != nil {
				if st.NumMessages != nil {
					f.Messages = *st.NumMessages
				}
				if st.NumUnseen != nil {
					f.Unseen = *st.NumUnseen
				}
				f.UIDNext = uint32(st.UIDNext)
			}
		}
		out = append(out, f)
	}
	// Default fallbacks: dovecot's autocreate-plugin lays down
	// Sent/Drafts/Trash but doesn't always tag them as special-
	// use. Use the names if no \Sent etc was seen.
	if m.sentFolder == "" {
		m.sentFolder = pickByName(out, "Sent")
	}
	if m.trashFolder == "" {
		m.trashFolder = pickByName(out, "Trash")
	}
	if m.draftFolder == "" {
		m.draftFolder = pickByName(out, "Drafts")
	}
	if m.junkFolder == "" {
		m.junkFolder = pickByName(out, "Junk", "Spam")
	}
	return out, nil
}

// pickByName returns the first matching folder name (case-
// insensitive). Empty string when none match.
func pickByName(folders []Folder, candidates ...string) string {
	for _, c := range candidates {
		for _, f := range folders {
			if strings.EqualFold(f.Name, c) {
				return f.Name
			}
		}
	}
	return ""
}

// MessageSummary is the row shown in the inbox/list view.
type MessageSummary struct {
	UID     uint32    `json:"uid"`
	Subject string    `json:"subject"`
	From    string    `json:"from"`
	To      string    `json:"to"`
	Date    time.Time `json:"date"`
	Flags   []string  `json:"flags"`
	Size    uint32    `json:"size"`
	Preview string    `json:"preview,omitempty"`
}

// ListMessagesOptions tunes the message listing.
type ListMessagesOptions struct {
	// Limit caps the page size; values <=0 use the default 50.
	// Capped at 200 -- this is a webmail UI, not a backup tool.
	Limit int
	// Offset is the number of messages to skip from the newest
	// end. 0 = newest. Used for pagination ("Load older").
	Offset int
	// Search, when non-empty, filters messages by the IMAP SEARCH
	// command. The query is matched against Subject, From, To,
	// Cc, and Body -- a deliberately broad TEXT search so users
	// don't have to learn IMAP search syntax.
	Search string
}

// ListMessages fetches a page of messages from `folder`. With
// Search empty it returns the newest Limit messages skipping
// Offset; with Search set the result is the matching set sorted
// newest-first, paged by Limit/Offset.
func (m *MailClient) ListMessages(ctx context.Context, folder string, opts ListMessagesOptions) ([]MessageSummary, error) {
	limit := opts.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	offset := opts.Offset
	if offset < 0 {
		offset = 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkAlive(ctx); err != nil {
		return nil, err
	}
	// m.imap.Mailbox() is not usable here: the client completes SELECT before
	// it publishes the mailbox, so it can still be nil or the previous folder.
	if err := m.selectFreshWithContextLocked(ctx, folder, true); err != nil {
		return nil, err
	}
	if m.currentMessages == 0 {
		return []MessageSummary{}, nil
	}

	var seqSet imap.NumSet
	if strings.TrimSpace(opts.Search) != "" {
		matches, err := m.imap.UIDSearch(&imap.SearchCriteria{
			Text: []string{opts.Search},
		}, nil).Wait()
		if err != nil {
			return nil, fmt.Errorf("imap search: %w", err)
		}
		uids := matches.AllUIDs()
		if len(uids) == 0 {
			return []MessageSummary{}, nil
		}
		// Pagination over a UID list: newest UID is generally
		// the largest. Sort descending and slice.
		for i, j := 0, len(uids)-1; i < j; i, j = i+1, j-1 {
			uids[i], uids[j] = uids[j], uids[i]
		}
		if offset >= len(uids) {
			return []MessageSummary{}, nil
		}
		end := offset + limit
		if end > len(uids) {
			end = len(uids)
		}
		uidSet := imap.UIDSet{}
		for _, u := range uids[offset:end] {
			uidSet.AddNum(u)
		}
		seqSet = uidSet
	} else {
		// Sequence-number window. seq 1 is the oldest; we want
		// newest, so the window ends at NumMessages - offset.
		end := m.currentMessages
		if uint32(offset) >= end { //nolint:gosec
			return []MessageSummary{}, nil
		}
		end -= uint32(offset) //nolint:gosec
		from := uint32(1)
		if end > uint32(limit) { //nolint:gosec
			from = end - uint32(limit) + 1 //nolint:gosec
		}
		s := imap.SeqSetNum()
		s.AddRange(from, end)
		seqSet = s
	}

	fetchOpts := &imap.FetchOptions{
		UID:          true,
		Flags:        true,
		Envelope:     true,
		InternalDate: true,
		RFC822Size:   true,
	}
	buffers, err := m.imap.Fetch(seqSet, fetchOpts).Collect()
	if err != nil {
		return nil, fmt.Errorf("imap fetch: %w", err)
	}
	summaries := make([]MessageSummary, 0, len(buffers))
	for _, buf := range buffers {
		// #nosec G115 -- RFC822Size is non-negative and bounded by IMAP server message size limits.
		s := MessageSummary{
			UID:   uint32(buf.UID),
			Size:  uint32(buf.RFC822Size),
			Date:  buf.InternalDate,
			Flags: stringFlags(buf.Flags),
		}
		if buf.Envelope != nil {
			s.Subject = decodeHeader(buf.Envelope.Subject)
			s.From = formatAddrs(buf.Envelope.From)
			s.To = formatAddrs(buf.Envelope.To)
			if !buf.Envelope.Date.IsZero() {
				s.Date = buf.Envelope.Date
			}
		}
		summaries = append(summaries, s)
	}
	// Newest first.
	for i, j := 0, len(summaries)-1; i < j; i, j = i+1, j-1 {
		summaries[i], summaries[j] = summaries[j], summaries[i]
	}
	return summaries, nil
}

// SearchUIDs runs an IMAP UID SEARCH against `folder` with the given
// criteria and returns the matching UIDs in newest-first order
// (largest UID first). It is the Phase 2 entry point for filtered
// Email/query: the adapter walks the criteria via
// adapter.buildSearchCriteria, hands the result here, and gets back
// the full candidate UID set before applying MaxSearchMatches and the
// MIME attachment post-filter.
//
// A nil criteria pointer is treated as the ALL search (matches every
// message in the folder). That mirrors imap.SearchCriteria's zero
// value semantics on the wire.
//
// Side effect: selects `folder` for read-only access via the same
// selectLocked path the other client methods use; the IMAP session is
// left selected when SearchUIDs returns.
func (m *MailClient) SearchUIDs(ctx context.Context, folder string, criteria *imap.SearchCriteria) ([]uint32, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkAlive(ctx); err != nil {
		return nil, err
	}
	if err := m.selectWithContextLocked(ctx, folder, true); err != nil {
		return nil, err
	}
	if criteria == nil {
		criteria = &imap.SearchCriteria{}
	}
	// Always issue the SEARCH rather than short-circuiting on the
	// client-cached m.imap.Mailbox().NumMessages. The cached counter
	// reflects whatever the IMAP server reported in the most recent
	// SELECT/EXAMINE response and can lag if untagged EXISTS updates
	// arrived after the cache snapshot but before this call. A
	// server-side SEARCH is the authoritative view of the current
	// folder contents and costs ~one round-trip on an empty mailbox.
	var matches *imap.SearchData
	if err := m.withIMAPCancelLocked(ctx, func() error {
		var searchErr error
		matches, searchErr = m.imap.UIDSearch(criteria, nil).Wait()
		return searchErr
	}); err != nil {
		return nil, fmt.Errorf("imap search: %w", err)
	}
	if matches == nil {
		return nil, errors.New("imap search: nil response")
	}
	raw := matches.AllUIDs()
	out := make([]uint32, 0, len(raw))
	for _, u := range raw {
		out = append(out, uint32(u))
	}
	// Sort descending (newest UID first) so paging from the head
	// of the slice produces the same ordering ListMessages already
	// returns. UID is monotonic per RFC 3501, so descending UID is
	// the canonical "newest first" proxy.
	sort.Slice(out, func(i, j int) bool { return out[i] > out[j] })
	return out, nil
}

// FetchSummariesByUIDs returns MessageSummary rows for exactly the
// UIDs the caller passes, in the same order. It is the partner of
// SearchUIDs: after the adapter has SEARCH-filtered + post-filtered +
// paginated a UID slice, it asks here for envelope/flag/size data so
// the SPA can render the inbox list. A UID with no live message on
// the server is silently dropped from the result; the caller treats
// the returned length as the live page size.
//
// The returned slice preserves the caller's UID order. IMAP servers
// are free to return FETCH results in any order; we re-sort against
// the input so paginated views (newest-first) stay deterministic.
func (m *MailClient) FetchSummariesByUIDs(ctx context.Context, folder string, uids []uint32) ([]MessageSummary, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkAlive(ctx); err != nil {
		return nil, err
	}
	if err := m.selectWithContextLocked(ctx, folder, true); err != nil {
		return nil, err
	}
	if len(uids) == 0 {
		return []MessageSummary{}, nil
	}
	uidSet := imap.UIDSet{}
	for _, u := range uids {
		if u == 0 {
			continue
		}
		uidSet.AddNum(imap.UID(u))
	}
	if len(uidSet) == 0 {
		return []MessageSummary{}, nil
	}
	fetchOpts := &imap.FetchOptions{
		UID:          true,
		Flags:        true,
		Envelope:     true,
		InternalDate: true,
		RFC822Size:   true,
	}
	var buffers []*imapclient.FetchMessageBuffer
	if err := m.withIMAPCancelLocked(ctx, func() error {
		var fetchErr error
		buffers, fetchErr = m.imap.Fetch(uidSet, fetchOpts).Collect()
		return fetchErr
	}); err != nil {
		return nil, fmt.Errorf("imap fetch: %w", err)
	}
	byUID := make(map[uint32]MessageSummary, len(buffers))
	for _, buf := range buffers {
		// #nosec G115 -- RFC822Size is non-negative and bounded by IMAP server message size limits.
		s := MessageSummary{
			UID:   uint32(buf.UID),
			Size:  uint32(buf.RFC822Size),
			Date:  buf.InternalDate,
			Flags: stringFlags(buf.Flags),
		}
		if buf.Envelope != nil {
			s.Subject = decodeHeader(buf.Envelope.Subject)
			s.From = formatAddrs(buf.Envelope.From)
			s.To = formatAddrs(buf.Envelope.To)
			if !buf.Envelope.Date.IsZero() {
				s.Date = buf.Envelope.Date
			}
		}
		byUID[s.UID] = s
	}
	out := make([]MessageSummary, 0, len(uids))
	for _, u := range uids {
		if s, ok := byUID[u]; ok {
			out = append(out, s)
		}
	}
	return out, nil
}

// Attachment is one decoded part -- name, MIME type, byte length,
// and the part path (the 1-based leaf index, e.g. "3") that
// StreamAttachment uses to re-fetch the body. We DON'T inline the
// bytes here because a 10 MB attachment in the message-detail JSON
// would punish the SPA on every render.
type Attachment struct {
	PartPath    string `json:"part_path"`
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	Size        int64  `json:"size"`
}

// Message is the body+headers view a tenant sees when opening
// a single email.
type Message struct {
	UID         uint32       `json:"uid"`
	MessageID   string       `json:"message_id,omitempty"`
	InReplyTo   string       `json:"in_reply_to,omitempty"`
	References  []string     `json:"references,omitempty"`
	Subject     string       `json:"subject"`
	From        string       `json:"from"`
	To          string       `json:"to"`
	Cc          string       `json:"cc,omitempty"`
	ReplyTo     string       `json:"reply_to,omitempty"`
	Date        time.Time    `json:"date"`
	Body        string       `json:"body"`
	HTML        string       `json:"html,omitempty"`
	Flags       []string     `json:"flags"`
	Attachments []Attachment `json:"attachments,omitempty"`
	// Raw is the full RFC 5322 envelope bytes returned by the
	// IMAP FETCH BODY[] selector. The S/MIME verifier consumes
	// this for multipart/signed messages; the SPA-facing wire
	// projection drops it via messageToWire so the JSON payload
	// stays small.
	Raw []byte `json:"-"`
}

// FetchMessage retrieves a single message by UID. The message is
// marked \Seen unless markSeen=false; non-marking paths use BODY.PEEK
// and a read-only mailbox selection so search/filter callers do not
// mutate candidate flags.
func (m *MailClient) FetchMessage(ctx context.Context, folder string, uid uint32, markSeen bool) (*Message, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkAlive(ctx); err != nil {
		return nil, err
	}
	if err := m.selectWithContextLocked(ctx, folder, !markSeen); err != nil {
		return nil, err
	}
	uidSet := imap.UIDSetNum(imap.UID(uid))
	bodySection := &imap.FetchItemBodySection{Peek: !markSeen}
	var buffers []*imapclient.FetchMessageBuffer
	if err := m.withIMAPCancelLocked(ctx, func() error {
		var fetchErr error
		buffers, fetchErr = m.imap.Fetch(uidSet, &imap.FetchOptions{
			UID:         true,
			Envelope:    true,
			Flags:       true,
			BodySection: []*imap.FetchItemBodySection{bodySection},
		}).Collect()
		return fetchErr
	}); err != nil {
		return nil, fmt.Errorf("imap fetch: %w", err)
	}
	if len(buffers) == 0 {
		return nil, fmt.Errorf("uid %d not found", uid)
	}
	buf := buffers[0]

	out := &Message{UID: uid, Flags: stringFlags(buf.Flags)}
	if buf.Envelope != nil {
		out.Subject = decodeHeader(buf.Envelope.Subject)
		out.From = formatAddrs(buf.Envelope.From)
		out.To = formatAddrs(buf.Envelope.To)
		out.Cc = formatAddrs(buf.Envelope.Cc)
		out.ReplyTo = formatAddrs(buf.Envelope.ReplyTo)
		out.Date = buf.Envelope.Date
		out.MessageID = strings.TrimSpace(buf.Envelope.MessageID)
		// IMAP envelope's InReplyTo is the parent's Message-ID list;
		// most messages have at most one. Concatenate so the SPA can
		// echo it back verbatim in a reply.
		out.InReplyTo = strings.TrimSpace(strings.Join(buf.Envelope.InReplyTo, " "))
	}

	for _, body := range buf.BodySection {
		if len(body.Bytes) == 0 {
			continue
		}
		if out.Raw == nil {
			out.Raw = append([]byte(nil), body.Bytes...)
		}
		parts, perr := parseDisplayParts(body.Bytes)
		if perr != nil {
			// Malformed inbound MIME: fall back to showing the raw
			// section as plain text rather than failing the whole
			// fetch on adversarial or truncated input.
			out.Body = string(body.Bytes)
			break
		}
		out.References = append(out.References, parts.References...)
		if out.Body == "" {
			out.Body = parts.Body
		}
		if out.HTML == "" {
			out.HTML = parts.HTML
		}
		out.Attachments = append(out.Attachments, parts.Attachments...)
	}

	if markSeen {
		if err := m.withIMAPCancelLocked(ctx, func() error {
			_, storeErr := m.imap.Store(uidSet, &imap.StoreFlags{
				Op:    imap.StoreFlagsAdd,
				Flags: []imap.Flag{imap.FlagSeen},
			}, nil).Collect()
			return storeErr
		}); err != nil {
			return nil, fmt.Errorf("imap store seen flag: %w", err)
		}
	}

	return out, nil
}

func isUserVisibleAttachmentPart(contentType string, contentTypeParams map[string]string, disposition string, dispositionParams map[string]string, contentID string) bool {
	contentType = strings.ToLower(strings.TrimSpace(contentType))
	disposition = strings.ToLower(strings.TrimSpace(disposition))
	if isNonUserVisibleMIMEPart(contentType) {
		return false
	}
	if disposition == "attachment" {
		return true
	}
	if strings.TrimSpace(contentID) != "" {
		return false
	}
	return dispositionParams["filename"] != "" || contentTypeParams["name"] != ""
}

func isNonUserVisibleMIMEPart(contentType string) bool {
	switch contentType {
	case "application/pkcs7-signature",
		"application/x-pkcs7-signature",
		"application/pgp-signature",
		"message/delivery-status",
		"message/disposition-notification",
		"text/rfc822-headers":
		return true
	default:
		return false
	}
}

// SetFlag adds or removes a flag on a message. Used by the SPA's
// star button (\Flagged), mark-unread (\Seen toggle), etc.
func (m *MailClient) SetFlag(ctx context.Context, folder string, uid uint32, flag string, on bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkAlive(ctx); err != nil {
		return err
	}
	if err := m.selectLocked(folder, false); err != nil {
		return err
	}
	op := imap.StoreFlagsAdd
	if !on {
		op = imap.StoreFlagsDel
	}
	_, err := m.imap.Store(imap.UIDSetNum(imap.UID(uid)), &imap.StoreFlags{
		Op:     op,
		Flags:  []imap.Flag{imap.Flag(flag)},
		Silent: true,
	}, nil).Collect()
	if err != nil {
		return fmt.Errorf("imap store: %w", err)
	}
	return nil
}

// Move moves a message to target. Uses the IMAP MOVE extension
// when the server advertises it (every modern dovecot does); falls
// back to COPY + \Deleted + UID EXPUNGE for ancient servers.
func (m *MailClient) Move(ctx context.Context, folder string, uid uint32, target string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkAlive(ctx); err != nil {
		return err
	}
	if err := m.selectLocked(folder, false); err != nil {
		return err
	}
	uidSet := imap.UIDSetNum(imap.UID(uid))
	if m.imap.Caps().Has(imap.CapMove) {
		_, err := m.imap.Move(uidSet, target).Wait()
		if err != nil {
			return fmt.Errorf("imap move: %w", err)
		}
		return nil
	}
	if _, err := m.imap.Copy(uidSet, target).Wait(); err != nil {
		return fmt.Errorf("imap copy: %w", err)
	}
	if _, err := m.imap.Store(uidSet, &imap.StoreFlags{
		Op:     imap.StoreFlagsAdd,
		Flags:  []imap.Flag{imap.FlagDeleted},
		Silent: true,
	}, nil).Collect(); err != nil {
		return fmt.Errorf("imap store \\Deleted: %w", err)
	}
	if m.imap.Caps().Has(imap.CapUIDPlus) {
		if err := m.imap.UIDExpunge(uidSet).Close(); err != nil {
			return fmt.Errorf("imap uid expunge: %w", err)
		}
	} else {
		if err := m.imap.Expunge().Close(); err != nil {
			return fmt.Errorf("imap expunge: %w", err)
		}
	}
	return nil
}

// Delete moves the message to Trash if a Trash folder is known,
// otherwise it sets \Deleted + EXPUNGE so it disappears from the
// current folder. The sentinel `permanent=true` forces immediate
// expunge regardless of Trash.
func (m *MailClient) Delete(ctx context.Context, folder string, uid uint32, permanent bool) error {
	if !permanent {
		m.mu.Lock()
		trash := m.trashFolder
		m.mu.Unlock()
		if trash != "" && !strings.EqualFold(folder, trash) {
			return m.Move(ctx, folder, uid, trash)
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkAlive(ctx); err != nil {
		return err
	}
	if err := m.selectLocked(folder, false); err != nil {
		return err
	}
	uidSet := imap.UIDSetNum(imap.UID(uid))
	if _, err := m.imap.Store(uidSet, &imap.StoreFlags{
		Op:     imap.StoreFlagsAdd,
		Flags:  []imap.Flag{imap.FlagDeleted},
		Silent: true,
	}, nil).Collect(); err != nil {
		return fmt.Errorf("imap store \\Deleted: %w", err)
	}
	if m.imap.Caps().Has(imap.CapUIDPlus) {
		if err := m.imap.UIDExpunge(uidSet).Close(); err != nil {
			return fmt.Errorf("imap uid expunge: %w", err)
		}
		return nil
	}
	if err := m.imap.Expunge().Close(); err != nil {
		return fmt.Errorf("imap expunge: %w", err)
	}
	return nil
}

// HierarchyDelimiter returns the IMAP folder separator observed on the
// last ListFolders, or '/' when none has been seen yet. Callers join a
// parent path to a child leaf with this rune to form a nested folder
// name.
func (m *MailClient) HierarchyDelimiter() rune {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.hierarchyDelim == 0 {
		return '/'
	}
	return m.hierarchyDelim
}

// CreateFolder creates an IMAP mailbox by its full (already
// parent-joined) name and subscribes to it so servers that hide
// unsubscribed mailboxes from LIST still surface it. A server that does
// not support SUBSCRIBE, or that auto-subscribes on CREATE, makes the
// subscribe a best-effort no-op.
func (m *MailClient) CreateFolder(ctx context.Context, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkAlive(ctx); err != nil {
		return err
	}
	if err := m.withIMAPCancelLocked(ctx, func() error {
		return m.imap.Create(name, nil).Wait()
	}); err != nil {
		return fmt.Errorf("imap create %q: %w", name, err)
	}
	_ = m.withIMAPCancelLocked(ctx, func() error {
		return m.imap.Subscribe(name).Wait()
	})
	return nil
}

// RenameFolder renames an IMAP mailbox. The caller supplies fully
// resolved raw names; building the new name (preserving the parent
// path) is the adapter's job.
func (m *MailClient) RenameFolder(ctx context.Context, oldName, newName string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkAlive(ctx); err != nil {
		return err
	}
	if err := m.leaveFolderForMailboxMutationLocked(ctx, oldName); err != nil {
		return err
	}
	if err := m.withIMAPCancelLocked(ctx, func() error {
		return m.imap.Rename(oldName, newName, nil).Wait()
	}); err != nil {
		return fmt.Errorf("imap rename %q -> %q: %w", oldName, newName, err)
	}
	return nil
}

// DeleteFolder removes an IMAP mailbox. The server deletes the mailbox
// and the messages it holds; callers guard any folders that must not be
// removed before reaching this layer.
func (m *MailClient) DeleteFolder(ctx context.Context, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkAlive(ctx); err != nil {
		return err
	}
	if err := m.leaveFolderForMailboxMutationLocked(ctx, name); err != nil {
		return err
	}
	_ = m.withIMAPCancelLocked(ctx, func() error {
		return m.imap.Unsubscribe(name).Wait()
	})
	if err := m.withIMAPCancelLocked(ctx, func() error {
		return m.imap.Delete(name).Wait()
	}); err != nil {
		return fmt.Errorf("imap delete %q: %w", name, err)
	}
	return nil
}

func (m *MailClient) leaveFolderForMailboxMutationLocked(ctx context.Context, name string) error {
	if m.currentFolder == "" || !strings.EqualFold(m.currentFolder, name) {
		return nil
	}
	if strings.EqualFold(name, "INBOX") {
		return nil
	}
	if err := m.selectWithContextModeLocked(ctx, "INBOX", true, true); err != nil {
		return fmt.Errorf("imap select INBOX before mutating %q: %w", name, err)
	}
	return nil
}

// SendOptions bundles the metadata Send needs to assemble the
// outbound message envelope. Body is plain text; HTML, when
// non-empty, is added as a multipart/alternative companion.
type SendOptions struct {
	// FromName is the display name in the From header. The address is
	// always the login, the only sender the server accepts.
	FromName string
	// ReplyTo is one mailbox, or empty.
	ReplyTo    string
	To         []string
	Cc         []string
	Bcc        []string
	Subject    string
	Body       string
	HTML       string
	InReplyTo  string
	References []string
	// Attachments are uploaded as multipart parts. The media type in
	// ContentType is taken at face value -- the SPA already shows
	// the user what they're attaching, and a misclassified
	// content-type rejection at the receiver is not a security
	// risk we need to defend against here.
	Attachments []SendAttachment
	// PostBuildHook, when set, receives the raw MIME envelope that
	// buildMIME produced and returns the bytes that Send should
	// actually submit to SMTP + APPEND to Sent. The S/MIME signing
	// path uses this to wrap the body in a multipart/signed entity
	// before submission. Returning a nil error + nil bytes leaves
	// the envelope unchanged.
	PostBuildHook func(raw []byte) ([]byte, error)
	// MessageID, when non-empty, is stamped as the message's Message-ID
	// header (angle brackets included by the caller). Send also stamps one
	// when it needs a stable id to resolve the Sent copy on servers that do
	// not return APPENDUID.
	MessageID string
	// RequestReceipt asks for a read receipt by emitting a
	// Disposition-Notification-To header. ReceiptTo is the mailbox that
	// should receive the MDN; when empty, Send falls back to the SMTP
	// username used in the From header.
	RequestReceipt bool
	ReceiptTo      string
}

// SendAttachment is one outbound part.
type SendAttachment struct {
	Filename    string
	ContentType string
	Body        []byte
}

// SentCopy identifies the Sent-folder copy of a delivered message. Saved is
// true when the Sent-folder APPEND completed. UID + UIDValidity come from the
// APPEND response (APPENDUID, RFC 4315) or the Message-ID fallback search.
type SentCopy struct {
	Saved       bool
	UID         uint32
	UIDValidity uint32
}

// Send hands an outbound message to the SMTP submission daemon
// and APPENDs a copy to the discovered Sent folder so the user
// has a record of what they sent. Append failures are non-fatal
// -- the message went out, the local copy is just bookkeeping. The
// returned SentCopy carries the appended message's UID when it can be
// resolved.
func (m *MailClient) Send(ctx context.Context, opts SendOptions) (SentCopy, error) {
	if len(opts.To)+len(opts.Cc)+len(opts.Bcc) == 0 {
		return SentCopy{}, errors.New("at least one recipient is required")
	}
	rcpts, err := sendRecipients(opts)
	if err != nil {
		return SentCopy{}, err
	}
	if opts.ReplyTo != "" {
		replyTo, err := mailaddr.ParseMailbox(opts.ReplyTo)
		if err != nil {
			return SentCopy{}, fmt.Errorf("mailclient: invalid reply-to address: %w", err)
		}
		opts.ReplyTo = replyTo.String()
	}
	m.mu.Lock()
	sent := m.sentFolder
	m.mu.Unlock()
	if sent != "" && strings.TrimSpace(opts.MessageID) == "" {
		msgID, err := generatedMessageID(m.cfg.Username, m.cfg.SMTPHost)
		if err != nil {
			return SentCopy{}, err
		}
		opts.MessageID = msgID
	}
	raw := buildMIME(m.cfg.Username, opts)
	raw, err = applyPostBuildHook(raw, opts.PostBuildHook)
	if err != nil {
		return SentCopy{}, err
	}
	if err := m.smtpSend(ctx, rcpts, raw); err != nil {
		return SentCopy{}, err
	}
	if sent == "" {
		return SentCopy{}, nil
	}
	uid, uidvalidity, err := m.appendCopy(ctx, sent, raw, []imap.Flag{imap.FlagSeen})
	if err != nil {
		// Don't surface as the call's primary error -- the message was
		// delivered. The user just won't see it in Sent if this happens
		// repeatedly. Saved=false tells callers not to infer a copy from a
		// concurrently-advanced Sent snapshot.
		if uid != 0 && uidvalidity != 0 {
			return SentCopy{Saved: true, UID: uid, UIDValidity: uidvalidity}, nil
		}
		return SentCopy{}, nil //nolint:nilerr // intentional: send succeeded, only the Sent-folder copy failed
	}
	return SentCopy{Saved: true, UID: uid, UIDValidity: uidvalidity}, nil
}

func sendRecipients(opts SendOptions) ([]string, error) {
	// Dedupe RCPT TO list. A user with alice@example.com in To
	// and again in Bcc would otherwise trigger postfix's
	// `duplicate recipient` reject; the message body still goes
	// to alice once via SMTP regardless of the Bcc dupe.
	seen := make(map[string]struct{})
	rcpts := make([]string, 0, len(opts.To)+len(opts.Cc)+len(opts.Bcc))
	for _, addr := range append(append(append([]string{}, opts.To...), opts.Cc...), opts.Bcc...) {
		parsed, err := mailaddr.ParseMailbox(addr)
		if err != nil {
			return nil, fmt.Errorf("mailclient: invalid recipient address %q: %w", addr, err)
		}
		address := parsed.Address
		k := strings.ToLower(address)
		if _, ok := seen[k]; ok {
			continue
		}
		seen[k] = struct{}{}
		rcpts = append(rcpts, address)
	}
	return rcpts, nil
}

func applyPostBuildHook(raw []byte, hook func([]byte) ([]byte, error)) ([]byte, error) {
	if hook == nil {
		return raw, nil
	}
	transformed, err := hook(raw)
	if err != nil {
		return nil, fmt.Errorf("mailclient: post-build hook: %w", err)
	}
	if transformed == nil {
		return raw, nil
	}
	return transformed, nil
}

// smtpSend is the network half of Send. Kept separate so the SPA's
// "save draft" action can reuse the same MIME builder without
// triggering submission.
func (m *MailClient) smtpSend(ctx context.Context, to []string, raw []byte) error {
	return m.cfg.withPassword(ctx, func(password string) error {
		return m.smtpSendWithPassword(ctx, to, raw, password)
	})
}

func (m *MailClient) smtpSendWithPassword(ctx context.Context, to []string, raw []byte, password string) error {
	addr := serverAddress(m.cfg.SMTPHost, m.cfg.SMTPPort)
	auth := smtp.PlainAuth("", m.cfg.Username, password, m.cfg.SMTPHost)
	tlsCfg := m.cfg.smtpTLS()
	// Port 465 is SMTPS -- TLS wraps the connection from byte 0.
	// 587 is SUBMISSION -- STARTTLS upgrades a plaintext socket.
	// Default to 587 in config; the implicit-TLS path here keeps
	// 465 (or an explicit SMTPImplicitTLS opt-in on a non-standard
	// port) working when an operator points us at a postfix
	// configured for smtps.
	implicitTLS := m.cfg.SMTPImplicitTLS || m.cfg.SMTPPort == "465"
	conn, err := dialSMTPContext(ctx, "tcp", addr)
	if err != nil {
		if implicitTLS {
			return fmt.Errorf("smtps dial: %w", err)
		}
		return fmt.Errorf("smtp dial: %w", err)
	}
	if implicitTLS {
		tlsConn := tls.Client(conn, tlsCfg)
		if err := tlsConn.HandshakeContext(ctx); err != nil {
			_ = conn.Close()
			return fmt.Errorf("smtps dial: %w", err)
		}
		conn = tlsConn
	}

	done := make(chan error, 1)
	go func() {
		client, err := smtp.NewClient(conn, m.cfg.SMTPHost)
		if err != nil {
			_ = conn.Close()
			if implicitTLS {
				done <- fmt.Errorf("smtps client: %w", err)
			} else {
				done <- fmt.Errorf("smtp client: %w", err)
			}
			return
		}
		if !implicitTLS {
			if err := client.StartTLS(tlsCfg); err != nil {
				_ = client.Close()
				done <- fmt.Errorf("starttls: %w", err)
				return
			}
		}
		defer client.Close() //nolint:errcheck
		if err := client.Auth(auth); err != nil {
			done <- fmt.Errorf("smtp auth: %w", err)
			return
		}
		if err := client.Mail(m.cfg.Username); err != nil {
			done <- fmt.Errorf("MAIL FROM: %w", err)
			return
		}
		for _, addr := range to {
			if err := client.Rcpt(addr); err != nil {
				done <- fmt.Errorf("RCPT TO %s: %w", addr, err)
				return
			}
		}
		w, err := client.Data()
		if err != nil {
			done <- fmt.Errorf("DATA: %w", err)
			return
		}
		if _, err := w.Write(raw); err != nil {
			done <- fmt.Errorf("write body: %w", err)
			return
		}
		if err := w.Close(); err != nil {
			done <- fmt.Errorf("close body: %w", err)
			return
		}
		done <- client.Quit()
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		_ = conn.Close()
		_ = <-done
		return ctx.Err()
	}
}

// appendCopy stores `raw` in the named folder with the given flags. Used by
// Send to drop a copy in Sent.
func (m *MailClient) appendCopy(ctx context.Context, folder string, raw []byte, flags []imap.Flag) (uid uint32, uidvalidity uint32, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.appendWithUIDLocked(ctx, folder, raw, flags)
}

// selectLocked switches the IMAP session to `folder` if it isn't
// already on it, in the requested read-only / read-write mode.
// Caller holds m.mu.
func (m *MailClient) selectLocked(folder string, readOnly bool) error {
	return m.selectWithContextLocked(context.Background(), folder, readOnly)
}

// selectWithContextLocked switches the IMAP session to `folder` and
// closes the connection if ctx is canceled while the SELECT is waiting.
// Caller holds m.mu.
func (m *MailClient) selectWithContextLocked(ctx context.Context, folder string, readOnly bool) error {
	return m.selectWithContextModeLocked(ctx, folder, readOnly, false)
}

// selectFreshWithContextLocked always issues SELECT even when the
// cached folder state says the session is already there.
func (m *MailClient) selectFreshWithContextLocked(ctx context.Context, folder string, readOnly bool) error {
	return m.selectWithContextModeLocked(ctx, folder, readOnly, true)
}

func (m *MailClient) selectWithContextModeLocked(ctx context.Context, folder string, readOnly bool, force bool) error {
	if !force && m.currentFolder == folder && m.currentReadOnly == readOnly {
		return nil
	}
	if err := m.withIMAPCancelLocked(ctx, func() error {
		// A failed SELECT deselects the previous mailbox. Keep the
		// selection if cancellation prevents sending the command.
		m.clearSelectionLocked()
		data, err := m.imap.Select(folder, &imap.SelectOptions{ReadOnly: readOnly}).Wait()
		if err != nil {
			return err
		}
		m.currentFolder = folder
		m.currentReadOnly = readOnly
		m.currentUIDValidity = data.UIDValidity
		m.currentMessages = data.NumMessages
		return nil
	}); err != nil {
		return fmt.Errorf("imap select %q: %w", folder, err)
	}
	return nil
}

func (m *MailClient) clearSelectionLocked() {
	m.currentFolder = ""
	m.currentReadOnly = false
	m.currentUIDValidity = 0
	m.currentMessages = 0
}

// withIMAPCancelLocked runs a blocking IMAP wait while the caller holds
// m.mu. The go-imap API has no context-aware waits; closing the client is the
// only way to unblock a command after the request context is canceled.
func (m *MailClient) withIMAPCancelLocked(ctx context.Context, op func() error) error {
	return m.withIMAPCancelLockedMode(ctx, true, op)
}

func (m *MailClient) withIMAPCancelLockedMode(ctx context.Context, precheck bool, op func() error) error {
	if precheck {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	if m.imap == nil {
		return errors.New("imap connection unavailable")
	}
	client := m.imap
	done := make(chan struct{})
	closeErr := make(chan error, 1)
	watchCtx := ctx.Done() != nil
	if !precheck && ctx.Err() != nil {
		watchCtx = false
	}
	if watchCtx {
		go func() {
			select {
			case <-ctx.Done():
				closeErr <- client.Close()
			case <-done:
				closeErr <- nil
			}
		}()
	}
	err := op()
	if watchCtx {
		close(done)
		_ = <-closeErr
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		m.dropIMAPConnectionLocked(client)
		return ctxErr
	}
	return err
}

// SpecialFolders returns the discovered mailbox names for the
// canonical roles. Empty strings mean "no mailbox tagged with
// this role" -- the SPA disables the Save Draft action when
// drafts is empty, etc. The struct is captured under the lock so
// concurrent ListFolders calls don't race a partial update.
func (m *MailClient) SpecialFolders() (sent, trash, drafts, junk string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sentFolder, m.trashFolder, m.draftFolder, m.junkFolder
}

// checkAlive errors if the underlying IMAP client has been Closed
// by the user, or transparently re-establishes the connection if
// dovecot dropped us for inactivity. Callers hold m.mu.
//
// Reconnecting is invisible to the caller: the next IMAP op runs
// on the new connection, and selectLocked re-issues SELECT for
// the cached folder. Search results / sequence numbers DO change
// across reconnects, so any in-flight pagination snapshot the
// SPA holds is logically stale -- but list operations always re-
// fetch, so the user sees correct data on the next render.
func (m *MailClient) checkAlive(ctx context.Context) error {
	m.connMu.Lock()
	closed := m.closed
	m.connMu.Unlock()
	if closed {
		return errors.New("mail client closed")
	}
	if m.imap == nil {
		return m.reconnectLocked(ctx)
	}
	// Cheap liveness probe -- the IMAP NOOP is a single round-trip
	// and doubles as a heartbeat the dovecot side doesn't object
	// to. We only run it when a connection has been idle for >5
	// minutes, otherwise every op pays a NOOP latency tax.
	select {
	case <-m.imap.Closed():
		return m.reconnectLocked(ctx)
	default:
	}
	return nil
}

// reconnectLocked re-dials the IMAP server with the cached
// credentials. selectLocked's cached folder is reset; the next
// op re-issues SELECT.
func (m *MailClient) reconnectLocked(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	m.connMu.Lock()
	if m.closed {
		m.connMu.Unlock()
		return errors.New("mail client closed")
	}
	m.reconnectCancel = cancel
	old := m.imap
	m.imap = nil
	m.clearSelectionLocked()
	m.connMu.Unlock()
	defer func() {
		m.connMu.Lock()
		m.reconnectCancel = nil
		m.connMu.Unlock()
	}()
	if old != nil {
		_ = old.Close()
	}
	addr := serverAddress(m.cfg.IMAPHost, m.cfg.IMAPPort)
	dialer := &tls.Dialer{Config: m.cfg.imapTLS()}
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return fmt.Errorf("imap reconnect: %w", err)
	}
	c := imapclient.New(conn, &imapclient.Options{})
	if err := m.cfg.withPassword(ctx, func(password string) error {
		return loginWithContext(ctx, c, m.cfg.Username, password)
	}); err != nil {
		_ = c.Close()
		return fmt.Errorf("imap reconnect login: %w", err)
	}
	m.connMu.Lock()
	defer m.connMu.Unlock()
	if m.closed {
		if err := c.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			return fmt.Errorf("imap close reconnect: %w", err)
		}
		return errors.New("mail client closed")
	}
	m.imap = c
	return nil
}

func (m *MailClient) dropIMAPConnectionLocked(client *imapclient.Client) {
	if client != nil {
		_ = client.Close()
	}
	m.clearIMAPConnectionLocked(client)
}

func (m *MailClient) clearIMAPConnectionLocked(client *imapclient.Client) {
	m.connMu.Lock()
	if m.imap == client {
		m.imap = nil
	}
	m.connMu.Unlock()
	m.clearSelectionLocked()
}

// formatAddrs joins one or more parsed envelope addresses into a
// "Name <user@host>, Name <user@host>" display string. RFC 2047
// encoded-words in the display name are decoded so the SPA shows
// readable names rather than raw MIME encoded-words.
func formatAddrs(addrs []imap.Address) string {
	parts := make([]string, 0, len(addrs))
	for _, a := range addrs {
		name := decodeHeader(a.Name)
		if name != "" {
			parts = append(parts, fmt.Sprintf("%s <%s@%s>", name, a.Mailbox, a.Host))
		} else {
			parts = append(parts, a.Mailbox+"@"+a.Host)
		}
	}
	return strings.Join(parts, ", ")
}

func stringFlags(in []imap.Flag) []string {
	out := make([]string, 0, len(in))
	for _, f := range in {
		out = append(out, string(f))
	}
	return out
}

// decodeHeader decodes any RFC 2047 encoded-words in a header
// value. Falls back to the raw input on decode errors so a
// malformed encoding doesn't blank the field in the UI.
func decodeHeader(s string) string {
	if s == "" {
		return s
	}
	dec := mime.WordDecoder{CharsetReader: charset.Reader}
	out, err := dec.DecodeHeader(s)
	if err != nil {
		return s
	}
	return out
}

// buildMIME assembles an RFC-822 message from SendOptions. Format
// branches:
//
//   - text-only: a single text/plain part with quoted-printable
//     encoding. Subject is RFC 2047 encoded if non-ASCII.
//   - text + html: multipart/alternative with two text parts.
//   - any attachments: multipart/mixed wrapping either of the
//     above as the first part, then one part per attachment with
//     base64 encoding.
//
// Threading headers (In-Reply-To / References) are emitted when
// the SPA passes them in -- replies preserve the conversation
// across receivers' threading heuristics.
func buildMIME(from string, opts SendOptions) []byte {
	var hdr bytes.Buffer
	enc := mime.QEncoding
	sender := from
	if name := strings.TrimSpace(opts.FromName); name != "" {
		sender = (&mail.Address{Name: name, Address: from}).String()
	}
	fmt.Fprintf(&hdr, "From: %s\r\n", sender)
	if opts.ReplyTo != "" {
		fmt.Fprintf(&hdr, "Reply-To: %s\r\n", opts.ReplyTo)
	}
	if len(opts.To) > 0 {
		fmt.Fprintf(&hdr, "To: %s\r\n", strings.Join(opts.To, ", "))
	}
	if len(opts.Cc) > 0 {
		fmt.Fprintf(&hdr, "Cc: %s\r\n", strings.Join(opts.Cc, ", "))
	}
	// Bcc is intentionally NOT emitted -- it must be omitted from
	// the actual message body per RFC 5322 section 3.6.3. SMTP RCPT TO
	// alone delivers the message to the bcc'd recipient.
	fmt.Fprintf(&hdr, "Subject: %s\r\n", enc.Encode("utf-8", opts.Subject))
	fmt.Fprintf(&hdr, "Date: %s\r\n", time.Now().UTC().Format(time.RFC1123Z))
	fmt.Fprintf(&hdr, "MIME-Version: 1.0\r\n")
	if opts.MessageID != "" {
		fmt.Fprintf(&hdr, "Message-ID: %s\r\n", opts.MessageID)
	}
	if opts.RequestReceipt {
		// The MDN comes back to the address named here; pin it to the
		// selected identity address when the caller supplied one.
		receiptTo := strings.TrimSpace(opts.ReceiptTo)
		if receiptTo == "" {
			receiptTo = from
		}
		fmt.Fprintf(&hdr, "Disposition-Notification-To: %s\r\n", receiptTo)
	}
	if ids := bracketMessageIDs([]string{opts.InReplyTo}); ids != "" {
		fmt.Fprintf(&hdr, "In-Reply-To: %s\r\n", ids)
	}
	if ids := bracketMessageIDs(opts.References); ids != "" {
		fmt.Fprintf(&hdr, "References: %s\r\n", ids)
	}

	body := buildBody(opts)

	hdr.Write(body.headers)
	hdr.WriteString("\r\n")
	hdr.Write(body.body)
	return hdr.Bytes()
}

// builtBody is the result of buildBody -- the Content-Type +
// related headers (without the trailing CRLF) and the body bytes
// (already including any nested multipart boundaries).
type builtBody struct {
	headers []byte
	body    []byte
}

func buildBody(opts SendOptions) builtBody {
	textPart := encodeTextPart("text/plain; charset=utf-8", opts.Body)
	if opts.HTML == "" && len(opts.Attachments) == 0 {
		return builtBody{
			headers: []byte("Content-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: quoted-printable\r\n"),
			body:    []byte(textPart),
		}
	}

	// Build the alternative (text + html) container if HTML is
	// present, otherwise the inner part is just the plaintext.
	var inner builtBody
	if opts.HTML != "" {
		altBoundary := newBoundary()
		htmlPart := encodeTextPart("text/html; charset=utf-8", opts.HTML)
		var alt bytes.Buffer
		fmt.Fprintf(&alt, "--%s\r\n", altBoundary)
		alt.WriteString("Content-Type: text/plain; charset=utf-8\r\n")
		alt.WriteString("Content-Transfer-Encoding: quoted-printable\r\n\r\n")
		alt.WriteString(textPart)
		alt.WriteString("\r\n")
		fmt.Fprintf(&alt, "--%s\r\n", altBoundary)
		alt.WriteString("Content-Type: text/html; charset=utf-8\r\n")
		alt.WriteString("Content-Transfer-Encoding: quoted-printable\r\n\r\n")
		alt.WriteString(htmlPart)
		alt.WriteString("\r\n")
		fmt.Fprintf(&alt, "--%s--\r\n", altBoundary)
		inner = builtBody{
			headers: fmt.Appendf(nil, "Content-Type: multipart/alternative; boundary=\"%s\"\r\n", altBoundary),
			body:    alt.Bytes(),
		}
	} else {
		inner = builtBody{
			headers: []byte("Content-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: quoted-printable\r\n"),
			body:    []byte(textPart),
		}
	}

	if len(opts.Attachments) == 0 {
		return inner
	}

	mixedBoundary := newBoundary()
	var mixed bytes.Buffer
	fmt.Fprintf(&mixed, "--%s\r\n", mixedBoundary)
	mixed.Write(inner.headers)
	mixed.WriteString("\r\n")
	mixed.Write(inner.body)
	mixed.WriteString("\r\n")
	for _, a := range opts.Attachments {
		fmt.Fprintf(&mixed, "--%s\r\n", mixedBoundary)
		// FormatMediaType quotes and encodes the filename. It returns an
		// empty string for a type it cannot write.
		mediaType, params, err := mime.ParseMediaType(a.ContentType)
		if err != nil {
			mediaType, params = "application/octet-stream", map[string]string{}
		}
		params["name"] = a.Filename
		ct := mime.FormatMediaType(mediaType, params)
		if ct == "" {
			ct = mime.FormatMediaType("application/octet-stream", map[string]string{"name": a.Filename})
		}
		fmt.Fprintf(&mixed, "Content-Type: %s\r\n", ct)
		fmt.Fprintf(&mixed, "Content-Disposition: %s\r\n", mime.FormatMediaType("attachment", map[string]string{"filename": a.Filename}))
		mixed.WriteString("Content-Transfer-Encoding: base64\r\n\r\n")
		mixed.WriteString(base64Wrap(a.Body))
		mixed.WriteString("\r\n")
	}
	fmt.Fprintf(&mixed, "--%s--\r\n", mixedBoundary)
	return builtBody{
		headers: fmt.Appendf(nil, "Content-Type: multipart/mixed; boundary=\"%s\"\r\n", mixedBoundary),
		body:    mixed.Bytes(),
	}
}

// encodeTextPart returns a quoted-printable rendering of text. The
// passed-in mediaType isn't used -- kept as a parameter for clarity
// at call sites that emit different MIME types in the same shape.
func encodeTextPart(_ string, text string) string {
	if text == "" {
		return ""
	}
	var buf bytes.Buffer
	w := quotedprintable.NewWriter(&buf)
	_, _ = w.Write([]byte(text))
	_ = w.Close()
	return buf.String()
}

// base64Wrap base64-encodes data with a 76-byte line wrap as
// required by RFC 2045 section 6.8 -- receivers that don't tolerate long
// lines (notably some legacy MTAs) silently truncate otherwise.
func base64Wrap(data []byte) string {
	enc := base64.StdEncoding.EncodeToString(data)
	const width = 76
	var b strings.Builder
	for i := 0; i < len(enc); i += width {
		end := i + width
		if end > len(enc) {
			end = len(enc)
		}
		b.WriteString(enc[i:end])
		b.WriteString("\r\n")
	}
	return b.String()
}

// newBoundary returns a multipart boundary string. We don't go
// fancy -- the standard random digit stream is fine for boundary
// uniqueness within a single message.
func newBoundary() string {
	w := multipart.NewWriter(io.Discard)
	out := w.Boundary()
	_ = w.Close()
	return out
}

// ThreadingHeader is the minimal per-message envelope needed by the
// JWZ threading algorithm. UID is the IMAP UID within the selected
// mailbox; Message-ID values are returned without angle brackets.
// References contains the bounded, parsed References message IDs;
// InReplyTo is the parent Message-ID list joined on whitespace,
// matching FetchMessage's behaviour.
type ThreadingHeader struct {
	UID        uint32
	MessageID  string
	InReplyTo  string
	References []string
	Subject    string
	Date       time.Time
	From       string
}

// CurrentFolder returns the most recently selected folder name plus
// its UIDVALIDITY. Used by callers that need a stable mailbox state
// token (e.g. to decide whether a cached UID is still valid). ok is
// false when no folder has been selected yet on this connection or
// when the connection has been transparently re-dialled and no
// follow-up op has re-selected.
func (m *MailClient) CurrentFolder() (name string, uidvalidity uint32, ok bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.currentFolder == "" || m.currentUIDValidity == 0 {
		return "", 0, false
	}
	return m.currentFolder, m.currentUIDValidity, true
}

// FetchHeadersForThreading returns the JWZ-relevant headers for the
// UID window [uidFrom, uidTo] in mailbox. It does not fetch bodies.
// The mailbox is opened read-only so the call has no side effects on
// \Seen. Results are returned in IMAP server order; callers that need
// a stable ordering should sort by UID or Date themselves.
func (m *MailClient) FetchHeadersForThreading(ctx context.Context, mailbox string, uidFrom, uidTo uint32) ([]ThreadingHeader, error) {
	if uidFrom == 0 || uidTo == 0 || uidFrom > uidTo {
		return nil, fmt.Errorf("fetch headers: invalid uid range [%d,%d]", uidFrom, uidTo)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkAlive(ctx); err != nil {
		return nil, err
	}
	if err := m.selectWithContextLocked(ctx, mailbox, true); err != nil {
		return nil, err
	}
	uidSet := imap.UIDSet{}
	uidSet.AddRange(imap.UID(uidFrom), imap.UID(uidTo))
	refsSection := &imap.FetchItemBodySection{
		Specifier:    imap.PartSpecifierHeader,
		HeaderFields: []string{"References"},
		Peek:         true,
	}
	var buffers []*imapclient.FetchMessageBuffer
	if err := m.withIMAPCancelLocked(ctx, func() error {
		var fetchErr error
		buffers, fetchErr = m.imap.Fetch(uidSet, &imap.FetchOptions{
			UID:         true,
			Envelope:    true,
			BodySection: []*imap.FetchItemBodySection{refsSection},
		}).Collect()
		return fetchErr
	}); err != nil {
		return nil, fmt.Errorf("imap fetch threading headers: %w", err)
	}
	out := make([]ThreadingHeader, 0, len(buffers))
	for _, buf := range buffers {
		h := ThreadingHeader{UID: uint32(buf.UID)} //nolint:gosec // IMAP UID is uint32 on the wire.
		for _, section := range buf.BodySection {
			h.References = append(h.References, parseReferencesHeader(section.Bytes)...)
		}
		if buf.Envelope != nil {
			h.MessageID = stripMessageIDBrackets(buf.Envelope.MessageID)
			h.InReplyTo = strings.Join(stripMessageIDBracketsList(buf.Envelope.InReplyTo), " ")
			h.Subject = decodeHeader(buf.Envelope.Subject)
			h.Date = buf.Envelope.Date
			h.From = formatAddrs(buf.Envelope.From)
		}
		out = append(out, h)
	}
	return out, nil
}

// displayParts is the subset of a parsed message the SPA renders: the
// plain-text and HTML body alternatives, the References chain, and the
// user-visible attachment descriptors.
type displayParts struct {
	Body        string
	HTML        string
	References  []string
	Attachments []Attachment
}

// parseDisplayParts walks a raw RFC 5322 message into displayParts. It
// reads untrusted inbound mail, so it must never panic; a malformed or
// truncated message is surfaced as an error the caller turns into a
// raw-body fallback. The first text/plain and text/html parts win; any
// part the attachment heuristic flags is recorded under the leaf index
// walkLeafParts assigns, which is the part id StreamAttachment serves.
func parseDisplayParts(raw []byte) (displayParts, error) {
	var out displayParts
	mr, err := newMIMEReader(raw)
	if err != nil {
		return out, err
	}
	// Pull References from the top-level header -- go-message's
	// envelope doesn't surface it; threading replies need it.
	if refs := mr.Header.Get("References"); refs != "" {
		for _, r := range strings.Fields(refs) {
			out.References = append(out.References, strings.TrimSpace(r))
		}
	}
	err = walkLeafParts(mr, func(index int, part *mimePart) error {
		cType, meta, isAttachment := classifyPart(part.Header)
		data, err := io.ReadAll(part.Body)
		if err != nil {
			return fmt.Errorf("mail part body: %w", err)
		}
		if isAttachment {
			out.Attachments = append(out.Attachments, Attachment{
				PartPath:    strconv.Itoa(index),
				Filename:    meta.Filename,
				ContentType: meta.ContentType,
				Size:        int64(len(data)),
			})
			return nil
		}
		switch {
		case strings.HasPrefix(cType, "text/plain") && out.Body == "":
			out.Body = string(data)
		case strings.HasPrefix(cType, "text/html") && out.HTML == "":
			out.HTML = string(data)
		}
		return nil
	})
	return out, err
}

// MaxThreadReferences caps the References entries kept per message.
// Threading uses the last entries, which name the closest ancestors.
// Retaining some older ancestry bridges parents in other folders, but
// the sender controls the list length, so it cannot grow without bound.
const MaxThreadReferences = 64

// maxMessageIDLen bounds one message ID. RFC 5322 limits a header line
// to 998 octets, and folding may not split an ID, so a longer token
// cannot come from a conforming sender.
const maxMessageIDLen = 998

// parseReferencesHeader extracts message IDs from the raw bytes of a
// fetched "References:" header section, without their angle brackets.
// Only well-formed "<left@right>" IDs count; other text, including the
// field name and folding whitespace, is skipped. At most the last
// MaxThreadReferences IDs are returned, oldest first. The scan is
// linear and keeps only positions until the end, so a multi-megabyte
// header costs neither quadratic time nor one string per token.
func parseReferencesHeader(raw []byte) []string {
	var ring [MaxThreadReferences][2]int
	kept, next := 0, 0
	for i := 0; i < len(raw); {
		open := bytes.IndexByte(raw[i:], '<')
		if open < 0 {
			break
		}
		open += i
		end := open + 1
		literal := false
		for end < len(raw) {
			// A no-fold domain literal may contain '<' and '>'. Whitespace
			// cannot occur in one; resume delimiter recovery on malformed mail.
			if raw[end] <= ' ' || raw[end] == 0x7f {
				literal = false
			}
			if !literal && (raw[end] == '>' || raw[end] == '<') {
				break
			}
			if raw[end] == '[' && end > open+1 && raw[end-1] == '@' {
				literal = true
			} else if raw[end] == ']' {
				literal = false
			}
			end++
		}
		if end >= len(raw) {
			break
		}
		if raw[end] == '<' {
			// A stray '<' opens a new candidate; restart there.
			i = end
			continue
		}
		i = end + 1
		if !validMessageID(raw[open+1 : end]) {
			continue
		}
		ring[next] = [2]int{open + 1, end}
		next = (next + 1) % MaxThreadReferences
		if kept < MaxThreadReferences {
			kept++
		}
	}
	if kept == 0 {
		return nil
	}
	out := make([]string, 0, kept)
	for k := 0; k < kept; k++ {
		pos := ring[(next-kept+k+MaxThreadReferences)%MaxThreadReferences]
		out = append(out, string(raw[pos[0]:pos[1]]))
	}
	return out
}

// validMessageID reports whether id (the text between the brackets) is
// a usable msg-id, using the same atom and no-fold-literal syntax as
// the IMAP envelope parser. UTF-8 is allowed (RFC 6532).
func validMessageID(id []byte) bool {
	if len(id) == 0 || len(id) > maxMessageIDLen || !utf8.Valid(id) {
		return false
	}
	at := bytes.IndexByte(id, '@')
	if at <= 0 || at == len(id)-1 {
		return false
	}
	if !validMessageIDAtom(id[:at]) {
		return false
	}
	right := id[at+1:]
	if right[0] != '[' {
		return validMessageIDAtom(right)
	}
	if right[len(right)-1] != ']' {
		return false
	}
	for _, c := range right[1 : len(right)-1] {
		if c <= ' ' || c == 0x7f || c == '[' || c == ']' || c == '\\' {
			return false
		}
	}
	return true
}

func validMessageIDAtom(atom []byte) bool {
	for _, c := range atom {
		if c <= ' ' || c == 0x7f {
			return false
		}
		switch c {
		case '(', ')', '[', ']', ';', '@', '\\', ',', '<', '>', '"', ':':
			return false
		}
	}
	return true
}

func stripMessageIDBrackets(id string) string {
	id = strings.TrimSpace(id)
	if len(id) >= 2 && id[0] == '<' && id[len(id)-1] == '>' {
		return strings.TrimSpace(id[1 : len(id)-1])
	}
	return id
}

func stripMessageIDBracketsList(ids []string) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		for _, field := range strings.Fields(id) {
			normalized := stripMessageIDBrackets(field)
			if normalized != "" {
				out = append(out, normalized)
			}
		}
	}
	return out
}

// bracketMessageIDs writes ids in header form. Clients send them back as
// they got them, without brackets. One id per line keeps a long thread
// under the line length limit.
func bracketMessageIDs(ids []string) string {
	out := stripMessageIDBracketsList(ids)
	for i, id := range out {
		out[i] = "<" + id + ">"
	}
	return strings.Join(out, "\r\n ")
}

// AppendDraft appends RFC 822 mail data to the discovered Drafts
// folder with the \Draft flag set and returns the resulting UID +
// UIDVALIDITY. When the server advertises UIDPLUS the values come
// straight from the APPEND response (APPENDUID); otherwise we fall
// back to a SEARCH for the appended Message-ID. When cancellation is
// observed after the literal has been written and closed, AppendDraft
// returns the UID pair with the context error so callers can persist
// the committed draft before surfacing cancellation. AppendDraft does
// not delete any prior draft UID -- callers are expected to persist
// the new UID first, then call DeleteDraftUID for the previous one.
func (m *MailClient) AppendDraft(ctx context.Context, raw []byte) (uid uint32, uidvalidity uint32, err error) {
	if len(raw) == 0 {
		return 0, 0, errors.New("draft message is empty")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	draft := m.draftFolder
	if draft == "" {
		return 0, 0, errors.New("draft folder is not available")
	}
	return m.appendWithUIDLocked(ctx, draft, raw, []imap.Flag{imap.FlagDraft})
}

// DeleteDraftUID marks the given UID in the Drafts folder as
// \Deleted and EXPUNGEs it only when the folder UIDVALIDITY still
// matches the persisted draft state. Uses UID EXPUNGE when the server
// advertises UIDPLUS so concurrent deletes on other UIDs are not
// affected; falls back to plain EXPUNGE otherwise. Errors are
// returned without retry; callers may schedule a background sweeper.
func (m *MailClient) DeleteDraftUID(ctx context.Context, uid uint32, expectedUIDValidity uint32) error {
	if uid == 0 {
		return errors.New("draft uid must be non-zero")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	draft := m.draftFolder
	if draft == "" {
		return errors.New("draft folder is not available")
	}
	return m.flagAndExpungeLocked(ctx, draft, uid, expectedUIDValidity, imap.FlagDeleted)
}

// appendWithUIDLocked is the shared APPEND helper for writes that need the
// appended message's UID.
// It must be called with m.mu held -- it touches the IMAP client and
// the cached folder state via selectLocked. The returned UID is
// guaranteed non-zero on success; the UIDVALIDITY is best-effort
// (zero when UIDPLUS isn't supported AND the server didn't advertise
// it via the prior SELECT).
func (m *MailClient) appendWithUIDLocked(ctx context.Context, folder string, raw []byte, flags []imap.Flag) (uid uint32, uidvalidity uint32, appendErr error) {
	if err := m.checkAlive(ctx); err != nil {
		return 0, 0, err
	}
	raw, msgID, err := m.ensureMessageID(raw)
	if err != nil {
		return 0, 0, err
	}
	var cmd appendCommand
	appendClient := m.imap
	startErr := m.withIMAPCancelLocked(ctx, func() error {
		cmd = newAppendCommand(appendClient, folder, int64(len(raw)), &imap.AppendOptions{
			Time:  time.Now(),
			Flags: flags,
		})
		return nil
	})
	if startErr != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			m.dropIMAPConnectionLocked(appendClient)
			return 0, 0, ctxErr
		}
		return 0, 0, fmt.Errorf("append start: %w", startErr)
	}
	afterAppendCommandOpen()
	if err := ctx.Err(); err != nil {
		m.dropIMAPConnectionLocked(appendClient)
		return 0, 0, err
	}
	dropAppendClient := newAppendClientDropper(appendClient)
	var data *imap.AppendData
	wroteLiteral, data, err := runAppendCommandLifecycle(ctx, dropAppendClient.close, cmd, raw)
	if err != nil {
		if wroteLiteral {
			dropAppendClient.logout()
		}
		if !wroteLiteral {
			dropAppendClient.close()
		}
		m.clearIMAPConnectionLocked(appendClient)
		return 0, 0, err
	}
	ctxErr := ctx.Err()
	if data != nil && data.UID != 0 {
		return uint32(data.UID), data.UIDValidity, ctxErr //nolint:gosec // IMAP UID is uint32 on the wire.
	}

	// UIDPLUS not supported -- fall back to SEARCH for the Message-ID
	// of the message we just appended. ensureMessageID generated one
	// before APPEND when the caller did not provide one.
	resultCtx := ctx
	var cancelResultCtx context.CancelFunc
	if ctxErr != nil {
		resultCtx, cancelResultCtx = context.WithDeadline(context.WithoutCancel(ctx), time.Now().Add(5*time.Second))
		defer cancelResultCtx()
	}
	if err := m.selectWithContextLocked(resultCtx, folder, false); err != nil {
		return 0, 0, err
	}
	var res *imap.SearchData
	if err := m.withIMAPCancelLocked(resultCtx, func() error {
		var searchErr error
		res, searchErr = m.imap.UIDSearch(&imap.SearchCriteria{
			Header: []imap.SearchCriteriaHeaderField{{Key: "Message-ID", Value: msgID}},
		}, nil).Wait()
		return searchErr
	}); err != nil {
		return 0, 0, fmt.Errorf("append fallback search: %w", err)
	}
	if res == nil {
		return 0, 0, errors.New("append: fallback search returned no result")
	}
	uids := res.AllUIDs()
	if len(uids) == 0 {
		return 0, 0, errors.New("append: appended message not found by Message-ID")
	}
	// Pick the largest UID -- newly-appended messages always get the
	// highest UID in the mailbox.
	maxUID := uids[0]
	for _, u := range uids[1:] {
		if u > maxUID {
			maxUID = u
		}
	}
	return uint32(maxUID), m.currentUIDValidity, ctxErr //nolint:gosec // IMAP UID is uint32 on the wire.
}

type appendClientDropper struct {
	client     *imapclient.Client
	closeOnce  sync.Once
	logoutOnce sync.Once
}

func newAppendClientDropper(client *imapclient.Client) *appendClientDropper {
	return &appendClientDropper{client: client}
}

func (d *appendClientDropper) close() {
	d.closeOnce.Do(func() {
		if d.client != nil {
			// Logout queues another IMAP command and can wait behind a stuck
			// APPEND encoder; Close is the hard cancellation path.
			_ = d.client.Close()
		}
	})
}

func (d *appendClientDropper) logout() {
	d.logoutOnce.Do(func() {
		if d.client != nil {
			_ = d.client.Logout()
		}
	})
	d.close()
}

func runAppendCommandLifecycle(ctx context.Context, abort func(), cmd interface {
	Write([]byte) (int, error)
	Close() error
	Wait() (*imap.AppendData, error)
}, raw []byte) (bool, *imap.AppendData, error) {
	if err := ctx.Err(); err != nil {
		return false, nil, err
	}
	stopWatch := watchAppendLifecycle(ctx, abort)
	watchStopped := false
	defer func() {
		if !watchStopped {
			stopWatch()
		}
	}()
	wroteLiteral, err := writeAndCloseAppendCommand(ctx, func() error {
		abort()
		return nil
	}, cmd, raw)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return wroteLiteral, nil, ctxErr
		}
		return wroteLiteral, nil, err
	}
	data, err := cmd.Wait()
	stopWatch()
	watchStopped = true
	afterAppendCommandClose()
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return true, nil, ctxErr
		}
		return true, nil, fmt.Errorf("append wait: %w", err)
	}
	return true, data, nil
}

func writeAndCloseAppendCommand(ctx context.Context, abort func() error, cmd interface {
	Write([]byte) (int, error)
	Close() error
}, raw []byte) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	stopWatch := watchAppendLifecycle(ctx, func() {
		_ = abort()
	})
	defer stopWatch()
	if _, err := cmd.Write(raw); err != nil {
		if closeErr := closeAppendCommand(cmd); closeErr != nil {
			return true, fmt.Errorf("append write: %w; close after failed write: %v", err, closeErr)
		}
		return true, fmt.Errorf("append write: %w", err)
	}
	afterAppendLiteralWrite()
	if err := closeAppendCommand(cmd); err != nil {
		return true, fmt.Errorf("append close: %w", err)
	}
	return true, nil
}

func watchAppendLifecycle(ctx context.Context, abort func()) func() {
	if ctx.Done() == nil {
		return func() {}
	}
	done := make(chan struct{})
	finished := make(chan struct{})
	var abortOnce sync.Once
	go func() {
		defer close(finished)
		select {
		case <-ctx.Done():
			abortOnce.Do(abort)
		case <-done:
		}
	}()
	return func() {
		close(done)
		<-finished
	}
}

func closeAppendCommand(cmd interface {
	Close() error
}) error {
	return cmd.Close()
}

// flagAndExpungeLocked is the shared "store \Deleted + EXPUNGE"
// helper for single-UID removal. Must be called with m.mu held.
// Uses UID EXPUNGE when UIDPLUS is advertised so concurrent deletes
// on other UIDs aren't disturbed; falls back to plain EXPUNGE
// (which is still scoped to the SELECTed folder) otherwise.
func (m *MailClient) flagAndExpungeLocked(ctx context.Context, folder string, uid uint32, expectedUIDValidity uint32, flag imap.Flag) error {
	if err := m.checkAlive(ctx); err != nil {
		return err
	}
	if err := m.selectFreshWithContextLocked(ctx, folder, false); err != nil {
		return err
	}
	if m.currentUIDValidity != expectedUIDValidity {
		return ErrUIDValidityMismatch
	}
	uidSet := imap.UIDSetNum(imap.UID(uid))
	if err := m.withIMAPCancelLocked(ctx, func() error {
		_, storeErr := m.imap.Store(uidSet, &imap.StoreFlags{
			Op:     imap.StoreFlagsAdd,
			Flags:  []imap.Flag{flag},
			Silent: true,
		}, nil).Collect()
		return storeErr
	}); err != nil {
		return fmt.Errorf("imap store %s: %w", flag, err)
	}
	hasUIDPlus, err := m.hasUIDPlusLocked(ctx)
	if err != nil {
		return fmt.Errorf("imap capability check: %w", err)
	}
	if hasUIDPlus {
		if err := m.withIMAPCancelLocked(ctx, func() error {
			return m.imap.UIDExpunge(uidSet).Close()
		}); err != nil {
			return fmt.Errorf("imap uid expunge: %w", err)
		}
		return nil
	}
	if err := m.withIMAPCancelLocked(ctx, func() error {
		return m.imap.Expunge().Close()
	}); err != nil {
		return fmt.Errorf("imap expunge: %w", err)
	}
	return nil
}

func (m *MailClient) hasUIDPlusLocked(ctx context.Context) (bool, error) {
	var caps imap.CapSet
	if err := m.withIMAPCancelLocked(ctx, func() error {
		caps = m.imap.Caps()
		return nil
	}); err != nil {
		return false, err
	}
	return caps.Has(imap.CapUIDPlus), nil
}

func (m *MailClient) ensureMessageID(raw []byte) ([]byte, string, error) {
	msgID := extractMessageID(raw)
	if strings.ContainsAny(msgID, "\r\n") {
		return nil, "", errors.New("append: message-id contains a line break")
	}
	if msgID != "" {
		return raw, msgID, nil
	}
	if !hasHeaderTerminator(raw) {
		return nil, "", errors.New("append: draft message is missing header terminator")
	}
	msgID, err := generatedMessageID(m.cfg.Username, m.cfg.SMTPHost)
	if err != nil {
		return nil, "", err
	}
	prefix := []byte("Message-ID: " + msgID + "\r\n")
	out := make([]byte, 0, len(prefix)+len(raw))
	out = append(out, prefix...)
	out = append(out, raw...)
	return out, msgID, nil
}

func hasHeaderTerminator(raw []byte) bool {
	return bytes.Contains(raw, []byte("\r\n\r\n")) || bytes.Contains(raw, []byte("\n\n"))
}

func generatedMessageID(username, fallbackHost string) (string, error) {
	var random [18]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", fmt.Errorf("generate message-id: %w", err)
	}
	token := base64.RawURLEncoding.EncodeToString(random[:])
	return fmt.Sprintf("<%d.%s@%s>", time.Now().UTC().UnixNano(), token, messageIDDomain(username, fallbackHost)), nil
}

func messageIDDomain(username, fallbackHost string) string {
	domain := strings.TrimSpace(fallbackHost)
	if at := strings.LastIndexByte(username, '@'); at >= 0 && at < len(username)-1 {
		domain = strings.TrimSpace(username[at+1:])
	}
	domain = strings.ToLower(strings.Trim(domain, "[]"))
	var b strings.Builder
	for _, r := range domain {
		switch {
		case r >= 'a' && r <= 'z':
			b.WriteRune(r)
		case r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '.' || r == '-':
			b.WriteRune(r)
		}
	}
	out := strings.Trim(b.String(), ".-")
	if out == "" {
		return "webmail.local"
	}
	return out
}

// extractMessageID pulls the Message-ID header value without angle
// brackets out of raw RFC 822 bytes. Returns "" when absent.
// Header field names are case-insensitive (RFC 5322 section 1.2.2); folded
// continuation lines are joined on whitespace.
func extractMessageID(raw []byte) string {
	// Cap the search at the header/body separator so we don't scan
	// megabytes of body for a header that doesn't exist.
	end := bytes.Index(raw, []byte("\r\n\r\n"))
	if end < 0 {
		end = bytes.Index(raw, []byte("\n\n"))
	}
	if end < 0 {
		end = len(raw)
	}
	headerBlock := string(raw[:end])
	lines := strings.Split(headerBlock, "\n")
	for i := 0; i < len(lines); i++ {
		line := strings.TrimRight(lines[i], "\r")
		colon := strings.IndexByte(line, ':')
		if colon < 0 {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(line[:colon]), "Message-ID") {
			continue
		}
		value := strings.TrimSpace(line[colon+1:])
		// Stitch folded continuation lines onto the value.
		for j := i + 1; j < len(lines); j++ {
			next := lines[j]
			if next == "" || (next[0] != ' ' && next[0] != '\t') {
				break
			}
			value += " " + strings.TrimSpace(strings.TrimRight(next, "\r"))
		}
		return stripMessageIDBrackets(value)
	}
	return ""
}
