package audit

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

func openAuditTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL unset")
	}
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Fatalf("open pool: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func TestRecordRoundTrip(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Postgres round trip in short mode")
	}
	pool := openAuditTestPool(t)
	repo := NewRepo(pool)
	ctx := context.Background()
	action := "webmail.login.success"
	resourceID := "user-" + uuid.NewString() + "@example.com"
	t.Cleanup(func() {
		if _, err := pool.Exec(ctx, `DELETE FROM audit_logs WHERE action=$1 AND resource_id=$2`, action, resourceID); err != nil {
			t.Logf("cleanup audit row: %v", err)
		}
	})

	if err := repo.Record(ctx, Event{
		Role:         "webmail",
		Action:       action,
		ResourceType: "session",
		ResourceID:   resourceID,
		IPAddress:    "127.0.0.1",
		Details:      map[string]any{"email": resourceID, "ua": "Mozilla"},
	}); err != nil {
		t.Fatalf("record: %v", err)
	}

	var (
		id           uuid.UUID
		userIDIsNull bool
		role         string
		resourceType string
		ipAddress    string
		raw          json.RawMessage
		createdAt    time.Time
	)
	if err := pool.QueryRow(ctx, `
		SELECT id, user_id IS NULL, role, resource_type, ip_address, details, created_at
		FROM audit_logs
		WHERE action=$1 AND resource_id=$2
		ORDER BY created_at DESC
		LIMIT 1`, action, resourceID).Scan(&id, &userIDIsNull, &role, &resourceType, &ipAddress, &raw, &createdAt); err != nil {
		t.Fatalf("query: %v", err)
	}
	if id == uuid.Nil {
		t.Fatal("database did not generate audit id")
	}
	if !userIDIsNull {
		t.Fatal("user_id should stay NULL when Event.UserID is nil")
	}
	if role != "webmail" || resourceType != "session" || ipAddress != "127.0.0.1" {
		t.Fatalf("unexpected row values: role=%q resource_type=%q ip=%q", role, resourceType, ipAddress)
	}
	if createdAt.IsZero() {
		t.Fatal("database did not generate created_at")
	}
	got := map[string]any{}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got["email"] != resourceID || got["ua"] != "Mozilla" {
		t.Fatalf("unexpected details: %v", got)
	}
}

func TestRecordRejectsEmptyAction(t *testing.T) {
	err := NewRepo(nil).Record(t.Context(), Event{Action: " \t "})
	if err == nil {
		t.Fatal("expected error for empty action")
	}
	if !strings.Contains(err.Error(), "audit: empty action") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestRecordRejectsNilPool(t *testing.T) {
	err := NewRepo(nil).Record(t.Context(), Event{Action: "webmail.login.success"})
	if err == nil {
		t.Fatal("expected error for nil pool")
	}
	if !strings.Contains(err.Error(), "audit: nil pool") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestPrepareEventDefaults(t *testing.T) {
	e, raw, err := prepareEvent(Event{
		Action:  " webmail.logout ",
		Details: map[string]any{"email": "user@example.com"},
	})
	if err != nil {
		t.Fatalf("prepareEvent: %v", err)
	}
	if e.Action != "webmail.logout" {
		t.Fatalf("Action = %q", e.Action)
	}
	if e.Role != "webmail" || e.ResourceType != "webmail" {
		t.Fatalf("defaults wrong: %+v", e)
	}
	got := map[string]any{}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got["email"] != "user@example.com" {
		t.Fatalf("unexpected details: %v", got)
	}
}

func TestMarshalDetails(t *testing.T) {
	cases := []struct {
		name    string
		in      map[string]any
		wantNil bool
		wantKey string
		wantVal string
	}{
		{name: "nil map", in: nil, wantNil: true},
		{name: "empty map", in: map[string]any{}, wantNil: false},
		{name: "string value", in: map[string]any{"ua": "Mozilla"}, wantNil: false, wantKey: "ua", wantVal: "Mozilla"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := marshalDetails(tc.in)
			if err != nil {
				t.Fatalf("marshalDetails: %v", err)
			}
			if tc.wantNil {
				if raw != nil {
					t.Fatalf("expected nil bytes, got %q", raw)
				}
				return
			}
			if raw == nil {
				t.Fatalf("expected JSON bytes, got nil")
			}
			got := map[string]any{}
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if tc.wantKey != "" && got[tc.wantKey] != tc.wantVal {
				t.Fatalf("details[%q] = %v, want %q", tc.wantKey, got[tc.wantKey], tc.wantVal)
			}
		})
	}
}

func TestMarshalDetailsRejectsUnsupportedValue(t *testing.T) {
	_, err := marshalDetails(map[string]any{"bad": make(chan int)})
	if err == nil {
		t.Fatal("expected error marshalling unsupported value")
	}
	if !strings.Contains(err.Error(), "audit: marshal details") {
		t.Fatalf("error should wrap json marshal failure: %v", err)
	}
}

func TestMarshalDetailsRejectsPasswordKeys(t *testing.T) {
	_, err := marshalDetails(map[string]any{
		"email": "user@example.com",
		"nested": []any{
			map[string]any{"imap_password": "secret"},
		},
	})
	if err == nil {
		t.Fatal("expected password detail rejection")
	}
	if !strings.Contains(err.Error(), "audit: sensitive detail key") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestMarshalDetailsRejectsPasswordKeysInTypedNestedMap(t *testing.T) {
	_, err := marshalDetails(map[string]any{
		"server": map[string]string{
			"host":          "imap.example.com",
			"imap_password": "secret",
		},
	})
	if err == nil {
		t.Fatal("expected password detail rejection")
	}
	if !strings.Contains(err.Error(), "audit: sensitive detail key") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestMarshalDetailsRejectsPasswordJSONTags(t *testing.T) {
	type loginRequest struct {
		Username string `json:"username"`
		Secret   string `json:"password"`
	}

	cases := []struct {
		name string
		in   map[string]any
	}{
		{
			name: "struct",
			in: map[string]any{
				"request": loginRequest{Username: "user@example.com", Secret: "secret"},
			},
		},
		{
			name: "pointer to struct",
			in: map[string]any{
				"request": &loginRequest{Username: "user@example.com", Secret: "secret"},
			},
		},
		{
			name: "slice of struct",
			in: map[string]any{
				"requests": []loginRequest{
					{Username: "user@example.com", Secret: "secret"},
				},
			},
		},
		{
			name: "map string to struct pointer",
			in: map[string]any{
				"requests": map[string]*loginRequest{
					"primary": {Username: "user@example.com", Secret: "secret"},
				},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := marshalDetails(tc.in)
			if err == nil {
				t.Fatal("expected password detail rejection")
			}
			if !strings.Contains(err.Error(), "audit: sensitive detail key") {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}
