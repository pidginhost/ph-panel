// IMAP search-criteria builder for Phase 2 search.
//
// buildSearchCriteria turns a validated methods.Filter into a
// github.com/emersion/go-imap/v2 imap.SearchCriteria tree and reports
// whether the caller must apply the MIME attachment post-filter. The
// translation rules live in
// docs/superpowers/specs/2026-05-23-webmail-phase-2-search-design.md
// (§ "Filter to SearchCriteria translation"):
//
//   - terminal predicates map field-for-field onto SearchCriteria
//     entries (Header, Body, Text, Since, Before),
//   - AND nodes merge populated fields across children (single-valued
//     scalars take the more restrictive bound),
//   - OR nodes build a pairwise-nested Or tree because IMAP OR takes
//     exactly two operands per pair,
//   - NOT nodes wrap their single child in SearchCriteria.Not.
//
// HasAttachment is intentionally ignored here: IMAP exposes no
// portable attachment predicate. The Email/query handler applies a
// MIME post-filter (Stage C) to the SEARCH result, so this builder
// strips the field and lets the caller drive that step.
//
// Strings flow through as plain Go values. go-imap's wire encoder
// quotes, escapes, or sends literals as needed; this package never
// concatenates raw IMAP command fragments from user input.
//
// in_mailbox is also ignored — the caller selects the mailbox before
// invoking SEARCH, so the criteria need not (and must not) repeat the
// scope.

package adapter

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/emersion/go-imap/v2"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/http/methods"
)

// ErrUnknownFilterOperator is returned when validateFilter has
// already accepted a Filter but buildSearchCriteria still sees an
// Operator value it does not recognise. Hitting this from the handler
// path indicates a validator/builder drift bug; tests pin both sides
// to the same Operator constants to keep them in lockstep.
var ErrUnknownFilterOperator = errors.New("buildSearchCriteria: unknown operator")

// ErrInvalidFilterTree is returned when buildSearchCriteria is called
// with a tree shape validateFilter would have rejected. The production
// Email/query path validates first; this keeps future direct callers
// from turning invalid OR/NOT nodes into ALL or panics.
var ErrInvalidFilterTree = errors.New("buildSearchCriteria: invalid filter tree")

// buildSearchCriteria assumes its input has already passed
// validateFilter. It returns errors only on internal invariants (drift
// between validator and builder) rather than user-facing validation
// cases. The bool return is true when f contains has_attachment
// anywhere in the tree; SearchCriteria cannot represent that predicate,
// so the caller must evaluate the original filter during MIME
// post-filtering. The Email/query validator rejects nested
// has_attachment before production reaches this builder; propagating the
// signal here keeps direct callers from silently dropping it.
func buildSearchCriteria(f methods.Filter) (imap.SearchCriteria, bool, error) {
	nodeNeedsAttachmentPostFilter := f.HasAttachment != nil
	// Operator node: validator guarantees Conditions has the right
	// arity for the resolved operator.
	if f.Operator != "" || f.Conditions != nil {
		op := f.Operator
		if op == "" {
			op = methods.OperatorAND
		}
		switch op {
		case methods.OperatorAND:
			c, needsAttachmentPostFilter, err := buildAnd(f.Conditions)
			return c, needsAttachmentPostFilter || nodeNeedsAttachmentPostFilter, err
		case methods.OperatorOR:
			c, needsAttachmentPostFilter, err := buildOr(f.Conditions)
			return c, needsAttachmentPostFilter || nodeNeedsAttachmentPostFilter, err
		case methods.OperatorNOT:
			if len(f.Conditions) != 1 {
				return imap.SearchCriteria{}, false, fmt.Errorf("%w: NOT requires exactly one child, got %d", ErrInvalidFilterTree, len(f.Conditions))
			}
			child, needsAttachmentPostFilter, err := buildSearchCriteria(f.Conditions[0])
			if err != nil {
				return imap.SearchCriteria{}, false, err
			}
			return imap.SearchCriteria{Not: []imap.SearchCriteria{child}}, needsAttachmentPostFilter || nodeNeedsAttachmentPostFilter, nil
		default:
			return imap.SearchCriteria{}, false, fmt.Errorf("%w: %q", ErrUnknownFilterOperator, op)
		}
	}
	c, needsAttachmentPostFilter := terminalCriteria(f)
	return c, needsAttachmentPostFilter, nil
}

// terminalCriteria turns a validated terminal Filter node into a
// single SearchCriteria. validate guarantees no Conditions, no
// nested in_mailbox, and trimmed non-empty strings within length.
func terminalCriteria(f methods.Filter) (imap.SearchCriteria, bool) {
	out := imap.SearchCriteria{}

	if t := strings.TrimSpace(f.Text); t != "" {
		out.Text = append(out.Text, t)
	}
	if v := strings.TrimSpace(f.From); v != "" {
		out.Header = append(out.Header, headerKV("From", v))
	}
	if v := strings.TrimSpace(f.To); v != "" {
		out.Header = append(out.Header, headerKV("To", v))
	}
	if v := strings.TrimSpace(f.Cc); v != "" {
		out.Header = append(out.Header, headerKV("Cc", v))
	}
	if v := strings.TrimSpace(f.Bcc); v != "" {
		out.Header = append(out.Header, headerKV("Bcc", v))
	}
	if v := strings.TrimSpace(f.Subject); v != "" {
		out.Header = append(out.Header, headerKV("Subject", v))
	}
	if v := strings.TrimSpace(f.Body); v != "" {
		out.Body = append(out.Body, v)
	}
	if f.After != nil {
		// IMAP SINCE is inclusive on internal date; the spec maps
		// JMAP `after` straight onto it.
		out.Since = (*f.After).UTC()
	}
	if f.Before != nil {
		// IMAP BEFORE is exclusive on internal date; matches the
		// spec's "exclusive upper bound" wording.
		out.Before = (*f.Before).UTC()
	}
	// HasAttachment and InMailbox are intentionally not translated;
	// see file header.
	return out, f.HasAttachment != nil
}

