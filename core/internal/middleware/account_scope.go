package middleware

import (
	"context"
	"database/sql"
	"net/http"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

const CtxAccountID contextKey = "account_id"
const CtxAccountKind contextKey = "account_kind"

const ctxBillingHold contextKey = "account_billing_hold"

// BillingHoldFromCtx reads the current tenant row, including during impersonation.
func BillingHoldFromCtx(ctx context.Context) bool {
	held, _ := ctx.Value(ctxBillingHold).(bool)
	return held
}

func AccountKindFromCtx(ctx context.Context) string {
	kind, _ := ctx.Value(CtxAccountKind).(string)
	return kind
}

// AccountIDFromCtx returns the account ID from the request context.
func AccountIDFromCtx(ctx context.Context) uuid.UUID {
	id, _ := ctx.Value(CtxAccountID).(uuid.UUID)
	return id
}

// AccountScope loads the account row for the authenticated tenant and
// injects the account_id into the request context. Mounted only on
// /api/account/* which is gated to RoleAccount upstream — so this
// middleware always operates on an account-role user.
//
// Returns 404 if the user has no account row. That is a degenerate
// state today (every account-role user is created with a matching
// account row by AccountService.CreateAccount) but surfacing it as 404
// rather than crashing downstream is the safer behaviour.
func AccountScope(db *sql.DB) func(http.Handler) http.Handler {
	accountRepo := repo.NewAccountRepo(db)

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			userID := UserIDFromCtx(r.Context())
			if userID == uuid.Nil {
				http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
				return
			}
			if RoleFromCtx(r.Context()) != models.RoleAccount {
				// Should be unreachable thanks to the upstream
				// RequireRole gate; if a future routing change re-broadens
				// the gate this fail-closed line keeps the invariant
				// from being silently violated.
				http.Error(w, `{"error":"forbidden"}`, http.StatusForbidden)
				return
			}
			account, err := accountRepo.FindByUserID(r.Context(), userID)
			if err != nil || account == nil {
				http.Error(w, `{"error":"no account found for this user"}`, http.StatusNotFound)
				return
			}
			ctx := context.WithValue(r.Context(), CtxAccountID, account.ID)
			ctx = context.WithValue(ctx, CtxAccountKind, string(account.Kind))
			ctx = context.WithValue(ctx, ctxBillingHold, account.BillingHold)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}
