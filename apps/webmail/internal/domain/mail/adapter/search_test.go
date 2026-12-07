package adapter

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/http/methods"
)

func TestBuildSearchCriteria_EmptyTerminalReturnsAll(t *testing.T) {
	// A root with only in_mailbox is the folder-view case. The
	// builder doesn't see in_mailbox at all, so the criteria are
	// the zero value, which IMAP interprets as ALL.
	c := mustBuildSearchCriteria(t, methods.Filter{InMailbox: "mbox-inbox"})
	if !isZeroCriteria(c) {
		t.Fatalf("expected zero criteria (ALL), got %+v", c)
	}
}

func TestBuildSearchCriteria_TerminalHeaderFields(t *testing.T) {
	f := methods.Filter{
		InMailbox: "mbox-inbox",
		From:      "alice@example.com",
		To:        "bob@example.com",
		Cc:        "audit@example.com",
		Bcc:       "archive@example.com",
		Subject:   "renewal",
	}
	c := mustBuildSearchCriteria(t, f)
	wantHeaders := map[string]string{
		"From":    "alice@example.com",
		"To":      "bob@example.com",
		"Cc":      "audit@example.com",
		"Bcc":     "archive@example.com",
		"Subject": "renewal",
	}
	if len(c.Header) != len(wantHeaders) {
		t.Fatalf("expected %d headers, got %d", len(wantHeaders), len(c.Header))
	}
	for _, h := range c.Header {
		want, ok := wantHeaders[h.Key]
		if !ok {
			t.Fatalf("unexpected header %q", h.Key)
		}
		if h.Value != want {
			t.Fatalf("header %q: want %q got %q", h.Key, want, h.Value)
		}
	}
}

func TestBuildSearchCriteria_BodyAndText(t *testing.T) {
	f := methods.Filter{InMailbox: "mbox-inbox", Body: "invoice", Text: "ignore-me"}
	c := mustBuildSearchCriteria(t, f)
	if len(c.Body) != 1 || c.Body[0] != "invoice" {
		t.Fatalf("body: want [invoice], got %v", c.Body)
	}
	// Phase 1 legacy Text is also forwarded; the validator allows it
	// on the root.
	if len(c.Text) != 1 || c.Text[0] != "ignore-me" {
		t.Fatalf("text: want [ignore-me], got %v", c.Text)
	}
}

func TestBuildSearchCriteria_DatesTrimmedToUTC(t *testing.T) {
	loc := time.FixedZone("plus-2", 2*3600)
	after := time.Date(2026, 5, 1, 10, 0, 0, 0, loc)
	before := time.Date(2026, 6, 1, 22, 0, 0, 0, loc)
	f := methods.Filter{InMailbox: "mbox-inbox", After: &after, Before: &before}
	c := mustBuildSearchCriteria(t, f)
	if !c.Since.Equal(after.UTC()) {
		t.Fatalf("Since: want %v, got %v", after.UTC(), c.Since)
	}
	if !c.Before.Equal(before.UTC()) {
		t.Fatalf("Before: want %v, got %v", before.UTC(), c.Before)
	}
}

func TestBuildSearchCriteria_HasAttachmentIgnored(t *testing.T) {
	yes := true
	f := methods.Filter{InMailbox: "mbox-inbox", Subject: "x", HasAttachment: &yes}
	c, needsAttachmentPostFilter := mustBuildSearchCriteriaAllowAttachmentPostFilter(t, f)
	if !needsAttachmentPostFilter {
		t.Fatal("expected attachment post-filter signal")
	}
	// The post-filter handles attachments; SearchCriteria must not
	// encode it as a header or flag predicate.
	for _, h := range c.Header {
		if strings.Contains(strings.ToLower(h.Key), "attach") {
			t.Fatalf("attachment leaked into Header: %+v", h)
		}
	}
	if len(c.Flag) != 0 || len(c.NotFlag) != 0 {
		t.Fatalf("attachment leaked into Flag/NotFlag: %+v", c)
	}
}