func headerKV(key, value string) imap.SearchCriteriaHeaderField {
	return imap.SearchCriteriaHeaderField{Key: key, Value: value}
}

// buildAnd merges every child's criteria into a single
// SearchCriteria. Slice-typed fields are concatenated (multiple
// Headers / Body / Text / Or / Not / Flag in one criteria are
// implicitly ANDed by IMAP). Scalar date fields take the more
// restrictive bound when two children both set them, because IMAP's
// SearchCriteria has only one Since / Before slot per criteria
// struct.
func buildAnd(conds []methods.Filter) (imap.SearchCriteria, bool, error) {
	if len(conds) < 1 {
		return imap.SearchCriteria{}, false, fmt.Errorf("%w: AND requires at least one child", ErrInvalidFilterTree)
	}
	merged := imap.SearchCriteria{}
	needsAttachmentPostFilter := false
	for _, c := range conds {
		child, childNeedsAttachmentPostFilter, err := buildSearchCriteria(c)
		if err != nil {
			return imap.SearchCriteria{}, false, err
		}
		needsAttachmentPostFilter = needsAttachmentPostFilter || childNeedsAttachmentPostFilter
		mergeAnd(&merged, child)
	}
	return merged, needsAttachmentPostFilter, nil
}

func mergeAnd(dst *imap.SearchCriteria, src imap.SearchCriteria) {
	dst.SeqNum = append(dst.SeqNum, src.SeqNum...)
	dst.UID = append(dst.UID, src.UID...)

	dst.Since = laterTime(dst.Since, src.Since)
	dst.Before = earlierTime(dst.Before, src.Before)
	dst.SentSince = laterTime(dst.SentSince, src.SentSince)
	dst.SentBefore = earlierTime(dst.SentBefore, src.SentBefore)

	dst.Header = append(dst.Header, src.Header...)
	dst.Body = append(dst.Body, src.Body...)
	dst.Text = append(dst.Text, src.Text...)

	dst.Flag = append(dst.Flag, src.Flag...)
	dst.NotFlag = append(dst.NotFlag, src.NotFlag...)

	if src.Larger > 0 && (dst.Larger == 0 || src.Larger > dst.Larger) {
		dst.Larger = src.Larger
	}
	if src.Smaller > 0 && (dst.Smaller == 0 || src.Smaller < dst.Smaller) {
		dst.Smaller = src.Smaller
	}

	dst.Not = append(dst.Not, src.Not...)
	dst.Or = append(dst.Or, src.Or...)
	// ModSeq is intentionally unused by this builder. go-imap has a
	// single ModSeq slot, so adding it later needs an explicit merge
	// policy for metadata-scoped constraints.
}

func laterTime(a, b time.Time) time.Time {
	switch {
	case a.IsZero():
		return b
	case b.IsZero():
		return a
	case a.After(b):
		return a
	default:
		return b
	}
}

func earlierTime(a, b time.Time) time.Time {
	switch {
	case a.IsZero():
		return b
	case b.IsZero():
		return a
	case a.Before(b):
		return a
	default:
		return b
	}
}

// buildOr nests children pairwise: OR(c0, c1, c2, c3, c4)
// becomes Or: [[c0, OR(c1, OR(c2, OR(c3, c4)))]]. Validator
// guarantees len(conds) >= 2.
func buildOr(conds []methods.Filter) (imap.SearchCriteria, bool, error) {
	if len(conds) < 2 {
		return imap.SearchCriteria{}, false, fmt.Errorf("%w: OR requires at least two children, got %d", ErrInvalidFilterTree, len(conds))
	}
	children := make([]imap.SearchCriteria, 0, len(conds))
	needsAttachmentPostFilter := false
	for _, c := range conds {
		cc, childNeedsAttachmentPostFilter, err := buildSearchCriteria(c)
		if err != nil {
			return imap.SearchCriteria{}, false, err
		}
		needsAttachmentPostFilter = needsAttachmentPostFilter || childNeedsAttachmentPostFilter
		children = append(children, cc)
	}
	// Right-fold: nest from the tail. children[len-1] OR children[len-2]
	// produces the deepest pair, then wrap upward.
	tail := children[len(children)-1]
	for i := len(children) - 2; i >= 1; i-- {
		tail = imap.SearchCriteria{
			Or: [][2]imap.SearchCriteria{{children[i], tail}},
		}
	}
	return imap.SearchCriteria{
		Or: [][2]imap.SearchCriteria{{children[0], tail}},
	}, needsAttachmentPostFilter, nil
}
