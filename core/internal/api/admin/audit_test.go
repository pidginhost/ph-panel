package admin_test

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

func TestAuditLogs_ListAndFilter(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}

	router, db, ownerID := setupTestRouter(t)
	token := ownerToken(t, ownerID)

	// Seed some audit log entries directly via repo
	auditRepo := repo.NewAuditLogRepo(db)
	audit := service.NewAuditLogger(db)
	_ = audit // logger is already wired in the router

	entries := []models.AuditLog{
		{UserID: &ownerID, Role: "owner", Action: models.AuditCreate, ResourceType: "plan", ResourceID: "plan-1", IPAddress: "127.0.0.1"},
		{UserID: &ownerID, Role: "owner", Action: models.AuditUpdate, ResourceType: "plan", ResourceID: "plan-1", IPAddress: "127.0.0.1"},
		{UserID: &ownerID, Role: "owner", Action: models.AuditDelete, ResourceType: "reseller", ResourceID: "res-1", IPAddress: "10.0.0.1"},
		{UserID: &ownerID, Role: "reseller", Action: models.AuditCreate, ResourceType: "account", ResourceID: "acct-1", IPAddress: "10.0.0.2"},
		{UserID: &ownerID, Role: "owner", Action: models.AuditLogin, ResourceType: "session", ResourceID: "sess-1", IPAddress: "192.168.1.1"},
	}
	for i := range entries {
		if err := auditRepo.Create(t.Context(), &entries[i]); err != nil {
			t.Fatalf("seed audit log %d: %v", i, err)
		}
	}

	t.Run("list all audit logs", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/audit-logs", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}

		var resp struct {
			Data []json.RawMessage `json:"data"`
			Meta struct {
				Page    int `json:"page"`
				PerPage int `json:"per_page"`
				Total   int `json:"total"`
			} `json:"meta"`
		}
		json.NewDecoder(rec.Body).Decode(&resp) //nolint:errcheck

		if resp.Meta.Total < 5 {
			t.Errorf("expected at least 5 audit logs, got total=%d", resp.Meta.Total)
		}
		if len(resp.Data) == 0 {
			t.Error("expected data to contain audit log entries")
		}
	})

	t.Run("filter by action", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/audit-logs?action=create", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}

		var resp struct {
			Data []struct {
				Action string `json:"action"`
			} `json:"data"`
		}
		json.NewDecoder(rec.Body).Decode(&resp) //nolint:errcheck

		for _, entry := range resp.Data {
			if entry.Action != "create" {
				t.Errorf("expected action=create, got %s", entry.Action)
			}
		}
	})

	t.Run("filter by resource_type", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/audit-logs?resource_type=plan", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}

		var resp struct {
			Data []struct {
				ResourceType string `json:"resource_type"`
			} `json:"data"`
		}
		json.NewDecoder(rec.Body).Decode(&resp) //nolint:errcheck

		for _, entry := range resp.Data {
			if entry.ResourceType != "plan" {
				t.Errorf("expected resource_type=plan, got %s", entry.ResourceType)
			}
		}
	})

	t.Run("filter by user_id", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/audit-logs?user_id="+ownerID.String(), nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}

		var resp struct {
			Data []struct {
				UserID    string `json:"user_id"`
				UserEmail string `json:"user_email"`
			} `json:"data"`
			Meta struct {
				Total int `json:"total"`
			} `json:"meta"`
		}
		json.NewDecoder(rec.Body).Decode(&resp) //nolint:errcheck

		if resp.Meta.Total < 5 {
			t.Errorf("expected at least 5 logs for owner, got %d", resp.Meta.Total)
		}
		if len(resp.Data) == 0 {
			t.Fatal("expected rows for the owner")
		}
		for _, entry := range resp.Data {
			if entry.UserEmail != "test-admin-owner@test.local" {
				t.Errorf("row by %s: user_email = %q, want the owner's email", entry.UserID, entry.UserEmail)
			}
		}
	})

	t.Run("filter by date range", func(t *testing.T) {
		since := time.Now().Add(-1 * time.Hour).Format(time.RFC3339)
		until := time.Now().Add(1 * time.Hour).Format(time.RFC3339)

		req := httptest.NewRequest("GET", "/audit-logs?since="+since+"&until="+until, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}

		var resp struct {
			Meta struct {
				Total int `json:"total"`
			} `json:"meta"`
		}
		json.NewDecoder(rec.Body).Decode(&resp) //nolint:errcheck

		if resp.Meta.Total < 5 {
			t.Errorf("expected at least 5 recent logs, got %d", resp.Meta.Total)
		}
	})

	t.Run("filter returns empty for future date", func(t *testing.T) {
		futureDate := time.Now().Add(24 * time.Hour).Format(time.RFC3339)
		// QueryEscape: RFC3339 with a "+HH:MM" offset would otherwise have
		// its "+" decoded as a space, so the handler's time.Parse fails and
		// the since filter is silently dropped.
		req := httptest.NewRequest("GET", "/audit-logs?since="+url.QueryEscape(futureDate), nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}

		var resp struct {
			Meta struct {
				Total int `json:"total"`
			} `json:"meta"`
		}
		json.NewDecoder(rec.Body).Decode(&resp) //nolint:errcheck

		if resp.Meta.Total != 0 {
			t.Errorf("expected 0 logs for future date, got %d", resp.Meta.Total)
		}
	})

	t.Run("pagination", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/audit-logs?per_page=2&page=1", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}

		var resp struct {
			Data []json.RawMessage `json:"data"`
			Meta struct {
				Page    int `json:"page"`
				PerPage int `json:"per_page"`
				Total   int `json:"total"`
			} `json:"meta"`
		}
		json.NewDecoder(rec.Body).Decode(&resp) //nolint:errcheck

		if len(resp.Data) > 2 {
			t.Errorf("expected at most 2 items, got %d", len(resp.Data))
		}
		if resp.Meta.Page != 1 {
			t.Errorf("expected page=1, got %d", resp.Meta.Page)
		}
		if resp.Meta.PerPage != 2 {
			t.Errorf("expected per_page=2, got %d", resp.Meta.PerPage)
		}
	})

	t.Run("combined filters", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/audit-logs?action=create&resource_type=plan", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}

		var resp struct {
			Data []struct {
				Action       string `json:"action"`
				ResourceType string `json:"resource_type"`
			} `json:"data"`
		}
		json.NewDecoder(rec.Body).Decode(&resp) //nolint:errcheck

		for _, entry := range resp.Data {
			if entry.Action != "create" || entry.ResourceType != "plan" {
				t.Errorf("expected action=create+resource_type=plan, got %s/%s", entry.Action, entry.ResourceType)
			}
		}
	})

	t.Run("audit log entry shape", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/audit-logs?per_page=1", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}

		var resp struct {
			Data []struct {
				ID           string `json:"id"`
				UserID       string `json:"user_id"`
				Role         string `json:"role"`
				Action       string `json:"action"`
				ResourceType string `json:"resource_type"`
				ResourceID   string `json:"resource_id"`
				IPAddress    string `json:"ip_address"`
				CreatedAt    string `json:"created_at"`
			} `json:"data"`
		}
		json.NewDecoder(rec.Body).Decode(&resp) //nolint:errcheck

		if len(resp.Data) == 0 {
			t.Fatal("expected at least 1 entry")
		}

		entry := resp.Data[0]
		if entry.ID == "" {
			t.Error("id should not be empty")
		}
		if entry.Action == "" {
			t.Error("action should not be empty")
		}
		if entry.ResourceType == "" {
			t.Error("resource_type should not be empty")
		}
		if entry.CreatedAt == "" {
			t.Error("created_at should not be empty")
		}
	})

	t.Run("unauthenticated request", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/audit-logs", nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 401 {
			t.Fatalf("expected 401, got %d", rec.Code)
		}
	})
}