func TestBuildSearchCriteria_RootOperatorHasAttachmentSignalsPostFilter(t *testing.T) {
	yes := true
	f := methods.Filter{
		InMailbox:     "mbox-inbox",
		HasAttachment: &yes,
		Operator:      methods.OperatorOR,
		Conditions: []methods.Filter{
			{Subject: "invoice"},
			{Body: "invoice"},
		},
	}
	c, needsAttachmentPostFilter := mustBuildSearchCriteriaAllowAttachmentPostFilter(t, f)
	if !needsAttachmentPostFilter {
		t.Fatal("expected attachment post-filter signal")
	}
	if len(c.Or) != 1 {
		t.Fatalf("expected OR criteria to remain intact, got %+v", c)
	}
}

func TestBuildSearchCriteria_AndMergesFields(t *testing.T) {
	yes := true
	f := methods.Filter{
		InMailbox: "mbox-inbox",
		Operator:  methods.OperatorAND,
		Conditions: []methods.Filter{
			{Subject: "renewal"},
			{From: "acme.com"},
			{Body: "invoice"},
			{HasAttachment: &yes}, // ignored in builder; doesn't break the merge
		},
	}
	c, needsAttachmentPostFilter := mustBuildSearchCriteriaAllowAttachmentPostFilter(t, f)
	if !needsAttachmentPostFilter {
		t.Fatal("expected attachment post-filter signal")
	}
	if len(c.Header) != 2 || len(c.Body) != 1 {
		t.Fatalf("expected 2 headers + 1 body, got %+v", c)
	}
}

func TestBuildSearchCriteria_AndCollapsesDateBounds(t *testing.T) {
	early := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	late := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	end1 := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	end2 := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	f := methods.Filter{
		InMailbox: "mbox-inbox",
		Operator:  methods.OperatorAND,
		Conditions: []methods.Filter{
			{After: &early, Before: &end2},
			{After: &late, Before: &end1},
		},
	}
	c := mustBuildSearchCriteria(t, f)
	if !c.Since.Equal(late) {
		t.Fatalf("Since: want max(%v,%v)=%v, got %v", early, late, late, c.Since)
	}
	if !c.Before.Equal(end1) {
		t.Fatalf("Before: want min(%v,%v)=%v, got %v", end1, end2, end1, c.Before)
	}
}

func TestBuildSearchCriteria_OrTwoChildren(t *testing.T) {
	f := methods.Filter{
		InMailbox: "mbox-inbox",
		Operator:  methods.OperatorOR,
		Conditions: []methods.Filter{
			{Subject: "renewal"},
			{Body: "renewal"},
		},
	}
	c := mustBuildSearchCriteria(t, f)
	if len(c.Or) != 1 {
		t.Fatalf("expected 1 OR pair, got %d (%+v)", len(c.Or), c.Or)
	}
	left, right := c.Or[0][0], c.Or[0][1]
	if len(left.Header) != 1 || left.Header[0].Key != "Subject" {
		t.Fatalf("OR left: want Subject header, got %+v", left)
	}
	if len(right.Body) != 1 || right.Body[0] != "renewal" {
		t.Fatalf("OR right: want body=renewal, got %+v", right)
	}
}

func TestBuildSearchCriteria_OrThreeChildrenNestsPairwise(t *testing.T) {
	// OR(a, b, c) → Or:[[a, OR(b,c)]]. Verifies we do not emit
	// multiple top-level Or pairs, which IMAP would AND together
	// instead of OR.
	f := methods.Filter{
		InMailbox: "mbox-inbox",
		Operator:  methods.OperatorOR,
		Conditions: []methods.Filter{
			{Subject: "a"},
			{Subject: "b"},
			{Subject: "c"},
		},
	}
	c := mustBuildSearchCriteria(t, f)
	if len(c.Or) != 1 {
		t.Fatalf("expected exactly 1 top-level Or pair, got %d", len(c.Or))
	}
	outerLeft, outerRight := c.Or[0][0], c.Or[0][1]
	if !hasSubjectHeader(outerLeft, "a") {
		t.Fatalf("outer left should hold Subject:a, got %+v", outerLeft)
	}
	if len(outerRight.Or) != 1 {
		t.Fatalf("outer right should hold a nested OR, got %+v", outerRight)
	}
	innerLeft, innerRight := outerRight.Or[0][0], outerRight.Or[0][1]
	if !hasSubjectHeader(innerLeft, "b") {
		t.Fatalf("inner left should hold Subject:b, got %+v", innerLeft)
	}
	if !hasSubjectHeader(innerRight, "c") {
		t.Fatalf("inner right should hold Subject:c, got %+v", innerRight)
	}
}

