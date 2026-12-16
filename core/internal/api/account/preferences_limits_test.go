package account

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// Requests the handler must refuse before it reaches the database: the
// repo here sits on a closed handle, so a request that got through would
// answer 500 instead.
func TestOwnPreferencesSetRefusesBeforeStoring(t *testing.T) {
	db, err := sql.Open("postgres", "")
	require.NoError(t, err)
	require.NoError(t, db.Close())
	audit := service.NewAuditLogger(db)
	t.Cleanup(audit.Flush)
	h := NewOwnPreferences(repo.NewPreferenceRepo(db), audit)
	router := chi.NewRouter()
	router.Put("/preferences/{app}", h.Set)

	cases := []struct {
		name, app, body string
		code            int
	}{
		{"oversized body", "phpanel", `{"k":"` + strings.Repeat("a", maxPreferenceRequestBytes) + `"}`, http.StatusRequestEntityTooLarge},
		{"oversized padding", "phpanel", `{}` + strings.Repeat(" ", maxPreferenceRequestBytes-1), http.StatusRequestEntityTooLarge},
		{"null body", "phpanel", "null", http.StatusBadRequest},
		{"app name with a space", "php%20panel", `{"k":1}`, http.StatusBadRequest},
		{"app name too long", strings.Repeat("a", 51), `{"k":1}`, http.StatusBadRequest},
		{"empty key", "phpanel", `{"":1}`, http.StatusBadRequest},
		{"invalid UTF-8 key", "phpanel", "{\"a\xff\":1}", http.StatusBadRequest},
		{"unpaired high surrogate in key", "phpanel", `{"a\ud800b":1}`, http.StatusBadRequest},
		{"unpaired low surrogate in key", "phpanel", `{"\uDFFF":1}`, http.StatusBadRequest},
		{"invalid UTF-8 value", "phpanel", "{\"k\":\"\xff\"}", http.StatusBadRequest},
		{"null character in key", "phpanel", `{"a\u0000b":1}`, http.StatusBadRequest},
		{"key too long", "phpanel", `{"` + strings.Repeat("k", 101) + `":1}`, http.StatusBadRequest},
		{"too many keys in one request", "phpanel", manyKeys(repo.MaxPreferencesPerUser + 1), http.StatusBadRequest},
		{"trailing data", "phpanel", `{"k":1} {"k":2}`, http.StatusBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPut, "/preferences/"+tc.app, strings.NewReader(tc.body))
			req = req.WithContext(context.WithValue(req.Context(), mw.CtxUserID, uuid.New()))
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			require.Equal(t, tc.code, rec.Code, rec.Body.String())
		})
	}
}

func manyKeys(n int) string {
	var b strings.Builder
	b.WriteString("{")
	for i := range n {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString(`"k`)
		b.WriteString(strings.Repeat("x", i))
		b.WriteString(`":1`)
	}
	b.WriteString("}")
	return b.String()
}
