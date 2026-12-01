package methods

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestValidateFilter_AcceptsPhase1FolderPayload(t *testing.T) {
	// Plain folder view with no filter is the most common Phase 1
	// payload and must keep validating.
	f := Filter{InMailbox: "mbox-inbox"}
	if err := validateFilter(f); err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
}

func TestValidateFilter_AcceptsPhase1LegacyTerminals(t *testing.T) {
	hasAttachment := false
	f := Filter{
		InMailbox:     "mbox-inbox",
		Text:          "invoice",
		From:          "acme.com",
		Subject:       "April",
		HasAttachment: &hasAttachment,
	}
	if err := validateFilter(f); err != nil {
		t.Fatalf("expected legacy Phase 1 fields to validate, got %v", err)
	}
}

func TestValidateFilter_AcceptsPhase2Terminals(t *testing.T) {
	now := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	end := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	f := Filter{
		InMailbox: "mbox-inbox",
		To:        "ops@example.com",
		Cc:        "audit@example.com",
		Bcc:       "archive@example.com",
		Body:      "renewal",
		Before:    &end,
		After:     &now,
	}
	if err := validateFilter(f); err != nil {
		t.Fatalf("expected Phase 2 terminals to validate, got %v", err)
	}
}

func TestValidateFilter_RejectsMissingRootMailbox(t *testing.T) {
	err := validateFilter(Filter{Subject: "x"})
	mustReason(t, err, FilterErrorRootMailbox)
}

func TestValidateFilter_RejectsWhitespaceOnlyRootMailbox(t *testing.T) {
	err := validateFilter(Filter{InMailbox: "   "})
	mustReason(t, err, FilterErrorRootMailbox)
}

func TestValidateFilter_RejectsNestedInMailbox(t *testing.T) {
	f := Filter{
		InMailbox: "mbox-inbox",
		Operator:  OperatorOR,
		Conditions: []Filter{
			{Subject: "a"},
			{InMailbox: "mbox-other"},
		},
	}
	err := validateFilter(f)
	mustReason(t, err, FilterErrorNestedMailbox)
}

func TestValidateFilter_RejectsNestedText(t *testing.T) {
	f := Filter{
		InMailbox: "mbox-inbox",
		Operator:  OperatorOR,
		Conditions: []Filter{
			{Subject: "a"},
			{Text: "b"},
		},
	}
	err := validateFilter(f)
	mustReason(t, err, FilterErrorNestedText)
}

func TestValidateFilter_RejectsNestedHasAttachment(t *testing.T) {
	hasAttachment := true
	f := Filter{
		InMailbox: "mbox-inbox",
		Operator:  OperatorAND,
		Conditions: []Filter{
			{Subject: "invoice"},
			{HasAttachment: &hasAttachment},
		},
	}
	err := validateFilter(f)
	mustReason(t, err, FilterErrorNestedHasAttachment)
}

func TestValidateFilter_AcceptsRootHasAttachmentWithOperator(t *testing.T) {
	hasAttachment := true
	f := Filter{
		InMailbox:     "mbox-inbox",
		HasAttachment: &hasAttachment,
		Operator:      OperatorOR,
		Conditions: []Filter{
			{Subject: "invoice"},
			{Body: "invoice"},
		},
	}
	if err := validateFilter(f); err != nil {
		t.Fatalf("root has_attachment with operator should validate, got %v", err)
	}
}

func TestValidateFilter_RejectsMixedTerminalAndConditions(t *testing.T) {
	f := Filter{
		InMailbox: "mbox-inbox",
		Operator:  OperatorOR,
		Subject:   "x", // terminal field beside operator+conditions on the root
		Conditions: []Filter{
			{Subject: "a"},
			{Body: "b"},
		},
	}
	err := validateFilter(f)
	mustReason(t, err, FilterErrorMixedNode)
}

func TestValidateFilter_RejectsEmptyNestedNode(t *testing.T) {
	f := Filter{
		InMailbox: "mbox-inbox",
		Operator:  OperatorAND,
		Conditions: []Filter{
			{}, // empty nested node
		},
	}
	err := validateFilter(f)
	mustReason(t, err, FilterErrorEmptyNode)
}

func TestValidateFilter_RejectsEmptyOR(t *testing.T) {
	f := Filter{
		InMailbox:  "mbox-inbox",
		Operator:   OperatorOR,
		Conditions: []Filter{},
	}
	err := validateFilter(f)
	mustReason(t, err, FilterErrorOrChildren)
}

func TestValidateFilter_RejectsEmptyAND(t *testing.T) {
	f := Filter{
		InMailbox:  "mbox-inbox",
		Operator:   OperatorAND,
		Conditions: []Filter{},
	}
	err := validateFilter(f)
	mustReason(t, err, FilterErrorAndChildren)
}

func TestValidateFilter_RejectsDefaultANDWithEmptyConditions(t *testing.T) {
	f := Filter{
		InMailbox:  "mbox-inbox",
		Conditions: []Filter{},
	}
	err := validateFilter(f)
	mustReason(t, err, FilterErrorAndChildren)
}

func TestValidateFilter_RejectsOROfOne(t *testing.T) {
	f := Filter{
		InMailbox: "mbox-inbox",
		Operator:  OperatorOR,
		Conditions: []Filter{
			{Subject: "only"},
		},
	}
	err := validateFilter(f)
	mustReason(t, err, FilterErrorOrChildren)
}

func TestValidateFilter_RejectsNOTWithZeroChildren(t *testing.T) {
	f := Filter{
		InMailbox:  "mbox-inbox",
		Operator:   OperatorNOT,
		Conditions: []Filter{},
	}
	err := validateFilter(f)
	mustReason(t, err, FilterErrorNotChildren)
}