func TestBuildSearchCriteria_OrFourChildren(t *testing.T) {
	subs := []string{"a", "b", "c", "d"}
	conds := make([]methods.Filter, 0, len(subs))
	for _, s := range subs {
		conds = append(conds, methods.Filter{Subject: s})
	}
	f := methods.Filter{
		InMailbox:  "mbox-inbox",
		Operator:   methods.OperatorOR,
		Conditions: conds,
	}
	c := mustBuildSearchCriteria(t, f)
	// Expect three nested Or pairs total: a, b, c, d collected
	// pairwise from the right.
	collected := []string{}
	walkOr(c, &collected)
	if want := strings.Join(subs, ","); strings.Join(collected, ",") != want {
		t.Fatalf("subjects walked in order: want %s, got %s", want, strings.Join(collected, ","))
	}
}

func TestBuildSearchCriteria_AndOfOrsKeepsEachOrAsTopLevelConjunct(t *testing.T) {
	f := methods.Filter{
		InMailbox: "mbox-inbox",
		Operator:  methods.OperatorAND,
		Conditions: []methods.Filter{
			{
				Operator: methods.OperatorOR,
				Conditions: []methods.Filter{
					{Subject: "a"},
					{Subject: "b"},
				},
			},
			{
				Operator: methods.OperatorOR,
				Conditions: []methods.Filter{
					{From: "c@example.com"},
					{From: "d@example.com"},
				},
			},
		},
	}
	c := mustBuildSearchCriteria(t, f)
	if len(c.Or) != 2 {
		t.Fatalf("expected 2 top-level OR pairs, got %d (%+v)", len(c.Or), c.Or)
	}
	if !hasSubjectHeader(c.Or[0][0], "a") || !hasSubjectHeader(c.Or[0][1], "b") {
		t.Fatalf("first OR pair should be Subject:a OR Subject:b, got %+v", c.Or[0])
	}
	if headerValue(c.Or[1][0], "From") != "c@example.com" || headerValue(c.Or[1][1], "From") != "d@example.com" {
		t.Fatalf("second OR pair should be From:c OR From:d, got %+v", c.Or[1])
	}
}

func TestBuildSearchCriteria_NotWrapsSingleChild(t *testing.T) {
	f := methods.Filter{
		InMailbox: "mbox-inbox",
		Operator:  methods.OperatorNOT,
		Conditions: []methods.Filter{
			{Subject: "noise"},
		},
	}
	c := mustBuildSearchCriteria(t, f)
	if len(c.Not) != 1 {
		t.Fatalf("expected 1 Not entry, got %+v", c.Not)
	}
	if !hasSubjectHeader(c.Not[0], "noise") {
		t.Fatalf("Not[0] should hold Subject:noise, got %+v", c.Not[0])
	}
}

func TestBuildSearchCriteria_DefaultOperatorIsAND(t *testing.T) {
	// Operator empty + Conditions populated → AND merge.
	f := methods.Filter{
		InMailbox: "mbox-inbox",
		Conditions: []methods.Filter{
			{Subject: "a"},
			{Body: "b"},
		},
	}
	c := mustBuildSearchCriteria(t, f)
	if len(c.Header) != 1 || len(c.Body) != 1 || len(c.Or) != 0 {
		t.Fatalf("default-AND merge wrong: %+v", c)
	}
}

func TestBuildSearchCriteria_UnknownOperatorErrors(t *testing.T) {
	// validator normally catches this; the builder still defends.
	f := methods.Filter{
		InMailbox: "mbox-inbox",
		Operator:  "XOR",
		Conditions: []methods.Filter{
			{Subject: "a"},
			{Subject: "b"},
		},
	}
	_, _, err := buildSearchCriteria(f)
	if !errors.Is(err, ErrUnknownFilterOperator) {
		t.Fatalf("expected ErrUnknownFilterOperator, got %v", err)
	}
}

