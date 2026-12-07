// Package adapter — slug map utilities.
//
// The webmail wire shape never exposes raw IMAP folder names: every
// mailbox is addressed by a path-safe slug computed as
// "mbox-" + base64url(sha256(name))[0:12]. Adapters need a way to
// translate the slug back into the real folder name when they receive
// a request like Email/get with id "m:mbox-abc:42:7". Folder lists are
// per-session (one MailClient per session) so the map is keyed on the
// MailClient instance.
//
// We use a package-level registry keyed by the *MailClient pointer.
// Entries are populated on every ListFolders call (via MailboxLister)
// and consulted by every other adapter. When the MailClient is closed
// the entry becomes unreachable and the registry leaks for the
// process lifetime; sessions are short-lived enough that this is
// acceptable. A future enhancement could attach the map directly to
// the MailClient (changes to internal/mailclient) but that violates
// the T19 constraint that adapters must not alter mailclient.
package adapter

import (
	"crypto/sha256"
	"encoding/base64"
	"sync"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/mailclient"
)

// slugPrefix matches the canonical mailbox slug computed by
// methods.MailboxSlug. Keeping the prefix here avoids an import cycle
// with the methods package while still pinning the wire shape.
const slugPrefix = "mbox-"

// slugLen is the digest fragment length used by both
// methods.MailboxSlug and this package's slugFor. The two must stay in
// sync; if methods.MailboxSlug changes the value, this constant moves
// with it.
const slugLen = 12

// slugMap holds the bidirectional name<->slug mapping for one
// MailClient. The map is populated by MailboxLister.ListMailboxes and
// consulted by every other adapter via Resolve / SlugFor.
//
// Two maps share one mutex so the (slug -> name, name -> slug) pair
// is always observed consistently. Reads are common; writes happen at
// most once per ListFolders, so a single sync.RWMutex would be a
// micro-optimisation we don't need.
type slugMap struct {
	mu        sync.RWMutex
	slugToRaw map[string]string
	rawToSlug map[string]string
}

func newSlugMap() *slugMap {
	return &slugMap{
		slugToRaw: map[string]string{},
		rawToSlug: map[string]string{},
	}
}

// Set adds a slug<->name pair, replacing any existing entry. A rename
// (same name, new slug) is impossible because the slug is deterministic
// from the name; the same pair can be Set repeatedly without effect.
func (m *slugMap) Set(slug, raw string) {
	if slug == "" || raw == "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if oldRaw, ok := m.slugToRaw[slug]; ok && oldRaw != raw {
		delete(m.rawToSlug, oldRaw)
	}
	if oldSlug, ok := m.rawToSlug[raw]; ok && oldSlug != slug {
		delete(m.slugToRaw, oldSlug)
	}
	m.slugToRaw[slug] = raw
	m.rawToSlug[raw] = slug
}

// Delete removes a known slug<->raw pair. raw may be empty when the caller only
// knows the slug; the reverse mapping is still cleaned if the slug exists.
func (m *slugMap) Delete(slug, raw string) {
	if slug == "" && raw == "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if slug != "" {
		if existingRaw, ok := m.slugToRaw[slug]; ok {
			delete(m.slugToRaw, slug)
			if raw == "" || raw == existingRaw {
				delete(m.rawToSlug, existingRaw)
			}
		}
	}
	if raw != "" {
		if existingSlug, ok := m.rawToSlug[raw]; ok && (slug == "" || slug == existingSlug) {
			delete(m.rawToSlug, raw)
			delete(m.slugToRaw, existingSlug)
		}
	}
}

// Resolve returns the raw folder name for slug, or ("", false) when
// the slug is unknown. Callers should refuse cross-tenant requests on
// a miss rather than guess.
func (m *slugMap) Resolve(slug string) (string, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	raw, ok := m.slugToRaw[slug]
	return raw, ok
}

// SlugFor returns the slug for raw, or ("", false) when raw has not
// been registered. Used to format outbound email ids without picking
// the wrong slug for a folder the lister has not seen.
func (m *slugMap) SlugFor(raw string) (string, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	slug, ok := m.rawToSlug[raw]
	return slug, ok
}

// Snapshot returns a copy of the slug -> raw map. Used by adapters
// that need to iterate every known folder (ThreadLookup) without
// holding the mutex during the IMAP round-trips that follow.
func (m *slugMap) Snapshot() map[string]string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make(map[string]string, len(m.slugToRaw))
	for k, v := range m.slugToRaw {
		out[k] = v
	}
	return out
}

func (m *slugMap) RegisterFolders(folders []mailclient.Folder) {
	if m == nil {
		return
	}
	for _, f := range folders {
		if f.NoSelect {
			continue
		}
		m.Set(slugFor(f.Name), f.Name)
	}
}

// slugFor computes the path-safe slug for a raw IMAP folder name. The
// function mirrors methods.MailboxSlug; the duplicate exists so the
// adapter package does not need to import methods (which already
// imports adapter via the wired handler chain).
func slugFor(name string) string {
	sum := sha256.Sum256([]byte(name))
	digest := base64.RawURLEncoding.EncodeToString(sum[:])
	if len(digest) > slugLen {
		digest = digest[:slugLen]
	}
	return slugPrefix + digest
}

// slugRegistry maps *mailclient.MailClient (pointer identity) to the
// per-session slug<->name map. The registry lives for the process
// lifetime; entries become unreachable when their MailClient is
// garbage-collected, but Go's sync.Map gives us no eviction hook, so
// strictly speaking the registry grows for the process lifetime.
// Sessions are short and process lifetimes are bounded by deploys, so
// the memory cost is negligible (one map per session, dropped at next
// process restart).
//
// A real "session ended" cleanup hook would belong in MailclientPool;
// adding it here without changing MailclientPool would require
// touching files outside the adapter scope, which T19 forbids.
var slugRegistry sync.Map // map[*mailclient.MailClient]*slugMap

// ResolveMailboxName returns a raw IMAP folder name already registered for
// mc. MailboxLister populates this map while validating the mailbox used to
// mint an event-stream token, so SSE setup can reuse the result instead of
// issuing another LIST plus per-folder STATUS pass on the pooled connection.
func ResolveMailboxName(mc *mailclient.MailClient, slug string) (string, bool) {
	if mc == nil || slug == "" {
		return "", false
	}
	existing, ok := slugRegistry.Load(mc)
	if !ok {
		return "", false
	}
	return existing.(*slugMap).Resolve(slug)
}

// slugMapFor returns the per-MailClient slug map, lazily creating one
// on first use. nil mc returns nil; callers check.
func slugMapFor(mc *mailclient.MailClient) *slugMap {
	if mc == nil {
		return nil
	}
	if existing, ok := slugRegistry.Load(mc); ok {
		return existing.(*slugMap)
	}
	fresh := newSlugMap()
	actual, _ := slugRegistry.LoadOrStore(mc, fresh)
	return actual.(*slugMap)
}

// resetSlugRegistryForTest drops every entry in the registry so test
// isolation does not leak the slug map across cases. Exported via the
// "_test" name convention so production code cannot accidentally clear
// the live registry.
func resetSlugRegistryForTest() {
	slugRegistry.Range(func(k, _ any) bool {
		slugRegistry.Delete(k)
		return true
	})
}
