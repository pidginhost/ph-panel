package methods

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/google/uuid"

	wmhttp "github.com/pidginhost/ph-panel/apps/webmail/internal/http"
)

type fakeFilterService struct {
	list        []MailFilter
	listErr     error
	listAccount uuid.UUID

	replaceIn      []MailFilter
	replaceOut     []MailFilter
	replaceErr     error
	replaceAccount uuid.UUID
	replaceCalls   int
}

func (f *fakeFilterService) List(_ context.Context, accountID uuid.UUID) ([]MailFilter, error) {
	f.listAccount = accountID
	return f.list, f.listErr
}

func (f *fakeFilterService) Replace(_ context.Context, accountID uuid.UUID, filters []MailFilter) ([]MailFilter, error) {
	f.replaceCalls++
	f.replaceAccount = accountID
	f.replaceIn = filters
	return f.replaceOut, f.replaceErr
}

func TestFilterGetReturnsScopedFilters(t *testing.T) {
	acct := uuid.New()
	svc := &fakeFilterService{list: []MailFilter{{ID: "f1", Name: "Bills", Field: "from", Operator: "contains", Value: "x", Action: "keep"}}}
	h := FilterGet(svc)
	out, err := h(emailSessionContextForAccount(t, acct), nil)
	if err != nil {
		t.Fatalf("FilterGet: %v", err)
	}
	body := out.(FilterGetOut)
	if len(body.Filters) != 1 || body.Filters[0].ID != "f1" {
		t.Fatalf("unexpected filters: %+v", body.Filters)
	}
	if svc.listAccount != acct {
		t.Fatalf("account not forwarded: %v want %v", svc.listAccount, acct)
	}
}

func TestFilterGetNilFiltersBecomesEmptySlice(t *testing.T) {
	svc := &fakeFilterService{list: nil}
	h := FilterGet(svc)
	out, err := h(emailSessionContext(t), nil)
	if err != nil {
		t.Fatalf("FilterGet: %v", err)
	}
	if body := out.(FilterGetOut); body.Filters == nil {
		t.Fatal("nil filters must serialise as []")
	}
}

func TestFilterGetRequiresSession(t *testing.T) {
	h := FilterGet(&fakeFilterService{})
	if _, err := h(context.Background(), nil); err == nil {
		t.Fatal("expected not-authenticated problem")
	}
}

func TestFilterGetUnwiredServiceIsUnavailable(t *testing.T) {
	h := FilterGet(nil)
	_, err := h(emailSessionContext(t), nil)
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 503 || p.Type != wmhttp.ProblemUnavailable {
		t.Fatalf("expected 503 unavailable problem, got %v", err)
	}
}

func TestFilterGetServiceErrorIsUnavailable(t *testing.T) {
	svc := &fakeFilterService{listErr: errors.New("core down")}
	h := FilterGet(svc)
	_, err := h(emailSessionContext(t), nil)
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 503 || p.Type != wmhttp.ProblemUnavailable {
		t.Fatalf("expected 503 unavailable problem, got %v", err)
	}
}

func TestFilterSetForwardsAndReturnsNormalised(t *testing.T) {
	acct := uuid.New()
	svc := &fakeFilterService{replaceOut: []MailFilter{{ID: "gen-1", Name: "Bills", Field: "from", Operator: "contains", Value: "x", Action: "fileinto", Destination: "Bills"}}}
	h := FilterSet(svc)
	raw := json.RawMessage(`{"filters":[{"name":"Bills","enabled":true,"field":"from","operator":"contains","value":"x","action":"fileinto","destination":"Bills"}]}`)
	out, err := h(emailSessionContextForAccount(t, acct), raw)
	if err != nil {
		t.Fatalf("FilterSet: %v", err)
	}
	if svc.replaceCalls != 1 || svc.replaceAccount != acct {
		t.Fatalf("replace not scoped: calls=%d acct=%v", svc.replaceCalls, svc.replaceAccount)
	}
	if len(svc.replaceIn) != 1 || svc.replaceIn[0].Field != "from" {
		t.Fatalf("filters not forwarded: %+v", svc.replaceIn)
	}
	body := out.(FilterSetOut)
	if len(body.Filters) != 1 || body.Filters[0].ID != "gen-1" {
		t.Fatalf("normalised filters not returned: %+v", body.Filters)
	}
}

func TestFilterSetAcceptsExplicitEmptyFilters(t *testing.T) {
	svc := &fakeFilterService{replaceOut: nil}
	h := FilterSet(svc)
	out, err := h(emailSessionContext(t), json.RawMessage(`{"filters":[]}`))
	if err != nil {
		t.Fatalf("FilterSet: %v", err)
	}
	if svc.replaceCalls != 1 {
		t.Fatalf("replace calls=%d, want 1", svc.replaceCalls)
	}
	if svc.replaceIn == nil {
		t.Fatal("explicit empty filters must reach the service as []")
	}
	if body := out.(FilterSetOut); body.Filters == nil {
		t.Fatal("nil service output must serialise as []")
	}
}

func TestFilterSetValidationErrorIs422(t *testing.T) {
	svc := &fakeFilterService{replaceErr: &MailFilterRejected{Code: "email_filter_action_invalid"}}
	h := FilterSet(svc)
	raw := json.RawMessage(`{"filters":[{"name":"Bad","field":"from","operator":"contains","value":"x","action":"teleport"}]}`)
	_, err := h(emailSessionContext(t), raw)
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 422 {
		t.Fatalf("expected 422 problem, got %v", err)
	}
	if p.Detail != "email_filter_action_invalid" {
		t.Fatalf("detail=%q want the validation code", p.Detail)
	}
}

func TestFilterSetRequiresFiltersField(t *testing.T) {
	for _, raw := range []json.RawMessage{
		json.RawMessage(`{}`),
		json.RawMessage(`{"filters":null}`),
	} {
		svc := &fakeFilterService{}
		h := FilterSet(svc)
		_, err := h(emailSessionContext(t), raw)
		var p *wmhttp.Problem
		if !errors.As(err, &p) || p.Status != 400 || p.Type != wmhttp.ProblemInvalidArgs {
			t.Fatalf("expected 400 invalid-args problem for %s, got %v", raw, err)
		}
		if svc.replaceCalls != 0 {
			t.Fatalf("missing filters must not reach the service for %s", raw)
		}
	}
}

func TestFilterSetMalformedBodyIs400(t *testing.T) {
	svc := &fakeFilterService{}
	h := FilterSet(svc)
	_, err := h(emailSessionContext(t), json.RawMessage(`not json`))
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 400 {
		t.Fatalf("expected 400 problem, got %v", err)
	}
	if svc.replaceCalls != 0 {
		t.Fatal("malformed body must not reach the service")
	}
}

func TestFilterSetUnwiredServiceIsUnavailable(t *testing.T) {
	h := FilterSet(nil)
	_, err := h(emailSessionContext(t), json.RawMessage(`{"filters":[]}`))
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 503 || p.Type != wmhttp.ProblemUnavailable {
		t.Fatalf("expected 503 unavailable problem, got %v", err)
	}
}

func TestFilterSetServiceErrorIsUnavailable(t *testing.T) {
	svc := &fakeFilterService{replaceErr: errors.New("core down")}
	h := FilterSet(svc)
	raw := json.RawMessage(`{"filters":[]}`)
	_, err := h(emailSessionContext(t), raw)
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 503 || p.Type != wmhttp.ProblemUnavailable {
		t.Fatalf("expected 503 unavailable problem, got %v", err)
	}
}
