package methods

import (
	"context"
	"encoding/json"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/receipts"
	wmhttp "github.com/pidginhost/ph-panel/apps/webmail/internal/http"
)

// ReceiptLister is the narrow surface Receipt/list consumes. The
// production *receipts.Repo satisfies it directly. Receipts are the
// inbound MDNs the fetch-path matcher recorded; this handler is the
// read side the SPA renders.
type ReceiptLister interface {
	ListReceipts(ctx context.Context, accountID uuid.UUID) ([]receipts.MessageReceipt, error)
}

// Compile-time check that the production repo satisfies the surface.
var _ ReceiptLister = (*receipts.Repo)(nil)

// ReceiptListOut is the JMAP-shape Receipt/list response. List is always
// present (possibly empty) so the SPA can rely on the field's shape.
type ReceiptListOut struct {
	List []receipts.Wire `json:"list"`
}

// ReceiptList returns the Receipt/list dispatcher handler. It returns
// every recorded receipt for the session's mailbox, newest first (the
// repo orders by received_at DESC).
func ReceiptList(svc ReceiptLister) wmhttp.Handler {
	return func(ctx context.Context, _ json.RawMessage) (any, error) {
		s, ok := SessionFromContext(ctx)
		if !ok {
			return nil, notAuthenticatedProblem()
		}
		if s.EmailAccountID == uuid.Nil {
			return nil, internalProblem("session has no account id")
		}
		if svc == nil {
			return nil, internalProblem("Receipt/list is not wired")
		}
		rows, err := svc.ListReceipts(ctx, s.EmailAccountID)
		if err != nil {
			return nil, internalProblem("could not list receipts")
		}
		out := ReceiptListOut{List: []receipts.Wire{}}
		for _, r := range rows {
			out.List = append(out.List, r.ToWire())
		}
		return out, nil
	}
}
