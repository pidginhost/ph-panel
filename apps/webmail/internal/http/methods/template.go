package methods

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/template"
	wmhttp "github.com/pidginhost/ph-panel/apps/webmail/internal/http"
)

// TemplateService is the narrow surface the Template/* handlers consume.
// The production *template.Service satisfies it directly; the interface
// keeps the handlers testable and pins the tenant-scoped contract.
type TemplateService interface {
	List(ctx context.Context, accountID uuid.UUID) ([]template.Template, error)
	Get(ctx context.Context, accountID, id uuid.UUID) (template.Template, error)
	Create(ctx context.Context, in template.Template) (template.Template, error)
	Update(ctx context.Context, in template.Template) (template.Template, error)
	Delete(ctx context.Context, accountID, id uuid.UUID) error
}

// Compile-time check that the production service satisfies the surface.
var _ TemplateService = (*template.Service)(nil)

// TemplateGetIn is the JMAP-shape Template/get arguments. An empty IDs
// slice returns every template for the mailbox; a populated slice returns
// only those that exist (unknown ids are silently dropped so the SPA's
// "open these saved templates" path tolerates concurrent deletion).
type TemplateGetIn struct {
	IDs []uuid.UUID `json:"ids"`
}

// TemplateGetOut is the JMAP-shape Template/get response. List is always
// present (possibly empty) so the SPA can rely on the field's shape.
type TemplateGetOut struct {
	List []template.Wire `json:"list"`
}

// TemplateGet returns the Template/get dispatcher handler.
func TemplateGet(svc TemplateService) wmhttp.Handler {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		s, ok := SessionFromContext(ctx)
		if !ok {
			return nil, notAuthenticatedProblem()
		}
		if s.EmailAccountID == uuid.Nil {
			return nil, internalProblem("session has no account id")
		}
		if svc == nil {
			return nil, internalProblem("Template/get is not wired")
		}
		var in TemplateGetIn
		if len(raw) > 0 && !looksLikeEmptyObject(raw) {
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, malformedArgs("Template/get", err)
			}
		}

		out := TemplateGetOut{List: []template.Wire{}}
		if len(in.IDs) == 0 {
			rows, err := svc.List(ctx, s.EmailAccountID)
			if err != nil {
				return nil, internalProblem("could not list templates")
			}
			for _, r := range rows {
				out.List = append(out.List, r.ToWire())
			}
			return out, nil
		}
		for _, id := range in.IDs {
			t, err := svc.Get(ctx, s.EmailAccountID, id)
			if err != nil {
				if errors.Is(err, template.ErrNotFound) {
					continue
				}
				return nil, internalProblem("could not read template")
			}
			out.List = append(out.List, t.ToWire())
		}
		return out, nil
	}
}

// TemplateUpsert is the per-entry payload for Template/set create/update.
type TemplateUpsert struct {
	Name             string   `json:"name"`
	Subject          string   `json:"subject"`
	BodyText         string   `json:"body_text"`
	BodyHTML         string   `json:"body_html"`
	AttachmentHashes []string `json:"attachment_hashes"`
}

func (u TemplateUpsert) toTemplate(accountID, id uuid.UUID) template.Template {
	return template.Template{
		ID:               id,
		EmailAccountID:   accountID,
		Name:             u.Name,
		Subject:          u.Subject,
		BodyText:         u.BodyText,
		BodyHTML:         u.BodyHTML,
		AttachmentHashes: u.AttachmentHashes,
	}
}

// TemplatePatch is one Template/set update entry. Missing fields preserve the
// current template value; null and unknown fields are rejected per entry.
type TemplatePatch struct {
	Name             *string   `json:"name,omitempty"`
	Subject          *string   `json:"subject,omitempty"`
	BodyText         *string   `json:"body_text,omitempty"`
	BodyHTML         *string   `json:"body_html,omitempty"`
	AttachmentHashes *[]string `json:"attachment_hashes,omitempty"`

	raw map[string]json.RawMessage
}

// UnmarshalJSON captures the original key set so update can reject typos
// instead of silently dropping them.
func (p *TemplatePatch) UnmarshalJSON(data []byte) error {
	type alias TemplatePatch
	var a alias
	if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	*p = TemplatePatch(a)
	return json.Unmarshal(data, &p.raw)
}

func (p TemplatePatch) apply(base template.Template) template.Template {
	if p.Name != nil {
		base.Name = *p.Name
	}
	if p.Subject != nil {
		base.Subject = *p.Subject
	}
	if p.BodyText != nil {
		base.BodyText = *p.BodyText
	}
	if p.BodyHTML != nil {
		base.BodyHTML = *p.BodyHTML
	}
	if p.AttachmentHashes != nil {
		base.AttachmentHashes = append([]string(nil), (*p.AttachmentHashes)...)
	}
	return base
}

var validTemplateUpdateKeys = map[string]struct{}{
	"name":              {},
	"subject":           {},
	"body_text":         {},
	"body_html":         {},
	"attachment_hashes": {},
}

// TemplateSetIn is the JMAP-shape Template/set arguments. Create is keyed
// by a client-chosen id echoed back in Created; Update is keyed by the
// template's real uuid; Destroy lists ids to delete.
type TemplateSetIn struct {
	Create  map[string]TemplateUpsert `json:"create"`
	Update  map[string]TemplatePatch  `json:"update"`
	Destroy []string                  `json:"destroy"`
}

