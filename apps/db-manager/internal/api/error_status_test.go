package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/apps/db-manager/internal/adapter"
	"github.com/pidginhost/ph-panel/pkg/appsdk"
)

// Operations the agent backend does not implement (database lifecycle is
// owned by panel core) must surface as 501 Not Implemented, not 500.
func TestWriteAdapterErrorMapsNotImplementedTo501(t *testing.T) {
	rec := httptest.NewRecorder()
	writeAdapterError(rec, adapter.ErrAgentNotImplemented)
	assert.Equal(t, http.StatusNotImplemented, rec.Code)
}

// A wrapped ErrAgentNotImplemented must still map to 501.
func TestWriteAdapterErrorUnwrapsNotImplemented(t *testing.T) {
	rec := httptest.NewRecorder()
	writeAdapterError(rec, fmt.Errorf("create database: %w", adapter.ErrAgentNotImplemented))
	assert.Equal(t, http.StatusNotImplemented, rec.Code)
}

// Any other error stays a 500.
func TestWriteAdapterErrorMapsGenericTo500(t *testing.T) {
	rec := httptest.NewRecorder()
	writeAdapterError(rec, errors.New("connection refused"))
	assert.Equal(t, http.StatusInternalServerError, rec.Code)
}

func TestWriteAdapterErrorMapsResultLimitTo422(t *testing.T) {
	for _, err := range []error{adapter.ErrResultTooLarge, fmt.Errorf("query: %w", adapter.ErrResultTooLarge)} {
		rec := httptest.NewRecorder()
		writeAdapterError(rec, err)
		assert.Equal(t, http.StatusUnprocessableEntity, rec.Code)
		assert.Contains(t, rec.Body.String(), "narrow it with WHERE or LIMIT")
	}
}

func TestHandleCreateDatabaseMapsAgentNotImplementedTo501(t *testing.T) {
	handler, sid := newAdapterErrorTestRouter(t, adapterErrorTestAdapter{
		createErr: fmt.Errorf("create database: %w", adapter.ErrAgentNotImplemented),
	})

	req := httptest.NewRequest(
		http.MethodPost,
		"/api/databases",
		bytes.NewBufferString(`{"name":"example"}`),
	)
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: appsdk.SessionCookieName("db-manager"), Value: sid})
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusNotImplemented, rec.Code)
}

func TestHandleDropDatabaseMapsAgentNotImplementedTo501(t *testing.T) {
	handler, sid := newAdapterErrorTestRouter(t, adapterErrorTestAdapter{
		dropErr: fmt.Errorf("drop database: %w", adapter.ErrAgentNotImplemented),
	})

	req := httptest.NewRequest(http.MethodDelete, "/api/databases/example", nil)
	req.AddCookie(&http.Cookie{Name: appsdk.SessionCookieName("db-manager"), Value: sid})
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusNotImplemented, rec.Code)
}

type adapterErrorTestAdapter struct {
	adapter.DatabaseAdapter
	createErr error
	dropErr   error
}

func (a adapterErrorTestAdapter) CreateDatabase(_ context.Context, _, _, _ string) error {
	return a.createErr
}

func (a adapterErrorTestAdapter) DropDatabase(_ context.Context, _ string) error {
	return a.dropErr
}

func newAdapterErrorTestRouter(t *testing.T, testAdapter adapterErrorTestAdapter) (http.Handler, string) {
	t.Helper()

	agentAdapter, err := adapter.NewAgentAdapter("http://panel.test", "token", "")
	require.NoError(t, err)

	testAdapter.DatabaseAdapter = agentAdapter
	store := appsdk.NewStore[adapter.DatabaseAdapter]()
	t.Cleanup(store.Close)
	sid := store.CreateWithPanelURLAndCSRF(testAdapter, "", "bound-token")

	router := chi.NewRouter()
	router.Group(func(r chi.Router) {
		r.Use(appsdk.CookieSessionMiddleware(store, "db-manager"))
		r.Post("/api/databases", HandleCreateDatabase)
		r.Delete("/api/databases/{db}", HandleDropDatabase)
	})

	return router, sid
}
