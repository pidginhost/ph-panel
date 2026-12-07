package carddav

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/caldav"
)

func ctxWithAccountAndPassword(t *testing.T, accountID uuid.UUID, mailbox, password string) context.Context {
	t.Helper()
	ctx := caldav.ContextWithAccount(context.Background(), accountID, mailbox)
	ctx = caldav.ContextWithCredential(ctx, []byte(password))
	return ctx
}
