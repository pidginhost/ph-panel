// RPC contact handlers (Contact/get, Contact/set).
//
// The SPA's contacts feature talks to the JMAP-shape RPC envelope, not
// WebDAV. These handlers bridge a session-authenticated RPC call into the
// agent-locality CardDAV backend (the same auth contract caldav stamps via
// AccountFromContext + CredentialFromContext) and translate vCards to/from
// the flat ContactWire shape the SPA renders.
//
// v1 operates on the single default address book ("contacts"); multiple
// address books can be layered on later without changing the wire shape.

package carddav

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/emersion/go-vcard"
	"github.com/emersion/go-webdav"
	wcarddav "github.com/emersion/go-webdav/carddav"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/caldav"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/session"
	wmhttp "github.com/pidginhost/ph-panel/apps/webmail/internal/http"
)

// defaultAddressbookSlug mirrors the agent's seeded default collection.
const defaultAddressbookSlug = "contacts"

// ContactWire is the flat per-contact shape the SPA renders.
type ContactWire struct {
	ID           string   `json:"id"`
	ETag         string   `json:"etag,omitempty"`
	FullName     string   `json:"full_name"`
	Emails       []string `json:"emails,omitempty"`
	Phones       []string `json:"phones,omitempty"`
	Organization string   `json:"organization,omitempty"`
}

// ContactGetOut is the Contact/get response.
type ContactGetOut struct {
	List []ContactWire `json:"list"`
}

type contactPatch struct {
	FullName     *string  `json:"full_name"`
	Emails       []string `json:"emails"`
	Phones       []string `json:"phones"`
	Organization *string  `json:"organization"`
	// IfMatch is required for updates so stale editors cannot overwrite
	// newer vCards fetched by another client.
	IfMatch string `json:"if_match"`
}

// ContactSetIn is the Contact/set request (JMAP create/update/destroy).
type ContactSetIn struct {
	Create  map[string]contactPatch `json:"create"`
	Update  map[string]contactPatch `json:"update"`
	Destroy []string                `json:"destroy"`
}

type problemWire struct {
	Type   string `json:"type,omitempty"`
	Title  string `json:"title,omitempty"`
	Detail string `json:"detail,omitempty"`
}

// ContactSetOut is the JMAP-shape Contact/set response.
type ContactSetOut struct {
	Created      map[string]any         `json:"created,omitempty"`
	Updated      map[string]any         `json:"updated,omitempty"`
	Destroyed    []string               `json:"destroyed,omitempty"`
	NotCreated   map[string]problemWire `json:"not_created,omitempty"`
	NotUpdated   map[string]problemWire `json:"not_updated,omitempty"`
	NotDestroyed map[string]problemWire `json:"not_destroyed,omitempty"`
}

// contactBackend is the slice of the CardDAV backend the handlers need.
// *AgentBackend satisfies it; tests fake it.
type contactBackend interface {
	panelAddressbookPath(accountID uuid.UUID, slug string) string
	panelResourcePath(accountID uuid.UUID, slug, resource string) string
	ListAddressObjects(ctx context.Context, urlPath string, req *wcarddav.AddressDataRequest) ([]wcarddav.AddressObject, error)
	GetAddressObject(ctx context.Context, urlPath string, req *wcarddav.AddressDataRequest) (*wcarddav.AddressObject, error)
	PutAddressObject(ctx context.Context, urlPath string, card vcard.Card, opts *wcarddav.PutAddressObjectOptions) (*wcarddav.AddressObject, error)
	DeleteAddressObject(ctx context.Context, urlPath string) error
}

// sessionPasswordRevealer reveals the session's IMAP password for fn.
type sessionPasswordRevealer interface {
	WithRevealedPassword(ctx context.Context, id uuid.UUID, fn func(session.Session, []byte) error) error
}

// SessionGetter pulls the authenticated session from the request context.
type SessionGetter func(ctx context.Context) (session.Session, bool)

