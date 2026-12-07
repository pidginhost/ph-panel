package metrics

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pkgmetrics "github.com/pidginhost/ph-panel/pkg/metrics"
)

func TestRecordersPublishThroughSharedRegistry(t *testing.T) {
	RecordComposerIndexLag("contact", "node-1", "acct-1", 3.14)
	RecordComposerIndexLastSeq("contact", "node-1", "acct-1", 99)
	RecordTailerCursorLag("test-host", 1.5)
	IncDrop("account_not_found")
	IncSnapshotPull("contact", "ok")

	body := scrape(t)
	for _, want := range []string{
		`webmail_composer_index_lag_seconds{account_id="acct-1",kind="contact",node_id="node-1"} 3.14`,
		`webmail_composer_index_last_seq{account_id="acct-1",kind="contact",node_id="node-1"} 99`,
		`webmail_index_tailer_cursor_lag_seconds{holder="test-host"} 1.5`,
		`webmail_composer_index_drops_total{reason="account_not_found"} 1`,
		`webmail_agent_snapshot_pulls_total{kind="contact",outcome="ok"} 1`,
	} {
		assert.Contains(t, body, want, "metric not exported")
	}
}

func TestNewListener_RejectsEmptyAddr(t *testing.T) {
	_, err := NewListener(DefaultListenerConfig(""))
	require.Error(t, err)
}

func TestListenerRunReturnsListenErrorWithoutCancel(t *testing.T) {
	listener, err := NewListener(DefaultListenerConfig("127.0.0.1:not-a-port"))
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- listener.Run(ctx)
	}()

	select {
	case err := <-done:
		require.Error(t, err)
	case <-time.After(time.Second):
		t.Fatal("Run did not return after ListenAndServe failed")
	}
}

func scrape(t *testing.T) string {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	rec := httptest.NewRecorder()
	pkgmetrics.Handler().ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	out := rec.Body.String()
	if !strings.Contains(out, "webmail_composer_index_lag_seconds") {
		t.Logf("scrape output (first 500): %s", out[:min(len(out), 500)])
	}
	return out
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
