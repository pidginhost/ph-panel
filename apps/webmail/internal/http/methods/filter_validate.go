package methods

import (
	"errors"
	"fmt"
	"strings"
)

// FilterValidationError is the typed error validateFilter returns so
// the Email/query handler can wrap it in a JMAP invalid-arguments
// problem without string-matching messages.
type FilterValidationError struct {
	Code   string // stable identifier; see FilterError* constants
	Detail string // free-form context useful for operators
}

func (e *FilterValidationError) Error() string {
	if e.Detail == "" {
		return e.Code
	}
	return e.Code + ": " + e.Detail
}

// Stable validation reason codes. SPA + tests pin to these strings;
// detail text may change.
const (
	FilterErrorRootMailbox         = "filter_root_mailbox_required"
	FilterErrorNestedMailbox       = "filter_nested_mailbox_forbidden"
	FilterErrorNestedText          = "filter_nested_text_forbidden"
	FilterErrorNestedHasAttachment = "filter_nested_has_attachment_forbidden"
	FilterErrorMixedNode           = "filter_mixed_terminal_and_conditions"
	FilterErrorEmptyNode           = "filter_empty_node"
	FilterErrorUnknownOp           = "filter_unknown_operator"
	FilterErrorAndChildren         = "filter_and_requires_child"
	FilterErrorOrChildren          = "filter_or_requires_two_children"
	FilterErrorNotChildren         = "filter_not_requires_exactly_one_child"
	FilterErrorDepth               = "filter_depth_exceeds_max"
	FilterErrorNodes               = "filter_nodes_exceed_max"
	FilterErrorTermTooLong         = "filter_term_exceeds_max_bytes"
	FilterErrorBlankTerm           = "filter_term_blank"
	FilterErrorOperatorOnTerm      = "filter_operator_on_terminal_node"
)

// validateFilter walks the filter tree top-down and returns the first
// rule violation. validateFilter is pure: it must not touch I/O or
// modify the input. Callers (Email/query handler, SavedSearch/set)
// invoke it before any IMAP or DB work.
//
// The contract:
//
//   - The root node MUST set InMailbox to a canonical mailbox id.
//   - Nested nodes (anything reached through Conditions) MUST NOT set
//     InMailbox — the root's mailbox scope applies to the whole tree.
//   - The legacy `text` field is a Phase 1 broad IMAP TEXT search; it
//     is only meaningful on the root node and is rejected anywhere
//     deeper in the tree so search trees do not accidentally widen
//     scope past what the user typed.
//   - `has_attachment` is only allowed on the root node. Attachment
//     filtering is a whole-result MIME post-filter, not an IMAP-
//     searchable predicate that can be nested under OR/NOT.
//   - A node is either a terminal (any terminal field set, Conditions
//     empty) or an operator node (Conditions populated, no terminal
//     fields apart from the root mailbox and root has_attachment).
//     Mixed nodes are rejected.
//   - An operator node defaults to AND when Operator is unset and
//     Conditions is populated. The IMAP-side builder will treat empty
//     Operator as AND; the validator enforces children-count rules
//     against the resolved operator.
//   - AND needs ≥1 child. OR needs ≥2 children. NOT needs exactly 1.
//   - Tree depth must be ≤ MaxFilterDepth; total nodes must be ≤
//     MaxFilterNodes. Both bounds keep validator + builder work
//     small even on adversarial payloads.
//   - Every non-empty string field must be ≤ MaxSearchTermBytes
//     after trimming whitespace. Empty strings are ignored (treated
//     as "no constraint"), not errors, so a SPA that sends
//     `subject: ""` for an empty chip stays valid. Whitespace-only
//     strings are rejected so a malformed chip cannot silently turn
//     into an unfiltered folder view.
//
// before > after is intentionally accepted: IMAP returns an empty
// result set, which is what the caller asked for. We do not second-
// guess the user's date math.
func validateFilter(f Filter) error {
	nodes := 0
	return walkValidate(f, true, 0, &nodes)
}