func TestValidateFilter_RejectsNOTWithTwoChildren(t *testing.T) {
	f := Filter{
		InMailbox: "mbox-inbox",
		Operator:  OperatorNOT,
		Conditions: []Filter{
			{Subject: "a"},
			{Subject: "b"},
		},
	}
	err := validateFilter(f)
	mustReason(t, err, FilterErrorNotChildren)
}

func TestValidateFilter_AcceptsNestedNOT(t *testing.T) {
	// NOT(NOT(NOT(subject:"x"))) — three levels deep, well under
	// MaxFilterDepth.
	f := Filter{
		InMailbox: "mbox-inbox",
		Operator:  OperatorNOT,
		Conditions: []Filter{
			{Operator: OperatorNOT, Conditions: []Filter{
				{Operator: OperatorNOT, Conditions: []Filter{
					{Subject: "x"},
				}},
			}},
		},
	}
	if err := validateFilter(f); err != nil {
		t.Fatalf("nested NOT should validate, got %v", err)
	}
}

func TestValidateFilter_RejectsDepthOverMax(t *testing.T) {
	// Build a chain of MaxFilterDepth+2 NOTs to ensure the depth
	// guard fires.
	f := Filter{Subject: "leaf"}
	for i := 0; i < MaxFilterDepth+2; i++ {
		f = Filter{Operator: OperatorNOT, Conditions: []Filter{f}}
	}
	// wrap in a root with InMailbox
	root := Filter{InMailbox: "mbox-inbox", Operator: OperatorNOT, Conditions: []Filter{f}}
	err := validateFilter(root)
	mustReason(t, err, FilterErrorDepth)
}

func TestValidateFilter_RejectsNodesOverMax(t *testing.T) {
	// Build a wide OR with >MaxFilterNodes terminals.
	conds := make([]Filter, MaxFilterNodes+5)
	for i := range conds {
		conds[i] = Filter{Subject: "x"}
	}
	root := Filter{InMailbox: "mbox-inbox", Operator: OperatorOR, Conditions: conds}
	err := validateFilter(root)
	mustReason(t, err, FilterErrorNodes)
}

func TestValidateFilter_RejectsOversizedTerm(t *testing.T) {
	big := strings.Repeat("a", MaxSearchTermBytes+1)
	err := validateFilter(Filter{InMailbox: "mbox-inbox", Subject: big})
	mustReason(t, err, FilterErrorTermTooLong)
}

func TestValidateFilter_RejectsWhitespaceOnlyTerm(t *testing.T) {
	err := validateFilter(Filter{InMailbox: "mbox-inbox", Subject: "   "})
	mustReason(t, err, FilterErrorBlankTerm)
}

func TestValidateFilter_AcceptsTermAtLimitAfterTrimming(t *testing.T) {
	term := strings.Repeat("a", MaxSearchTermBytes)
	f := Filter{InMailbox: "mbox-inbox", Subject: " \t" + term + "\n "}
	if err := validateFilter(f); err != nil {
		t.Fatalf("expected term at trimmed byte limit to validate, got %v", err)
	}
}

func TestValidateFilter_BeforeAfterReversedStillValid(t *testing.T) {
	// before > after is the user's prerogative; IMAP returns empty.
	end := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	start := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	f := Filter{InMailbox: "mbox-inbox", Before: &end, After: &start}
	if err := validateFilter(f); err != nil {
		t.Fatalf("before > after should be accepted, got %v", err)
	}
}

func TestValidateFilter_DefaultOperatorIsAND(t *testing.T) {
	// Operator empty + Conditions populated should validate as AND.
	f := Filter{
		InMailbox: "mbox-inbox",
		Conditions: []Filter{
			{Subject: "a"},
			{Body: "b"},
		},
	}
	if err := validateFilter(f); err != nil {
		t.Fatalf("default-AND should validate, got %v", err)
	}
}

func TestValidateFilter_UnknownOperatorRejected(t *testing.T) {
	f := Filter{
		InMailbox: "mbox-inbox",
		Operator:  "XOR",
		Conditions: []Filter{
			{Subject: "a"},
			{Subject: "b"},
		},
	}
	err := validateFilter(f)
	mustReason(t, err, FilterErrorUnknownOp)
}

func TestValidateFilter_OperatorWithoutConditionsRejected(t *testing.T) {
	f := Filter{InMailbox: "mbox-inbox", Operator: OperatorAND, Subject: "x"}
	err := validateFilter(f)
	mustReason(t, err, FilterErrorOperatorOnTerm)
}

func TestValidateFilter_OperatorWithoutConditionFieldRejected(t *testing.T) {
	f := Filter{InMailbox: "mbox-inbox", Operator: OperatorAND}
	err := validateFilter(f)
	mustReason(t, err, FilterErrorOperatorOnTerm)
}

func TestAsFilterValidationError_UnwrapsChain(t *testing.T) {
	inner := &FilterValidationError{Code: FilterErrorDepth, Detail: "x"}
	wrapped := fmt.Errorf("validator: %w", inner)
	got, ok := AsFilterValidationError(wrapped)
	if !ok {
		t.Fatal("expected to unwrap FilterValidationError")
	}
	if got.Code != FilterErrorDepth {
		t.Fatalf("expected code %q, got %q", FilterErrorDepth, got.Code)
	}
}

// mustReason asserts that err is a FilterValidationError with the
// expected Code. Helper so individual tests stay readable.
func mustReason(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error %q, got nil", want)
	}
	got, ok := AsFilterValidationError(err)
	if !ok {
		t.Fatalf("expected FilterValidationError, got %T: %v", err, err)
	}
	if got.Code != want {
		t.Fatalf("expected code %q, got %q (%s)", want, got.Code, got.Detail)
	}
}