// ContactGet returns the Contact/get RPC handler.
func ContactGet(backend contactBackend, reveal sessionPasswordRevealer, getSess SessionGetter) func(ctx context.Context, args json.RawMessage) (any, error) {
	return func(ctx context.Context, _ json.RawMessage) (any, error) {
		if backend == nil || reveal == nil || getSess == nil {
			return nil, internalProblem("Contact/get is not wired")
		}
		out := ContactGetOut{List: []ContactWire{}}
		err := withAgent(ctx, reveal, getSess, func(cc context.Context, acct uuid.UUID) error {
			collection := backend.panelAddressbookPath(acct, defaultAddressbookSlug)
			objs, listErr := backend.ListAddressObjects(cc, collection, nil)
			if listErr != nil {
				if isHTTPStatus(listErr, http.StatusNotFound) {
					return nil
				}
				return listErr
			}
			for i := range objs {
				out.List = append(out.List, cardToWire(&objs[i]))
			}
			return nil
		})
		if err != nil {
			return nil, mapErr(err)
		}
		return out, nil
	}
}

// ContactSet returns the Contact/set RPC handler.
func ContactSet(backend contactBackend, reveal sessionPasswordRevealer, getSess SessionGetter) func(ctx context.Context, args json.RawMessage) (any, error) {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		if backend == nil || reveal == nil || getSess == nil {
			return nil, internalProblem("Contact/set is not wired")
		}
		var in ContactSetIn
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, invalidArgs("Contact/set: malformed arguments")
		}
		out := ContactSetOut{}
		err := withAgent(ctx, reveal, getSess, func(cc context.Context, acct uuid.UUID) error {
			applyContactCreates(cc, backend, acct, in.Create, &out)
			applyContactUpdates(cc, backend, acct, in.Update, &out)
			applyContactDestroys(cc, backend, acct, in.Destroy, &out)
			return nil
		})
		if err != nil {
			return nil, mapErr(err)
		}
		return out, nil
	}
}

func withAgent(ctx context.Context, reveal sessionPasswordRevealer, getSess SessionGetter, fn func(ctx context.Context, acct uuid.UUID) error) error {
	sess, ok := getSess(ctx)
	if !ok || sess.ID == uuid.Nil {
		return errUnauthenticated
	}
	if sess.EmailAccountID == uuid.Nil || strings.TrimSpace(sess.OwnerEmail) == "" {
		return errNoMailbox
	}
	return reveal.WithRevealedPassword(ctx, sess.ID, func(s session.Session, pw []byte) error {
		owner := strings.TrimSpace(s.OwnerEmail)
		if s.EmailAccountID == uuid.Nil || owner == "" {
			return errNoMailbox
		}
		authCtx, clearCredential := caldav.ContextWithCredentialLifecycle(
			caldav.ContextWithAccount(ctx, s.EmailAccountID, owner),
			pw,
		)
		defer clearCredential()
		return fn(authCtx, s.EmailAccountID)
	})
}

func applyContactCreates(ctx context.Context, b contactBackend, acct uuid.UUID, creates map[string]contactPatch, out *ContactSetOut) {
	for clientID, patch := range creates {
		uid := uuid.NewString()
		card := newContactCard(uid)
		applyPatchToCard(card, patch)
		ensureRequiredContactFields(card, uid)
		path := b.panelResourcePath(acct, defaultAddressbookSlug, uid+".vcf")
		obj, err := b.PutAddressObject(ctx, path, card, &wcarddav.PutAddressObjectOptions{
			IfNoneMatch: webdav.ConditionalMatch("*"),
		})
		if err != nil {
			recordProblem(&out.NotCreated, clientID, err)
			continue
		}
		if out.Created == nil {
			out.Created = map[string]any{}
		}
		out.Created[clientID] = map[string]string{"id": uid, "etag": etagOf(obj)}
	}
}