func TestBuildSearchCriteria_InvalidOperatorArityErrors(t *testing.T) {
	tests := []struct {
		name string
		f    methods.Filter
	}{
		{
			name: "and-empty",
			f:    methods.Filter{InMailbox: "mbox-inbox", Operator: methods.OperatorAND, Conditions: []methods.Filter{}},
		},
		{
			name: "default-and-empty",
			f:    methods.Filter{InMailbox: "mbox-inbox", Conditions: []methods.Filter{}},
		},
		{
			name: "or-empty",
			f:    methods.Filter{InMailbox: "mbox-inbox", Operator: methods.OperatorOR, Conditions: []methods.Filter{}},
		},
		{
			name: "or-one",
			f: methods.Filter{InMailbox: "mbox-inbox", Operator: methods.OperatorOR, Conditions: []methods.Filter{
				{Subject: "only"},
			}},
		},
		{
			name: "not-zero",
			f:    methods.Filter{InMailbox: "mbox-inbox", Operator: methods.OperatorNOT, Conditions: []methods.Filter{}},
		},
		{
			name: "not-two",
			f: methods.Filter{InMailbox: "mbox-inbox", Operator: methods.OperatorNOT, Conditions: []methods.Filter{
				{Subject: "a"},
				{Subject: "b"},
			}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := buildSearchCriteria(tt.f)
			if !errors.Is(err, ErrInvalidFilterTree) {
				t.Fatalf("expected ErrInvalidFilterTree, got %v", err)
			}
		})
	}
}

func TestBuildSearchCriteria_DefensivelySignalsNestedAttachmentPostFilter(t *testing.T) {
	yes := true
	f := methods.Filter{
		InMailbox: "mbox-inbox",
		Operator:  methods.OperatorOR,
		Conditions: []methods.Filter{
			{Subject: "invoice"},
			{Operator: methods.OperatorNOT, Conditions: []methods.Filter{
				{HasAttachment: &yes},
			}},
		},
	}
	_, needsAttachmentPostFilter := mustBuildSearchCriteriaAllowAttachmentPostFilter(t, f)
	if !needsAttachmentPostFilter {
		t.Fatal("expected attachment post-filter signal")
	}
}

// IMAP wire-safety: go-imap's encoder quotes / escapes / sends
// literals for special bytes. The builder must pass strings through
// untouched so the encoder gets to do its job; these tests pin that
// invariant.
func TestBuildSearchCriteria_PassesUnescapedStrings(t *testing.T) {
	tricky := map[string]string{
		"quote":     `"OR ALL`,
		"backslash": `a\b`,
		"crlf":      "a\r\nOR ALL",
		"non-ascii": "résumé naïve",
	}
	for label, value := range tricky {
		t.Run(label, func(t *testing.T) {
			fields := []struct {
				name  string
				build func(string) methods.Filter
				get   func(c imap.SearchCriteria) string
			}{
				{
					name:  "From",
					build: func(v string) methods.Filter { return methods.Filter{InMailbox: "x", From: v} },
					get:   func(c imap.SearchCriteria) string { return headerValue(c, "From") },
				},
				{
					name:  "To",
					build: func(v string) methods.Filter { return methods.Filter{InMailbox: "x", To: v} },
					get:   func(c imap.SearchCriteria) string { return headerValue(c, "To") },
				},
				{
					name:  "Subject",
					build: func(v string) methods.Filter { return methods.Filter{InMailbox: "x", Subject: v} },
					get:   func(c imap.SearchCriteria) string { return headerValue(c, "Subject") },
				},
				{
					name:  "Body",
					build: func(v string) methods.Filter { return methods.Filter{InMailbox: "x", Body: v} },
					get: func(c imap.SearchCriteria) string {
						if len(c.Body) == 0 {
							return ""
						}
						return c.Body[0]
					},
				},
			}
			for _, fld := range fields {
				c := mustBuildSearchCriteria(t, fld.build(value))
				got := fld.get(c)
				if got != value {
					t.Fatalf("%s/%s: want %q passed through, got %q", label, fld.name, value, got)
				}
			}
		})
	}
}