// TemplateSetOut is the JMAP-shape Template/set response. Per-entry
// failures land in the Not* maps rather than failing the whole call, so a
// single bad template never blocks the others.
type TemplateSetOut struct {
	Created      map[string]template.Wire `json:"created"`
	Updated      []uuid.UUID              `json:"updated"`
	Destroyed    []uuid.UUID              `json:"destroyed"`
	NotCreated   map[string]string        `json:"not_created,omitempty"`
	NotUpdated   map[string]string        `json:"not_updated,omitempty"`
	NotDestroyed map[string]string        `json:"not_destroyed,omitempty"`
}

// TemplateSet returns the Template/set dispatcher handler. The whole subop
// is wrapped in defer/recover so a panicking service cannot surface as a
// raw goroutine crash.
func TemplateSet(svc TemplateService) wmhttp.Handler {
	return func(ctx context.Context, raw json.RawMessage) (out any, err error) {
		s, ok := SessionFromContext(ctx)
		if !ok {
			return nil, notAuthenticatedProblem()
		}
		if s.EmailAccountID == uuid.Nil {
			return nil, internalProblem("session has no account id")
		}
		if svc == nil {
			return nil, internalProblem("Template/set is not wired")
		}
		defer func() {
			if r := recover(); r != nil {
				out = nil
				err = internalProblem("Template/set panicked")
			}
		}()

		var in TemplateSetIn
		if len(raw) > 0 && !looksLikeEmptyObject(raw) {
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, malformedArgs("Template/set", err)
			}
		}

		res := TemplateSetOut{
			Created:   map[string]template.Wire{},
			Updated:   []uuid.UUID{},
			Destroyed: []uuid.UUID{},
		}
		for clientID, up := range in.Create {
			t, cerr := svc.Create(ctx, up.toTemplate(s.EmailAccountID, uuid.Nil))
			if cerr != nil {
				if res.NotCreated == nil {
					res.NotCreated = map[string]string{}
				}
				res.NotCreated[clientID] = templateErrMessage(cerr)
				continue
			}
			res.Created[clientID] = t.ToWire()
		}
		for idStr, up := range in.Update {
			id, perr := uuid.Parse(idStr)
			if perr != nil {
				setTemplateFailure(&res.NotUpdated, idStr, "invalid template id")
				continue
			}
			if reason := validateTemplatePatch(up); reason != "" {
				setTemplateFailure(&res.NotUpdated, idStr, reason)
				continue
			}
			current, gerr := svc.Get(ctx, s.EmailAccountID, id)
			if gerr != nil {
				setTemplateFailure(&res.NotUpdated, idStr, templateErrMessage(gerr))
				continue
			}
			if _, uerr := svc.Update(ctx, up.apply(current)); uerr != nil {
				setTemplateFailure(&res.NotUpdated, idStr, templateErrMessage(uerr))
				continue
			}
			res.Updated = append(res.Updated, id)
		}
		for _, idStr := range in.Destroy {
			id, perr := uuid.Parse(idStr)
			if perr != nil {
				setTemplateFailure(&res.NotDestroyed, idStr, "invalid template id")
				continue
			}
			if derr := svc.Delete(ctx, s.EmailAccountID, id); derr != nil {
				setTemplateFailure(&res.NotDestroyed, idStr, templateErrMessage(derr))
				continue
			}
			res.Destroyed = append(res.Destroyed, id)
		}
		return res, nil
	}
}

func validateTemplatePatch(p TemplatePatch) string {
	for key, raw := range p.raw {
		if _, ok := validTemplateUpdateKeys[key]; !ok {
			return "unsupported patch key: " + key
		}
		if rawJSONIsNull(raw) {
			return "patch fields cannot be null"
		}
	}
	if len(p.raw) == 0 {
		return "patch must include a supported field"
	}
	return ""
}

func setTemplateFailure(bucket *map[string]string, key, reason string) {
	if *bucket == nil {
		*bucket = map[string]string{}
	}
	(*bucket)[key] = reason
}

// templateErrMessage maps a template domain error to a SPA-facing string.
// Known validation + not-found sentinels surface their message so the user
// sees why an entry was rejected; anything else collapses to a generic
// label so internal detail never leaks.
func templateErrMessage(err error) string {
	switch {
	case errors.Is(err, template.ErrNotFound):
		return "template not found"
	case errors.Is(err, template.ErrEmptyName),
		errors.Is(err, template.ErrNameTooLong),
		errors.Is(err, template.ErrSubjectTooLong),
		errors.Is(err, template.ErrBodyTooLarge),
		errors.Is(err, template.ErrTooManyAttachments),
		errors.Is(err, template.ErrInvalidAttachmentHash),
		errors.Is(err, template.ErrInvalidTemplateID),
		errors.Is(err, template.ErrInvalidAccountID):
		return err.Error()
	default:
		return "could not save template"
	}
}

// malformedArgs is the shared 400 for a method whose arguments failed to
// unmarshal.
func malformedArgs(method string, err error) *wmhttp.Problem {
	return &wmhttp.Problem{
		Type:   wmhttp.ProblemInvalidArgs,
		Title:  "malformed " + method + " arguments",
		Status: 400,
		Detail: err.Error(),
	}
}