func applyContactUpdates(ctx context.Context, b contactBackend, acct uuid.UUID, updates map[string]contactPatch, out *ContactSetOut) {
	for id, patch := range updates {
		if !isSafeResourceID(id) {
			recordProblem(&out.NotUpdated, id, invalidArgs("invalid contact id"))
			continue
		}
		ifMatch := strings.TrimSpace(patch.IfMatch)
		if ifMatch == "" {
			recordProblem(&out.NotUpdated, id, invalidArgs("if_match is required"))
			continue
		}
		path := b.panelResourcePath(acct, defaultAddressbookSlug, id+".vcf")
		existing, err := b.GetAddressObject(ctx, path, nil)
		if err != nil || existing == nil {
			recordProblem(&out.NotUpdated, id, orErr(err, "contact not found"))
			continue
		}
		card := existing.Card
		if card == nil {
			card = newContactCard(id)
		}
		applyPatchToCard(card, patch)
		ensureRequiredContactFields(card, id)
		opts := &wcarddav.PutAddressObjectOptions{
			IfMatch: webdav.ConditionalMatch(ifMatch),
		}
		obj, err := b.PutAddressObject(ctx, path, card, opts)
		if err != nil {
			recordProblem(&out.NotUpdated, id, err)
			continue
		}
		if out.Updated == nil {
			out.Updated = map[string]any{}
		}
		out.Updated[id] = map[string]string{"etag": etagOf(obj)}
	}
}

func applyContactDestroys(ctx context.Context, b contactBackend, acct uuid.UUID, destroy []string, out *ContactSetOut) {
	for _, id := range destroy {
		if !isSafeResourceID(id) {
			recordProblem(&out.NotDestroyed, id, invalidArgs("invalid contact id"))
			continue
		}
		path := b.panelResourcePath(acct, defaultAddressbookSlug, id+".vcf")
		if err := b.DeleteAddressObject(ctx, path); err != nil {
			recordProblem(&out.NotDestroyed, id, err)
			continue
		}
		out.Destroyed = append(out.Destroyed, id)
	}
}

// ----- vCard mapping -----

func cardToWire(obj *wcarddav.AddressObject) ContactWire {
	card := obj.Card
	w := ContactWire{
		ID:   contactIDFromPath(obj.Path),
		ETag: obj.ETag,
	}
	if card != nil {
		w.FullName = card.PreferredValue(vcard.FieldFormattedName)
		w.Emails = nonEmpty(card.Values(vcard.FieldEmail))
		w.Phones = nonEmpty(card.Values(vcard.FieldTelephone))
		w.Organization = card.PreferredValue(vcard.FieldOrganization)
	}
	return w
}

// applyPatchToCard writes the provided fields onto the card. A nil slice
// leaves a multi-value field untouched; a non-nil (possibly empty) slice
// replaces it. nil pointer scalars are left untouched.
func applyPatchToCard(card vcard.Card, patch contactPatch) {
	if patch.FullName != nil {
		oldName := strings.TrimSpace(card.PreferredValue(vcard.FieldFormattedName))
		oldStructuredName := card.Value(vcard.FieldName)
		name := strings.TrimSpace(*patch.FullName)
		card.SetValue(vcard.FieldFormattedName, name)
		// N is structured (Family;Given;...). A single FN is enough for
		// round-tripping; store it in the Given slot so clients that key
		// off N still show something. Preserve user-authored structured
		// names, but keep the generated N in sync with FN.
		if shouldReplaceGeneratedName(oldStructuredName, oldName) {
			card.SetValue(vcard.FieldName, generatedNameValue(name))
		}
	}
	if patch.Emails != nil {
		setMultiValue(card, vcard.FieldEmail, patch.Emails)
	}
	if patch.Phones != nil {
		setMultiValue(card, vcard.FieldTelephone, patch.Phones)
	}
	if patch.Organization != nil {
		card.SetValue(vcard.FieldOrganization, strings.TrimSpace(*patch.Organization))
	}
}

func newContactCard(uid string) vcard.Card {
	card := vcard.Card{}
	card.SetValue(vcard.FieldVersion, "4.0")
	card.SetValue(vcard.FieldUID, uid)
	return card
}

