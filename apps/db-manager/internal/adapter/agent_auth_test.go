package adapter

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAgentAdapterPreservesUnauthorizedInSQLFallbacks(t *testing.T) {
	for _, operation := range []string{"tables", "table-data"} {
		t.Run(operation, func(t *testing.T) {
			a, err := NewAgentAdapter("http://agent-db.test", "token", "shop")
			require.NoError(t, err)
			queries := 0
			a.httpc = agentAdapterTestClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/account/agent-databases/execute" {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				queries++
				var request struct {
					SQL string `json:"sql"`
				}
				require.NoError(t, json.NewDecoder(r.Body).Decode(&request))
				if strings.HasPrefix(request.SQL, "SELECT *") {
					_, err := io.WriteString(w, `{"data":{"columns":["id"],"rows":[[1]]}}`)
					require.NoError(t, err)
					return
				}
				if strings.Contains(request.SQL, "pg_tables") {
					w.WriteHeader(http.StatusBadGateway)
					return
				}
				w.WriteHeader(http.StatusUnauthorized)
			}))
			if operation == "tables" {
				_, err = a.ListTables(t.Context(), "shop")
				assert.Equal(t, 1, queries, "a rejected token must not trigger another SQL dialect")
			} else {
				_, err = a.GetTableData(t.Context(), "shop", "orders", TableDataOptions{Limit: 10})
				assert.Equal(t, 2, queries, "the token expires between the row and count queries")
			}
			assert.ErrorIs(t, err, ErrPanelUnauthorized)
		})
	}
}

// agentDBAdapterAnswering returns an adapter whose panel answers every
// request with status and a JSON error body.
func agentDBAdapterAnswering(t *testing.T, status int) *AgentAdapter {
	t.Helper()
	a, err := NewAgentAdapter("http://agent-db.test", "token", "")
	require.NoError(t, err)
	a.httpc = agentAdapterTestClient(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"error":"upstream detail"}`)
	}))
	return a
}

// The access token core embeds in the launch token expires long before the
// app session does. Every HTTP path of the adapter must report that
// rejection as ErrPanelUnauthorized, including the paths that otherwise fall
// back or swallow errors.
func TestAgentAdapterReportsPanelUnauthorized(t *testing.T) {
	a := agentDBAdapterAnswering(t, http.StatusUnauthorized)
	ctx := t.Context()

	ops := map[string]func() error{
		"ping":           func() error { return a.Ping(ctx) },
		"list databases": func() error { _, err := a.ListDatabases(ctx); return err },
		"list tables":    func() error { _, err := a.ListTables(ctx, "shop"); return err },
		"list views":     func() error { _, err := a.ListViews(ctx, "shop"); return err },
		"list columns":   func() error { _, err := a.ListColumns(ctx, "shop", "orders"); return err },
		"table data": func() error {
			_, err := a.GetTableData(ctx, "shop", "orders", TableDataOptions{Limit: 10})
			return err
		},
		"slow queries":  func() error { _, err := a.ListSlowQueries(ctx, "shop", 10); return err },
		"execute query": func() error { _, err := a.ExecuteQuery(ctx, "shop", "SELECT 1"); return err },
		"drop table":    func() error { return a.DropTable(ctx, "shop", "orders") },
		"export csv":    func() error { return a.ExportTableCSV(ctx, "shop", "orders", io.Discard) },
	}
	for name, op := range ops {
		t.Run(name, func(t *testing.T) {
			err := op()
			require.Error(t, err)
			assert.ErrorIs(t, err, ErrPanelUnauthorized)
		})
	}
}

func TestAgentAdapterKeepsOtherUpstreamFailuresDistinct(t *testing.T) {
	for _, status := range []int{http.StatusForbidden, http.StatusInternalServerError} {
		a := agentDBAdapterAnswering(t, status)

		_, listErr := a.ListDatabases(t.Context())
		require.Error(t, listErr)
		assert.False(t, errors.Is(listErr, ErrPanelUnauthorized), "status %d", status)

		_, queryErr := a.ExecuteQuery(t.Context(), "shop", "SELECT 1")
		require.Error(t, queryErr)
		assert.False(t, errors.Is(queryErr, ErrPanelUnauthorized), "status %d", status)

		_, tablesErr := a.ListTables(t.Context(), "shop")
		require.Error(t, tablesErr)
		assert.False(t, errors.Is(tablesErr, ErrPanelUnauthorized), "status %d", status)
	}

	// Views stay best-effort for everything except a rejected session.
	views, err := agentDBAdapterAnswering(t, http.StatusInternalServerError).ListViews(t.Context(), "shop")
	require.NoError(t, err)
	assert.Empty(t, views)
}
