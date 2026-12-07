package http

import (
	"context"
	nethttp "net/http"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/session"
)

func withSession(req *nethttp.Request, s session.Session) *nethttp.Request {
	return req.WithContext(context.WithValue(req.Context(), ctxSession, s))
}

func newTestSession() session.Session {
	return session.Session{
		ID:             uuid.New(),
		EmailAccountID: uuid.New(),
		OwnerEmail:     "alice@example.com",
		CSRFToken:      "csrf-token",
		ExpiresAt:      time.Now().Add(time.Hour),
	}
}
