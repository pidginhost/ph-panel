package admin

import (
	"context"
	"net/http/httptest"
	"net/netip"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

func TestNamesAtOldNode(t *testing.T) {
	lookup := func(ctx context.Context, name string) ([]netip.Addr, error) {
		switch name {
		case "old.test":
			return []netip.Addr{netip.MustParseAddr("::ffff:192.0.2.1")}, nil
		case "alias.test":
			return []netip.Addr{netip.MustParseAddr("2001:db8::1")}, nil
		case "slow.test":
			return nil, context.DeadlineExceeded
		}
		return []netip.Addr{netip.MustParseAddr("192.0.2.2")}, nil
	}
	result := namesAtOldNode(t.Context(), lookup, []string{"old.test", "new.test", "alias.test", "slow.test"}, "192.0.2.1", "2001:db8::1")
	require.Equal(t, []string{"old.test", "alias.test"}, result.Names)
	require.Equal(t, []string{"slow.test"}, result.Unresolved)
}

func TestMoveKindRefusal(t *testing.T) {
	w := httptest.NewRecorder()
	respondMoveRefusal(w, httptest.NewRequest("POST", "/", nil), uuid.New(), nil, models.ErrNodeKindMismatch)
	require.Equal(t, 409, w.Code)
	require.JSONEq(t, `{"error":"node_kind_mismatch"}`, w.Body.String())
}