func walkValidate(f Filter, root bool, depth int, nodes *int) error {
	if depth > MaxFilterDepth {
		return &FilterValidationError{Code: FilterErrorDepth, Detail: fmt.Sprintf("depth %d > %d", depth, MaxFilterDepth)}
	}
	*nodes++
	if *nodes > MaxFilterNodes {
		return &FilterValidationError{Code: FilterErrorNodes, Detail: fmt.Sprintf("nodes > %d", MaxFilterNodes)}
	}

	// in_mailbox: required on root, forbidden in nested nodes. The
	// trim mirrors what the handler does on the root field; nested
	// nodes are rejected even when set to whitespace because a
	// non-empty value at all is the signal we want to ban.
	if root {
		if strings.TrimSpace(f.InMailbox) == "" {
			return &FilterValidationError{Code: FilterErrorRootMailbox}
		}
	} else if f.InMailbox != "" {
		return &FilterValidationError{Code: FilterErrorNestedMailbox}
	}

	// `text` is the Phase 1 broad TEXT search; only allowed on root.
	if !root && strings.TrimSpace(f.Text) != "" {
		return &FilterValidationError{Code: FilterErrorNestedText}
	}
	if !root && f.HasAttachment != nil {
		return &FilterValidationError{Code: FilterErrorNestedHasAttachment}
	}

	hasRootAttachmentPostFilter := root && f.HasAttachment != nil
	hasTerminal := nodeHasTerminal(f, root)
	hasConditionField := f.Conditions != nil
	hasOperator := f.Operator != ""

	if hasOperator && !hasConditionField {
		// Operator without Conditions is meaningless on a terminal
		// node; either the client sent a stray operator or it
		// forgot to attach children.
		return &FilterValidationError{Code: FilterErrorOperatorOnTerm}
	}
	if hasRootAttachmentPostFilter && hasConditionField {
		withoutAttachment := f
		withoutAttachment.HasAttachment = nil
		hasTerminal = nodeHasTerminal(withoutAttachment, root)
	}
	if hasTerminal && hasConditionField {
		return &FilterValidationError{Code: FilterErrorMixedNode}
	}
	if !hasTerminal && !hasConditionField {
		// A root with only InMailbox is allowed (folder view); a
		// nested empty node is not.
		if root {
			// Root with only in_mailbox is valid (matches Phase 1
			// folder semantics). Validate term lengths still.
			return validateTerms(f)
		}
		return &FilterValidationError{Code: FilterErrorEmptyNode}
	}

	if hasTerminal {
		return validateTerms(f)
	}

	// Operator node. Resolve default + validate children count.
	op := f.Operator
	if op == "" {
		op = OperatorAND
	}
	switch op {
	case OperatorAND:
		if len(f.Conditions) < 1 {
			return &FilterValidationError{Code: FilterErrorAndChildren}
		}
	case OperatorOR:
		if len(f.Conditions) < 2 {
			return &FilterValidationError{Code: FilterErrorOrChildren, Detail: fmt.Sprintf("got %d", len(f.Conditions))}
		}
	case OperatorNOT:
		if len(f.Conditions) != 1 {
			return &FilterValidationError{Code: FilterErrorNotChildren, Detail: fmt.Sprintf("got %d", len(f.Conditions))}
		}
	default:
		return &FilterValidationError{Code: FilterErrorUnknownOp, Detail: string(f.Operator)}
	}

	for i := range f.Conditions {
		if err := walkValidate(f.Conditions[i], false, depth+1, nodes); err != nil {
			return err
		}
	}
	return nil
}

// nodeHasTerminal returns true when the node carries at least one
// terminal filter predicate. Empty strings are still ignored, but
// whitespace-only strings count as terminal so validateTerms can
// reject them instead of letting the request degrade into a folder
// view. On the root node we ignore InMailbox when classifying because
// root + only-InMailbox is the legitimate "folder view, no other
// filter" payload.
func nodeHasTerminal(f Filter, root bool) bool {
	if !root && f.InMailbox != "" {
		// caught by FilterErrorNestedMailbox upstream; treat as
		// terminal so we don't double-error here.
		return true
	}
	if f.Text != "" ||
		f.From != "" ||
		f.To != "" ||
		f.Cc != "" ||
		f.Bcc != "" ||
		f.Subject != "" ||
		f.Body != "" {
		return true
	}
	if f.HasAttachment != nil {
		return true
	}
	if f.Before != nil || f.After != nil {
		return true
	}
	return false
}

// validateTerms enforces the per-field byte cap on every string
// predicate. The cap is in bytes (not runes) because IMAP server
// limits are byte-oriented; a UTF-8 string just under the rune cap
// could blow past the byte cap on the wire.
func validateTerms(f Filter) error {
	if err := termWithin("text", f.Text); err != nil {
		return err
	}
	if err := termWithin("from", f.From); err != nil {
		return err
	}
	if err := termWithin("to", f.To); err != nil {
		return err
	}
	if err := termWithin("cc", f.Cc); err != nil {
		return err
	}
	if err := termWithin("bcc", f.Bcc); err != nil {
		return err
	}
	if err := termWithin("subject", f.Subject); err != nil {
		return err
	}
	if err := termWithin("body", f.Body); err != nil {
		return err
	}
	return nil
}

func termWithin(name, value string) error {
	if value == "" {
		return nil
	}
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return &FilterValidationError{
			Code:   FilterErrorBlankTerm,
			Detail: name,
		}
	}
	if len(trimmed) > MaxSearchTermBytes {
		return &FilterValidationError{
			Code:   FilterErrorTermTooLong,
			Detail: fmt.Sprintf("%s: %d > %d bytes", name, len(trimmed), MaxSearchTermBytes),
		}
	}
	return nil
}

// AsFilterValidationError unwraps an error chain to the first
// FilterValidationError so callers (handler, saved-search RPC) can
// surface the stable Code in their problem payloads without
// repeating the unwrap boilerplate.
func AsFilterValidationError(err error) (*FilterValidationError, bool) {
	var ferr *FilterValidationError
	if errors.As(err, &ferr) {
		return ferr, true
	}
	return nil, false
}