func TestBuildSearchCriteria_BuilderDoesNotChangePhase1Behaviour(t *testing.T) {
	// Phase 1 callers: root-only with text/from/subject/has_attachment.
	// Builder runs but adapter (Stage C) still has to handle attachment.
	// Verify the criteria reflect exactly the IMAP-translatable subset.
	yes := true
	f := methods.Filter{
		InMailbox:     "mbox-inbox",
		Text:          "x",
		From:          "y@z",
		Subject:       "s",
		HasAttachment: &yes,
	}
	c, needsAttachmentPostFilter := mustBuildSearchCriteriaAllowAttachmentPostFilter(t, f)
	if !needsAttachmentPostFilter {
		t.Fatal("expected attachment post-filter signal")
	}
	if len(c.Text) != 1 || c.Text[0] != "x" {
		t.Fatalf("text: %v", c.Text)
	}
	if headerValue(c, "From") != "y@z" {
		t.Fatalf("From: %v", c.Header)
	}
	if headerValue(c, "Subject") != "s" {
		t.Fatalf("Subject: %v", c.Header)
	}
}

func TestMergeAndKeepsSizeBounds(t *testing.T) {
	dst := imap.SearchCriteria{
		Larger:  100,
		Smaller: 500,
	}
	mergeAnd(&dst, imap.SearchCriteria{
		Larger:  200,
		Smaller: 250,
	})
	if dst.Larger != 200 {
		t.Fatalf("Larger: want 200, got %d", dst.Larger)
	}
	if dst.Smaller != 250 {
		t.Fatalf("Smaller: want 250, got %d", dst.Smaller)
	}
	mergeAnd(&dst, imap.SearchCriteria{})
	if dst.Larger != 200 || dst.Smaller != 250 {
		t.Fatalf("zero size bounds should not displace populated bounds: %+v", dst)
	}
}

// --- helpers ---

func mustBuildSearchCriteria(t *testing.T, f methods.Filter) imap.SearchCriteria {
	t.Helper()
	c, needsAttachmentPostFilter := mustBuildSearchCriteriaAllowAttachmentPostFilter(t, f)
	if needsAttachmentPostFilter {
		t.Fatal("unexpected attachment post-filter signal")
	}
	return c
}

func mustBuildSearchCriteriaAllowAttachmentPostFilter(t *testing.T, f methods.Filter) (imap.SearchCriteria, bool) {
	t.Helper()
	c, needsAttachmentPostFilter, err := buildSearchCriteria(f)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	return c, needsAttachmentPostFilter
}

func isZeroCriteria(c imap.SearchCriteria) bool {
	return len(c.Header) == 0 &&
		len(c.Body) == 0 &&
		len(c.Text) == 0 &&
		len(c.Flag) == 0 &&
		len(c.NotFlag) == 0 &&
		len(c.Or) == 0 &&
		len(c.Not) == 0 &&
		c.Since.IsZero() &&
		c.Before.IsZero() &&
		c.SentSince.IsZero() &&
		c.SentBefore.IsZero() &&
		c.Larger == 0 && c.Smaller == 0 &&
		c.ModSeq == nil
}

func hasSubjectHeader(c imap.SearchCriteria, want string) bool {
	for _, h := range c.Header {
		if h.Key == "Subject" && h.Value == want {
			return true
		}
	}
	return false
}

func headerValue(c imap.SearchCriteria, key string) string {
	for _, h := range c.Header {
		if h.Key == key {
			return h.Value
		}
	}
	return ""
}

// walkOr collects Subject header values in OR-tree traversal order,
// left-to-right. Used to assert 4-child OR(a,b,c,d) preserves the
// original ordering through pairwise nesting.
func walkOr(c imap.SearchCriteria, out *[]string) {
	if len(c.Or) == 0 {
		if v := headerValue(c, "Subject"); v != "" {
			*out = append(*out, v)
		}
		return
	}
	for _, pair := range c.Or {
		walkOr(pair[0], out)
		walkOr(pair[1], out)
	}
}
