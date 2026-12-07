package methods

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/identity"
	wmhttp "github.com/pidginhost/ph-panel/apps/webmail/internal/http"
)

// IdentityService is the narrow surface Identity/* method handlers
// consume. The production *identity.Service satisfies it directly; the
// interface keeps the test doubles lean and pins the tenant-scoped
// contract: every call carries the session's accountID and the service
// is expected to enforce scoping at the repo boundary.
type IdentityService interface {
	List(ctx context.Context, accountID uuid.UUID) ([]identity.Identity, error)
	Create(ctx context.Context, accountID uuid.UUID, ownerEmail string, i identity.Identity) (identity.Identity, error)
	Update(ctx context.Context, accountID uuid.UUID, id uuid.UUID, p identity.Patch) (identity.Identity, error)
	Delete(ctx context.Context, accountID uuid.UUID, id uuid.UUID) error
}

// Compile-time check that the production *identity.Service satisfies
// the narrow IdentityService surface the handlers expect.
var _ IdentityService = (*identity.Service)(nil)

// IdentityGetOut is the JMAP-shape Identity/get response. NotFound is
// always present (empty when ids weren't filtered) so the SPA can rely
// on the field's shape.
type IdentityGetOut struct {
	List     []IdentityWire `json:"list"`
	NotFound []string       `json:"not_found"`
}