func TestAuditLogs_WrittenByHandlers(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}

	router, db, ownerID, _, audit := setupTestRouterFull(t)
	token := ownerToken(t, ownerID)

	auditRepo := repo.NewAuditLogRepo(db)

	// Get baseline count. Filter must match the post-create query exactly
	// (resource_type=plan AND action=create); comparing against an
	// all-actions baseline lets sibling plan update/delete logs make the
	// baseline exceed the after-count.
	_, baseTotal, err := auditRepo.List(t.Context(), repo.AuditFilter{ResourceType: "plan", Action: "create"}, 1, 0)
	if err != nil {
		t.Fatalf("baseline count: %v", err)
	}

	// Create a plan via the API — should generate an audit log entry
	body := `{"name":"Audit Test Plan","description":"test","disk_space_mb":512,"max_domains":3}`
	req := httptest.NewRequest("POST", "/plans", bytes.NewBufferString(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != 201 {
		t.Fatalf("expected 201, got %d: %s", rec.Code, rec.Body.String())
	}

	var createResp struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	json.NewDecoder(rec.Body).Decode(&createResp) //nolint:errcheck
	planID := createResp.Data.ID

	// Audit logging is async; Flush blocks until the write landed.
	audit.Flush()

	// Verify audit log was created for the plan creation
	_, newTotal, err := auditRepo.List(t.Context(), repo.AuditFilter{ResourceType: "plan", Action: "create"}, 100, 0)
	if err != nil {
		t.Fatalf("count after create: %v", err)
	}

	if newTotal <= baseTotal {
		t.Errorf("expected audit log count to increase after plan create: before=%d, after=%d", baseTotal, newTotal)
	}

	// Delete the plan
	req = httptest.NewRequest("DELETE", "/plans/"+planID, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != 200 {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	audit.Flush()

	// Verify audit log was created for the plan deletion
	_, deleteTotal, err := auditRepo.List(t.Context(), repo.AuditFilter{ResourceType: "plan", Action: "delete"}, 100, 0)
	if err != nil {
		t.Fatalf("count after delete: %v", err)
	}

	if deleteTotal < 1 {
		t.Error("expected at least 1 audit log entry for plan delete action")
	}
}
