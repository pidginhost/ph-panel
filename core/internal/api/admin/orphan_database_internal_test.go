package admin

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"
)

type orphanOwnerLookupFunc func(context.Context, string, string) ([]uuid.UUID, error)

func (f orphanOwnerLookupFunc) Owners(ctx context.Context, kind, id string) ([]uuid.UUID, error) {
	return f(ctx, kind, id)
}

type orphanResourceReaderFunc func(context.Context, uuid.UUID, string, string, string) (*agentv1.GetResourceResponse, error)

func (f orphanResourceReaderFunc) GetResource(ctx context.Context, node uuid.UUID, tenant, kind, id string) (*agentv1.GetResourceResponse, error) {
	return f(ctx, node, tenant, kind, id)
}

func TestDatabaseOrphanOwnersProtectsLogin(t *testing.T) {
	node, account := uuid.New(), uuid.New()
	lookup := orphanOwnerLookupFunc(func(_ context.Context, kind, id string) ([]uuid.UUID, error) {
		assert.Equal(t, "database_user", kind)
		assert.Equal(t, "mysql:shared_login", id)
		return []uuid.UUID{account}, nil
	})
	reader := orphanResourceReaderFunc(func(_ context.Context, got uuid.UUID, tenant, kind, id string) (*agentv1.GetResourceResponse, error) {
		assert.Equal(t, node, got)
		assert.Equal(t, account.String(), tenant)
		assert.Equal(t, "database", kind)
		assert.Equal(t, "orphan_db", id)
		return &agentv1.GetResourceResponse{Resource: &agentv1.GetResourceResponse_Database{Database: &agentv1.Database{
			Name: id, Engine: "mysql", Username: "shared_login",
		}}}, nil
	})
	owners, err := databaseOrphanOwners(t.Context(), node, account.String(), "orphan_db", lookup, reader)
	require.NoError(t, err)
	assert.Equal(t, []uuid.UUID{account}, owners, "deleting the database also drops its owner login")
}

func TestDatabaseOrphanOwnersFailsClosed(t *testing.T) {
	for _, tc := range []struct {
		name string
		db   *agentv1.Database
		err  error
	}{
		{name: "unreachable", err: errors.New("unreachable")},
		{name: "wrong type"},
		{name: "wrong name", db: &agentv1.Database{Name: "other", Engine: "mysql", Username: "login"}},
		{name: "missing engine", db: &agentv1.Database{Name: "orphan_db", Username: "login"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lookup := orphanOwnerLookupFunc(func(context.Context, string, string) ([]uuid.UUID, error) {
				t.Fatal("an invalid agent response must not be used for the ownership check")
				return nil, nil
			})
			reader := orphanResourceReaderFunc(func(context.Context, uuid.UUID, string, string, string) (*agentv1.GetResourceResponse, error) {
				return &agentv1.GetResourceResponse{Resource: &agentv1.GetResourceResponse_Database{Database: tc.db}}, tc.err
			})
			_, err := databaseOrphanOwners(t.Context(), uuid.New(), uuid.NewString(), "orphan_db", lookup, reader)
			require.Error(t, err)
		})
	}
}
