package methods

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/google/uuid"

	wmhttp "github.com/pidginhost/ph-panel/apps/webmail/internal/http"
)

// MailFilter is the SPA-facing mail-filter rule. It mirrors the core
// panel's EmailFilter model: the webmail filter UI is a second
// front-end onto the same stored filter set, which the agent compiles
// into the managed Sieve script. Field is one of from/to/cc/subject/body;
// Operator is contains/is; Action is keep/discard/redirect/fileinto.
type MailFilter struct {
	ID          string `json:"id,omitempty"`
	Name        string `json:"name"`
	Enabled     bool   `json:"enabled"`
	Field       string `json:"field"`
	Operator    string `json:"operator"`
	Value       string `json:"value"`
	Action      string `json:"action"`
	Destination string `json:"destination,omitempty"`
}

// FilterService is the narrow surface Filter/* handlers consume. It
// bridges to the core panel's service-token internal filter endpoint;
// the adapter at the composition root carries the shared token and
// converts the wire shapes. Both calls are tenant-scoped by the
// accountID the handler forwards from the session.
type FilterService interface {
	List(ctx context.Context, accountID uuid.UUID) ([]MailFilter, error)
	Replace(ctx context.Context, accountID uuid.UUID, filters []MailFilter) ([]MailFilter, error)
}

// MailFilterRejected reports that the core panel rejected the filter
// set. Code is the stable machine code (e.g. "email_filter_action_invalid")
// the SPA maps to a message. The composition-root adapter translates the
// core client's validation error into this type. It is distinct from
// FilterValidationError, which validates Email/query search trees.
type MailFilterRejected struct {
	Code string
}

func (e *MailFilterRejected) Error() string {
	return "mail filter rejected: " + e.Code
}

// FilterGetOut is the Filter/get response.
type FilterGetOut struct {
	Filters []MailFilter `json:"filters"`
}

// FilterSetIn is the Filter/set request: the full desired filter set,
// replacing whatever is stored (the core model is replace-not-merge).
type FilterSetIn struct {
	Filters []MailFilter `json:"filters"`
}

// FilterSetOut echoes the normalised filter set the panel stored.
type FilterSetOut struct {
	Filters []MailFilter `json:"filters"`
}

// FilterGet returns the Filter/get handler: it reads the session
// owner's stored mail filters from the core panel.
func FilterGet(svc FilterService) wmhttp.Handler {
	return func(ctx context.Context, _ json.RawMessage) (any, error) {
		s, ok := SessionFromContext(ctx)
		if !ok {
			return nil, notAuthenticatedProblem()
		}
		if s.EmailAccountID == uuid.Nil {
			return nil, internalProblem("session has no account id")
		}
		if svc == nil {
			return nil, filterUnavailableProblem("Filter/get is not configured")
		}
		filters, err := svc.List(ctx, s.EmailAccountID)
		if err != nil {
			return nil, filterServiceProblem(err)
		}
		if filters == nil {
			filters = []MailFilter{}
		}
		return FilterGetOut{Filters: filters}, nil
	}
}

// FilterSet returns the Filter/set handler: it replaces the session
// owner's stored mail filters and returns the normalised set. The core
// panel validates, persists, and triggers the agent reprovision.
func FilterSet(svc FilterService) wmhttp.Handler {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		s, ok := SessionFromContext(ctx)
		if !ok {
			return nil, notAuthenticatedProblem()
		}
		if s.EmailAccountID == uuid.Nil {
			return nil, internalProblem("session has no account id")
		}
		if svc == nil {
			return nil, filterUnavailableProblem("Filter/set is not configured")
		}
		in, err := decodeFilterSetArgs(raw)
		if err != nil {
			return nil, err
		}
		out, err := svc.Replace(ctx, s.EmailAccountID, in.Filters)
		if err != nil {
			return nil, filterServiceProblem(err)
		}
		if out == nil {
			out = []MailFilter{}
		}
		return FilterSetOut{Filters: out}, nil
	}
}

func decodeFilterSetArgs(raw json.RawMessage) (FilterSetIn, error) {
	if len(raw) == 0 || looksLikeEmptyObject(raw) {
		return FilterSetIn{}, missingFiltersProblem()
	}
	var req struct {
		Filters *[]MailFilter `json:"filters"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		return FilterSetIn{}, &wmhttp.Problem{
			Type:   wmhttp.ProblemInvalidArgs,
			Title:  "malformed arguments",
			Status: http.StatusBadRequest,
			Detail: err.Error(),
		}
	}
	if req.Filters == nil {
		return FilterSetIn{}, missingFiltersProblem()
	}
	return FilterSetIn{Filters: *req.Filters}, nil
}

func missingFiltersProblem() *wmhttp.Problem {
	return &wmhttp.Problem{
		Type:   wmhttp.ProblemInvalidArgs,
		Title:  "filters are required",
		Status: http.StatusBadRequest,
		Detail: "filters",
	}
}

func filterServiceProblem(err error) error {
	var ve *MailFilterRejected
	if errors.As(err, &ve) {
		return &wmhttp.Problem{
			Type:   wmhttp.ProblemInvalidArgs,
			Title:  "mail filter is invalid",
			Status: http.StatusUnprocessableEntity,
			Detail: ve.Code,
		}
	}
	return filterUnavailableProblem("could not reach the filter service")
}

func filterUnavailableProblem(title string) *wmhttp.Problem {
	return &wmhttp.Problem{
		Type:   wmhttp.ProblemUnavailable,
		Title:  title,
		Status: http.StatusServiceUnavailable,
	}
}
