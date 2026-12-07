package account_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func TestDomainWAFCapabilityGating(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r, db, userID, acctID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck
	token := accountToken(t, userID)
	nodeID := accountNodeID(t, db, acctID)
	health := repo.NewNodeHealthRepo(db)

	domain := &models.Domain{
		AccountID:    acctID,
		Name:         "wafcap-" + uuid.New().String()[:8] + ".test.local",
		Type:         models.DomainTypeMain,
		DocumentRoot: "public_html",
		Status:       models.DomainStatusActive,
	}
	require.NoError(t, repo.NewDomainRepo(db).Create(t.Context(), domain))
	defer db.Exec("DELETE FROM domains WHERE id=$1", domain.ID) //nolint:errcheck
	base := "/domains/" + domain.ID.String() + "/waf"

	do := func(method, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, base, bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}
	beatAt := func(caps []string, receivedAt time.Time) {
		require.NoError(t, health.Upsert(t.Context(), &models.NodeHealth{
			NodeID:       nodeID,
			ReceivedAt:   receivedAt,
			Capabilities: caps,
		}))
	}
	beat := func(caps []string) {
		beatAt(caps, time.Now().UTC())
	}
	availability := func(t *testing.T, rec *httptest.ResponseRecorder) bool {
		t.Helper()
		var resp struct {
			Available bool `json:"available"`
		}
		decodeData(t, rec.Body.Bytes(), &resp)
		return resp.Available
	}

	t.Run("node without the capability reports unavailable", func(t *testing.T) {
		beat(nil)
		rec := do(http.MethodGet, "")
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.False(t, availability(t, rec), "a node that never reported waf must not look capable")
	})

	t.Run("enabling on an incapable node is refused", func(t *testing.T) {
		beat(nil)
		for _, mode := range []string{"on", "detect"} {
			rec := do(http.MethodPut, `{"waf_mode":"`+mode+`"}`)
			require.Equal(t, http.StatusConflict, rec.Code,
				"mode %q should be refused on a node that cannot serve it: %s", mode, rec.Body.String())
		}
	})

	t.Run("stale capability reports unavailable and cannot enable", func(t *testing.T) {
		beatAt([]string{"waf"}, time.Now().UTC().Add(-time.Hour))
		rec := do(http.MethodGet, "")
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.False(t, availability(t, rec))

		rec = do(http.MethodPut, `{"waf_mode":"on"}`)
		require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	})

	t.Run("node with the capability reports available and accepts enabling", func(t *testing.T) {
		beat([]string{"waf"})
		rec := do(http.MethodGet, "")
		require.True(t, availability(t, rec))

		rec = do(http.MethodPut, `{"waf_mode":"on"}`)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	})

	// A node can lose the capability while a domain still has the WAF on
	// (packages removed, tree wiped). Turning it back off must always work,
	// or the domain is stuck in a state the tenant cannot leave.
	t.Run("disabling is always allowed even when unavailable", func(t *testing.T) {
		beat([]string{"waf"})
		require.Equal(t, http.StatusOK, do(http.MethodPut, `{"waf_mode":"on"}`).Code)

		beat(nil)
		rec := do(http.MethodPut, `{"waf_mode":"off"}`)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	})
}
