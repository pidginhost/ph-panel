package account

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/service"
)

func TestRespondLimitError(t *testing.T) {
	decode := func(t *testing.T, rec *httptest.ResponseRecorder) string {
		t.Helper()
		var body struct {
			Error string `json:"error"`
		}
		require.NoError(t, json.NewDecoder(rec.Body).Decode(&body))
		return body.Error
	}

	t.Run("limit reached", func(t *testing.T) {
		rec := httptest.NewRecorder()
		handled := respondLimitError(rec, &service.LimitError{Resource: "subdomain", Count: 2, Limit: 2})
		require.True(t, handled)
		assert.Equal(t, 403, rec.Code)
		assert.Equal(t, "subdomain limit reached (2/2)", decode(t, rec))
	})

	t.Run("guard failure", func(t *testing.T) {
		rec := httptest.NewRecorder()
		handled := respondLimitError(rec, fmt.Errorf("%w: lock account: %w", service.ErrLimitGuard, errors.New("pq: connection reset")))
		require.True(t, handled)
		assert.Equal(t, 500, rec.Code)
		assert.Equal(t, "limit_check_failed", decode(t, rec), "driver errors must not reach the tenant")
	})

	t.Run("insert error is left to the caller", func(t *testing.T) {
		rec := httptest.NewRecorder()
		assert.False(t, respondLimitError(rec, errors.New("duplicate key")))
		assert.Equal(t, 0, rec.Body.Len(), "nothing may be written for an insert error")
	})
}

// A domain refused for DNS cluster reasons answers 409 with its own code
// and reason, not domain_already_exists.
func TestRespondZoneAdmission(t *testing.T) {
	for name, c := range map[string]struct {
		err    error
		code   string
		detail string
	}{
		"capacity": {fmt.Errorf("add domain: %w", service.ErrDNSClusterCapacity), "dns_cluster_capacity", service.ErrDNSClusterCapacity.Error()},
		"pending deletion": {fmt.Errorf("domain_name_taken: gone.example.com: %w", service.ErrZoneDeletionPending),
			"dns_zone_deletion_pending", service.ErrZoneDeletionPending.Error()},
	} {
		t.Run(name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			require.True(t, respondZoneAdmission(rec, c.err))
			assert.Equal(t, 409, rec.Code)
			var body struct {
				Error  string `json:"error"`
				Detail string `json:"detail"`
			}
			require.NoError(t, json.NewDecoder(rec.Body).Decode(&body))
			assert.Equal(t, c.code, body.Error)
			assert.Equal(t, c.detail, body.Detail)
		})
	}
	assert.False(t, respondZoneAdmission(httptest.NewRecorder(), errors.New("other")))
}
