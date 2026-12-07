// Package adapter — Mailbox/set folder management.
//
// MailboxManager is the production methods.MailboxManager. It bridges
// the SPA's slug-addressed create/rename/delete requests to IMAP folder
// commands: resolving a parent slug to its raw name and joining it to
// the new leaf with the server hierarchy delimiter on create,
// preserving the parent path on rename, and refusing to rename or
// delete special-use folders (INBOX / Sent / Drafts / Trash / Junk).

package adapter

import (
	"context"
	"strings"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/http/methods"
)

// MailboxManager implements methods.MailboxManager over the per-session
// MailClient and its slug map.
type MailboxManager struct {
	get clientGetter
}

// NewMailboxManager builds the production adapter.
func NewMailboxManager(mc MailclientProvider) *MailboxManager {
	return &MailboxManager{get: providerGetter(mc)}
}

func newMailboxManagerWithClient(client MailClientI, slugs *slugMap) *MailboxManager {
	return &MailboxManager{get: staticGetter(client, slugs)}
}

// CreateMailbox creates a folder. name is the leaf display name (it may
// not contain the hierarchy delimiter); parentID, when non-empty, is
// the slug of the parent folder under which to nest.
func (m *MailboxManager) CreateMailbox(ctx context.Context, name, parentID string) (methods.Mailbox, error) {
	mc, slugs, err := m.get(ctx)
	if err != nil {
		return methods.Mailbox{}, err
	}
	delim := mc.HierarchyDelimiter()
	leaf := strings.TrimSpace(name)
	if leaf == "" || strings.ContainsRune(leaf, delim) {
		return methods.Mailbox{}, methods.ErrMailboxNameInvalid
	}
	full := leaf
	if strings.TrimSpace(parentID) != "" {
		parentRaw, ok := slugs.Resolve(parentID)
		if !ok {
			return methods.Mailbox{}, methods.ErrMailboxNotFound
		}
		full = parentRaw + string(delim) + leaf
	}
	if err := mc.CreateFolder(ctx, full); err != nil {
		return methods.Mailbox{}, err
	}
	return m.registerNewName(slugs, full), nil
}

// RenameMailbox changes a folder's leaf name in place, keeping its
// parent path. id is the slug of the folder to rename.
func (m *MailboxManager) RenameMailbox(ctx context.Context, id, newName string) (methods.Mailbox, error) {
	mc, slugs, err := m.get(ctx)
	if err != nil {
		return methods.Mailbox{}, err
	}
	raw, ok := slugs.Resolve(id)
	if !ok {
		return methods.Mailbox{}, methods.ErrMailboxNotFound
	}
	if isProtectedFolder(mc, raw) {
		return methods.Mailbox{}, methods.ErrMailboxProtected
	}
	delim := mc.HierarchyDelimiter()
	leaf := strings.TrimSpace(newName)
	if leaf == "" || strings.ContainsRune(leaf, delim) {
		return methods.Mailbox{}, methods.ErrMailboxNameInvalid
	}
	newRaw := replaceLeaf(raw, leaf, delim)
	if newRaw == raw {
		// Same name: no IMAP round-trip, echo the unchanged folder.
		return methods.Mailbox{ID: id, Name: raw, Role: "other"}, nil
	}
	if err := mc.RenameFolder(ctx, raw, newRaw); err != nil {
		return methods.Mailbox{}, err
	}
	slugs.Delete(id, raw)
	return m.registerNewName(slugs, newRaw), nil
}

// DestroyMailbox deletes a folder by slug. Special-use folders are
// refused; the server removes the folder and the messages it holds.
func (m *MailboxManager) DestroyMailbox(ctx context.Context, id string) error {
	mc, slugs, err := m.get(ctx)
	if err != nil {
		return err
	}
	raw, ok := slugs.Resolve(id)
	if !ok {
		return methods.ErrMailboxNotFound
	}
	if isProtectedFolder(mc, raw) {
		return methods.ErrMailboxProtected
	}
	if err := mc.DeleteFolder(ctx, raw); err != nil {
		return err
	}
	slugs.Delete(id, raw)
	return nil
}

// registerNewName records the new folder in the slug map and returns
// the wire mailbox. New folders carry no role and start empty; the SPA
// re-fetches Mailbox/get after the mutation, which recomputes role and
// counts from the live LIST.
func (m *MailboxManager) registerNewName(slugs *slugMap, raw string) methods.Mailbox {
	slug := slugFor(raw)
	slugs.Set(slug, raw)
	return methods.Mailbox{ID: slug, Name: raw, Role: "other"}
}

// isProtectedFolder reports whether raw is a folder the webmail UI must
// not rename or delete: INBOX (always) plus the discovered Sent /
// Drafts / Trash / Junk special-use folders.
func isProtectedFolder(mc MailClientI, raw string) bool {
	if strings.EqualFold(raw, "INBOX") {
		return true
	}
	sent, trash, drafts, junk := mc.SpecialFolders()
	for _, special := range []string{sent, trash, drafts, junk} {
		if special != "" && strings.EqualFold(raw, special) {
			return true
		}
	}
	return false
}

// replaceLeaf returns raw with its final hierarchy segment replaced by
// leaf, preserving the parent path. A top-level folder (no delimiter)
// is replaced wholesale.
func replaceLeaf(raw, leaf string, delim rune) string {
	d := string(delim)
	idx := strings.LastIndex(raw, d)
	if idx < 0 {
		return leaf
	}
	return raw[:idx+len(d)] + leaf
}
