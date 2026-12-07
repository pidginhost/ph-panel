package main

import (
	"context"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	domainsession "github.com/pidginhost/ph-panel/apps/webmail/internal/domain/session"
	wmhttp "github.com/pidginhost/ph-panel/apps/webmail/internal/http"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/http/methods"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/mailclient"
)

func TestRevokedLoginClosesAuthenticatedConnection(t *testing.T) {
	store := &revokedLoginStore{loginSessionStore: newLoginSessionStore()}
	svc := domainsession.NewService(store, routerTestKeyring(), time.Hour)
	pool := wmhttp.NewMailclientPool()
	handoff := newMailclientHandoff()
	adapter := newSessionServiceAdapter(svc, pool, handoff, nil, t.Context())
	ctx := methods.ContextWithLoginAttempt(t.Context())
	mc := &mailclient.MailClient{}
	events, unsubscribe := mc.Idle().Subscribe(1)
	defer unsubscribe()
	require.NoError(t, handoff.Put(ctx, mc))
	out, err := adapter.Login(ctx, methods.SessionLoginInput{
		EmailAccountID: uuid.New(), AuthVersion: uuid.New(),
		OwnerEmail: "user@example.test", IMAPPassword: "unused-test-password",
		IP: net.ParseIP("203.0.113.10"),
	})
	require.ErrorIs(t, err, methods.ErrLoginRevoked)
	require.Equal(t, uuid.Nil, out.SessionID)
	_, held := handoff.Take(ctx)
	require.False(t, held)
	require.Empty(t, pool.SessionIDs())
	select {
	case _, open := <-events:
		require.False(t, open, "the rejected login's connection stayed open")
	case <-time.After(time.Second):
		t.Fatal("the rejected login's connection stayed open")
	}
}

type revokedLoginStore struct{ *loginSessionStore }

func (*revokedLoginStore) Create(context.Context, domainsession.CreateInput) (domainsession.Session, error) {
	return domainsession.Session{}, fmt.Errorf("create session: %w", domainsession.ErrNotFound)
}