func ensureRequiredContactFields(card vcard.Card, id string) {
	if card.Value(vcard.FieldVersion) == "" {
		card.SetValue(vcard.FieldVersion, "4.0")
	}
	if card.Value(vcard.FieldUID) == "" {
		card.SetValue(vcard.FieldUID, id)
	}
	name := strings.TrimSpace(card.PreferredValue(vcard.FieldFormattedName))
	if name == "" {
		name = contactNameFallback(card, id)
		card.SetValue(vcard.FieldFormattedName, name)
	}
	if shouldReplaceGeneratedName(card.Value(vcard.FieldName), "") {
		card.SetValue(vcard.FieldName, generatedNameValue(name))
	}
}

func contactNameFallback(card vcard.Card, id string) string {
	for _, values := range [][]string{
		card.Values(vcard.FieldEmail),
		card.Values(vcard.FieldTelephone),
		{card.PreferredValue(vcard.FieldOrganization)},
		{id},
	} {
		for _, value := range values {
			if trimmed := strings.TrimSpace(value); trimmed != "" {
				return trimmed
			}
		}
	}
	return id
}

func shouldReplaceGeneratedName(current, oldFullName string) bool {
	current = strings.TrimSpace(current)
	if current == "" || current == generatedNameValue("") {
		return true
	}
	oldFullName = strings.TrimSpace(oldFullName)
	return oldFullName != "" && current == generatedNameValue(oldFullName)
}

func generatedNameValue(name string) string {
	return ";" + sanitizeNameComponent(name) + ";;;"
}

func sanitizeNameComponent(name string) string {
	return strings.NewReplacer(";", " ", "\r", " ", "\n", " ").Replace(strings.TrimSpace(name))
}

func setMultiValue(card vcard.Card, field string, values []string) {
	delete(card, field)
	for _, v := range values {
		if t := strings.TrimSpace(v); t != "" {
			card.AddValue(field, t)
		}
	}
}

func nonEmpty(in []string) []string {
	out := make([]string, 0, len(in))
	for _, v := range in {
		if strings.TrimSpace(v) != "" {
			out = append(out, v)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func contactIDFromPath(p string) string {
	trimmed := strings.TrimRight(p, "/")
	if idx := strings.LastIndex(trimmed, "/"); idx >= 0 {
		trimmed = trimmed[idx+1:]
	}
	return strings.TrimSuffix(trimmed, ".vcf")
}

func isSafeResourceID(id string) bool {
	if id == "" || len(id) > 256 {
		return false
	}
	if strings.ContainsAny(id, "/\\") || strings.Contains(id, "..") {
		return false
	}
	for _, r := range id {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func etagOf(obj *wcarddav.AddressObject) string {
	if obj == nil {
		return ""
	}
	return obj.ETag
}

func isHTTPStatus(err error, status int) bool {
	if err == nil {
		return false
	}
	code, ok := extractHTTPStatus(err)
	return ok && code == status
}

func orErr(err error, fallback string) error {
	if err != nil {
		return err
	}
	return errors.New(fallback)
}

// ----- problem helpers -----

var (
	errUnauthenticated = errors.New("carddav: no authenticated session")
	errNoMailbox       = errors.New("carddav: session has no mailbox identity")
)

func mapErr(err error) error {
	var p *wmhttp.Problem
	if errors.As(err, &p) {
		return p
	}
	switch {
	case errors.Is(err, errUnauthenticated), errors.Is(err, session.ErrNotFound):
		return &wmhttp.Problem{
			Type:   "urn:phpanel:webmail:problem:unauthenticated",
			Title:  "unauthenticated",
			Status: http.StatusUnauthorized,
		}
	case errors.Is(err, errNoMailbox):
		return internalProblem("session has no mailbox identity")
	default:
		return internalProblem(redactAgentError(err).Error())
	}
}

func recordProblem(m *map[string]problemWire, id string, err error) {
	if *m == nil {
		*m = map[string]problemWire{}
	}
	var p *wmhttp.Problem
	if errors.As(err, &p) {
		(*m)[id] = problemWire{Type: p.Type, Title: p.Title, Detail: p.Detail}
		return
	}
	(*m)[id] = problemWire{
		Type:   "urn:phpanel:webmail:problem:contactSet",
		Title:  "contact change failed",
		Detail: redactAgentError(err).Error(),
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