// IdentityWire is the public Identity/* response shape. It omits
// tenant-scoping fields that only the service/repo layers should see.
type IdentityWire struct {
	ID            uuid.UUID `json:"id"`
	DisplayName   string    `json:"display_name"`
	FromEmail     string    `json:"from_email"`
	ReplyTo       string    `json:"reply_to,omitempty"`
	SignatureHTML string    `json:"signature_html"`
	SignatureText string    `json:"signature_text"`
	IsDefault     bool      `json:"is_default"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// IdentityGetIn is the JMAP-shape Identity/get arguments. An empty IDs
// slice returns every identity for the mailbox; a populated slice filters
// the returned list (entries that fail to parse or that don't belong to
// the account land in not_found).
type IdentityGetIn struct {
	IDs []string `json:"ids"`
}

// IdentityGet returns the Identity/get dispatcher handler. The handler
// rejects missing sessions and uuid.Nil account ids at the top so an
// unscoped lookup cannot reach the repo. Unknown ids land in not_found
// instead of bubbling up as a method-level problem -- this mirrors how
// Email/get treats per-id failures.
func IdentityGet(svc IdentityService) wmhttp.Handler {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		s, ok := SessionFromContext(ctx)
		if !ok {
			return nil, notAuthenticatedProblem()
		}
		if s.EmailAccountID == uuid.Nil {
			return nil, internalProblem("session has no account id")
		}
		if svc == nil {
			return nil, internalProblem("Identity/get is not wired")
		}
		var in IdentityGetIn
		if len(raw) > 0 && !looksLikeEmptyObject(raw) {
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, &wmhttp.Problem{
					Type:   wmhttp.ProblemInvalidArgs,
					Title:  "malformed Identity/get arguments",
					Status: 400,
					Detail: err.Error(),
				}
			}
		}
		list, err := svc.List(ctx, s.EmailAccountID)
		if err != nil {
			return nil, internalProblem("could not list identities")
		}
		if list == nil {
			list = []identity.Identity{}
		}
		if len(in.IDs) == 0 {
			return IdentityGetOut{List: identityWireList(list), NotFound: []string{}}, nil
		}
		byID := make(map[uuid.UUID]identity.Identity, len(list))
		for _, i := range list {
			byID[i.ID] = i
		}
		out := IdentityGetOut{List: []IdentityWire{}, NotFound: []string{}}
		for _, id := range in.IDs {
			u, err := uuid.Parse(id)
			if err != nil {
				out.NotFound = append(out.NotFound, id)
				continue
			}
			i, ok := byID[u]
			if !ok {
				out.NotFound = append(out.NotFound, id)
				continue
			}
			out.List = append(out.List, identityWire(i))
		}
		return out, nil
	}
}

// IdentitySetIn is the JMAP-shape Identity/set arguments. Create is keyed
// by a caller-chosen temp id; Update is keyed by the persistent id;
// Destroy is a flat list of ids to delete.
type IdentitySetIn struct {
	Create  map[string]identityCreatePayload `json:"create"`
	Update  map[string]identityUpdatePayload `json:"update"`
	Destroy []string                         `json:"destroy"`
}

// IdentitySetOut is the JMAP-shape Identity/set response.
type IdentitySetOut struct {
	Created      map[string]IdentityWire   `json:"created"`
	NotCreated   map[string]map[string]any `json:"not_created"`
	Updated      map[string]IdentityWire   `json:"updated"`
	NotUpdated   map[string]map[string]any `json:"not_updated"`
	Destroyed    []string                  `json:"destroyed"`
	NotDestroyed map[string]map[string]any `json:"not_destroyed"`
}

// identityCreatePayload is the wire shape for one entry of Create.
type identityCreatePayload struct {
	DisplayName   string `json:"display_name"`
	FromEmail     string `json:"from_email"`
	ReplyTo       string `json:"reply_to"`
	SignatureHTML string `json:"signature_html"`
	SignatureText string `json:"signature_text"`
	IsDefault     bool   `json:"is_default"`
}

// identityUpdatePayload is the wire shape for one entry of Update. Every
// field is a pointer so a missing JSON key collapses to "do not touch"
// in the resulting identity.Patch. JSON null is rejected by buildIdentityPatch.
type identityUpdatePayload struct {
	DisplayName   *string `json:"display_name,omitempty"`
	FromEmail     *string `json:"from_email,omitempty"`
	ReplyTo       *string `json:"reply_to,omitempty"`
	SignatureHTML *string `json:"signature_html,omitempty"`
	SignatureText *string `json:"signature_text,omitempty"`
	IsDefault     *bool   `json:"is_default,omitempty"`

	// raw holds the original JSON object so validateIdentityPatch can
	// reject unsupported keys before mutating anything.
	raw map[string]json.RawMessage
}

// UnmarshalJSON captures the raw key set alongside the typed fields.
func (p *identityUpdatePayload) UnmarshalJSON(data []byte) error {
	type alias identityUpdatePayload
	var a alias
	if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	*p = identityUpdatePayload(a)
	return json.Unmarshal(data, &p.raw)
}

// validIdentityUpdateKeys is the closed allowlist Identity/set enforces.
var validIdentityUpdateKeys = map[string]struct{}{
	"display_name":   {},
	"from_email":     {},
	"reply_to":       {},
	"signature_html": {},
	"signature_text": {},
	"is_default":     {},
}

// IdentitySet returns the Identity/set dispatcher handler. Each subop
// runs inside a defer/recover envelope so one panicking service call
// cannot tear down the whole batch.
func IdentitySet(svc IdentityService) wmhttp.Handler {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		s, ok := SessionFromContext(ctx)
		if !ok {
			return nil, notAuthenticatedProblem()
		}
		if s.EmailAccountID == uuid.Nil {
			return nil, internalProblem("session has no account id")
		}
		if svc == nil {
			return nil, internalProblem("Identity/set is not wired")
		}
		var in IdentitySetIn
		if len(raw) > 0 && !looksLikeEmptyObject(raw) {
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, &wmhttp.Problem{
					Type:   wmhttp.ProblemInvalidArgs,
					Title:  "malformed Identity/set arguments",
					Status: 400,
					Detail: err.Error(),
				}
			}
		}
		out := IdentitySetOut{
			Created:      map[string]IdentityWire{},
			NotCreated:   map[string]map[string]any{},
			Updated:      map[string]IdentityWire{},
			NotUpdated:   map[string]map[string]any{},
			Destroyed:    []string{},
			NotDestroyed: map[string]map[string]any{},
		}
		for _, tmp := range sortedKeys(in.Create) {
			payload := in.Create[tmp]
			created, ok := applyIdentityCreate(ctx, svc, s.EmailAccountID, s.OwnerEmail, payload, tmp, out.NotCreated)
			if ok {
				out.Created[tmp] = identityWire(created)
			}
		}
		for _, idStr := range sortedKeys(in.Update) {
			payload := in.Update[idStr]
			updated, ok := applyIdentityUpdate(ctx, svc, s.EmailAccountID, idStr, payload, out.NotUpdated)
			if ok {
				out.Updated[idStr] = identityWire(updated)
			}
		}
		for _, idStr := range in.Destroy {
			if applyIdentityDestroy(ctx, svc, s.EmailAccountID, idStr, out.NotDestroyed) {
				out.Destroyed = append(out.Destroyed, idStr)
			}
		}
		return out, nil
	}
}

func applyIdentityCreate(
	ctx context.Context,
	svc IdentityService,
	accountID uuid.UUID,
	ownerEmail string,
	payload identityCreatePayload,
	tmpID string,
	notCreated map[string]map[string]any,
) (out identity.Identity, ok bool) {
	defer func() {
		if r := recover(); r != nil {
			notCreated[tmpID] = map[string]any{"type": "internalError"}
			out = identity.Identity{}
			ok = false
		}
	}()
	i := identity.Identity{
		DisplayName:   payload.DisplayName,
		FromEmail:     payload.FromEmail,
		ReplyTo:       payload.ReplyTo,
		SignatureHTML: payload.SignatureHTML,
		SignatureText: payload.SignatureText,
		IsDefault:     payload.IsDefault,
	}
	created, err := svc.Create(ctx, accountID, ownerEmail, i)
	if err != nil {
		notCreated[tmpID] = identityErrorPayload(err)
		return identity.Identity{}, false
	}
	return created, true
}

func applyIdentityUpdate(
	ctx context.Context,
	svc IdentityService,
	accountID uuid.UUID,
	idStr string,
	payload identityUpdatePayload,
	notUpdated map[string]map[string]any,
) (out identity.Identity, ok bool) {
	defer func() {
		if r := recover(); r != nil {
			notUpdated[idStr] = map[string]any{"type": "internalError"}
			out = identity.Identity{}
			ok = false
		}
	}()
	u, err := uuid.Parse(idStr)
	if err != nil {
		notUpdated[idStr] = map[string]any{"type": "invalidId"}
		return identity.Identity{}, false
	}
	patch, valid := buildIdentityPatch(idStr, payload, notUpdated)
	if !valid {
		return identity.Identity{}, false
	}
	updated, err := svc.Update(ctx, accountID, u, patch)
	if err != nil {
		notUpdated[idStr] = identityErrorPayload(err)
		return identity.Identity{}, false
	}
	return updated, true
}

func applyIdentityDestroy(
	ctx context.Context,
	svc IdentityService,
	accountID uuid.UUID,
	idStr string,
	notDestroyed map[string]map[string]any,
) (ok bool) {
	defer func() {
		if r := recover(); r != nil {
			notDestroyed[idStr] = map[string]any{"type": "internalError"}
			ok = false
		}
	}()
	u, err := uuid.Parse(idStr)
	if err != nil {
		notDestroyed[idStr] = map[string]any{"type": "invalidId"}
		return false
	}
	if err := svc.Delete(ctx, accountID, u); err != nil {
		notDestroyed[idStr] = identityErrorPayload(err)
		return false
	}
	return true
}

// buildIdentityPatch validates the wire payload and assembles a Patch.
// Unsupported keys are rejected so a typo in the JSON object surfaces as
// invalidPatch rather than silently dropping the field.
func buildIdentityPatch(
	idStr string,
	payload identityUpdatePayload,
	notUpdated map[string]map[string]any,
) (identity.Patch, bool) {
	for _, key := range sortedKeys(payload.raw) {
		if _, allowed := validIdentityUpdateKeys[key]; !allowed {
			notUpdated[idStr] = map[string]any{
				"type":   "invalidPatch",
				"detail": "unsupported patch key: " + key,
			}
			return identity.Patch{}, false
		}
		if rawJSONIsNull(payload.raw[key]) {
			notUpdated[idStr] = map[string]any{
				"type":   "invalidPatch",
				"detail": "patch fields cannot be null",
			}
			return identity.Patch{}, false
		}
	}
	if len(payload.raw) == 0 {
		notUpdated[idStr] = map[string]any{
			"type":   "invalidPatch",
			"detail": "patch must include a supported field",
		}
		return identity.Patch{}, false
	}
	return identity.Patch{
		DisplayName:   payload.DisplayName,
		FromEmail:     payload.FromEmail,
		ReplyTo:       payload.ReplyTo,
		SignatureHTML: payload.SignatureHTML,
		SignatureText: payload.SignatureText,
		IsDefault:     payload.IsDefault,
	}, true
}

func identityWireList(items []identity.Identity) []IdentityWire {
	out := make([]IdentityWire, 0, len(items))
	for _, item := range items {
		out = append(out, identityWire(item))
	}
	return out
}

func identityWire(i identity.Identity) IdentityWire {
	return IdentityWire{
		ID:            i.ID,
		DisplayName:   i.DisplayName,
		FromEmail:     i.FromEmail,
		ReplyTo:       i.ReplyTo,
		SignatureHTML: i.SignatureHTML,
		SignatureText: i.SignatureText,
		IsDefault:     i.IsDefault,
		CreatedAt:     i.CreatedAt,
		UpdatedAt:     i.UpdatedAt,
	}
}

// identityErrorPayload maps known identity errors to stable type tags
// so the SPA can branch on the failure without parsing detail strings.
func identityErrorPayload(err error) map[string]any {
	switch {
	case errors.Is(err, identity.ErrNotFound):
		return map[string]any{"type": "notFound"}
	case errors.Is(err, identity.ErrFromNotAllowed):
		return map[string]any{"type": "fromNotAllowed"}
	case errors.Is(err, identity.ErrInvalidEmail):
		return map[string]any{"type": "invalidEmail"}
	case errors.Is(err, identity.ErrInvalidHeaderValue):
		return map[string]any{"type": "invalidHeaderValue"}
	}
	return map[string]any{"type": "error", "detail": "identity operation failed"}
}
