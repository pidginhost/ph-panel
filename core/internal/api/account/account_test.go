package account_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/lib/pq"

	"github.com/pidginhost/ph-panel/core/internal/api/account"
	"github.com/pidginhost/ph-panel/core/internal/auth"
	"github.com/pidginhost/ph-panel/core/internal/config"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

const testSecret = "test-secret"

func setupAccountRouter(t *testing.T) (*chi.Mux, *sql.DB, uuid.UUID, uuid.UUID) {
	t.Helper()
	return setupAccountRouterWithEvents(t, service.NewEventDispatcher())
}

// setupAccountRouterWithEvents is setupAccountRouter with a caller-owned
// event dispatcher, so a test can observe which agent events a request
// emits.
func setupAccountRouterWithEvents(t *testing.T, events *service.EventDispatcher) (*chi.Mux, *sql.DB, uuid.UUID, uuid.UUID) {
	t.Helper()

	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		dbURL = "postgres://phpanel:phpanel@localhost:5432/phpanel?sslmode=disable"
	}
	db, err := sql.Open("postgres", dbURL)
	if err != nil {
		t.Skipf("skipping: %v", err)
	}
	if err := db.Ping(); err != nil {
		t.Skipf("skipping: %v", err)
	}

	// Create owner + account user via service
	userRepo := repo.NewUserRepo(db)
	suffix := uuid.New().String()[:8]

	owner, _ := userRepo.FindByUsername(t.Context(), "test-acc-owner")
	if owner == nil {
		hash, _ := auth.HashPassword("testpass")
		owner = &models.User{
			Email: "acc-owner@test.local", Username: "test-acc-owner",
			PasswordHash: hash, Role: models.RoleOwner,
			DisplayName: "Owner", Status: models.StatusActive,
		}
		userRepo.Create(t.Context(), owner) //nolint:errcheck
	}

	// The account service places new accounts on an eligible node, so a
	// fresh node + recent health row must exist or CreateAccount fails
	// with ErrNoEligibleNode.
	seedEligibleNode(t, db)

	// Create account via service
	svc := service.NewAccountService(db, nil, nil)
	acct, user, err := svc.CreateAccount(t.Context(), service.CreateAccountInput{
		Username:   "acct-" + suffix,
		Email:      "acct-" + suffix + "@test.local",
		Password:   "testpass",
		ResellerID: owner.ID,
		MainDomain: suffix + ".example.test",
	})
	if err != nil {
		t.Fatalf("create test account: %v", err)
	}

	cfg := config.Load()
	r := chi.NewRouter()
	r.Use(mw.Authenticator([]string{testSecret}, userRepo, nil))
	r.Use(mw.RequireRole(models.RoleOwner, models.RoleReseller, models.RoleAccount))
	r.Use(mw.AccountScope(db))
	audit := service.NewAuditLogger(db)
	handler := account.NewHandler(db, cfg, audit, events, nil)
	handler.Routes(r)

	return r, db, user.ID, acct.ID
}

func seedEligibleNode(t *testing.T, db *sql.DB) {
	t.Helper()
	n := &models.Node{
		Name:        "acct-test-node-" + uuid.New().String()[:8],
		Hostname:    "acct-test-host",
		IPAddress:   "10.0.0.50",
		Mode:        models.NodeModeAllInOne,
		Status:      models.NodeStatusActive,
		MaxAccounts: 1000,
		AgentURL:    "https://127.0.0.1:0",
		AgentToken:  "test",
	}
	if err := repo.NewNodeRepo(db).Create(t.Context(), n); err != nil {
		t.Fatalf("seed node: %v", err)
	}
	// A fresh node_health row is required for placement eligibility.
	if err := repo.NewNodeHealthRepo(db).Upsert(t.Context(), &models.NodeHealth{NodeID: n.ID}); err != nil {
		t.Fatalf("seed node_health: %v", err)
	}
}

func accountToken(t *testing.T, userID uuid.UUID) string {
	t.Helper()
	token, _ := auth.GenerateAccessToken(testSecret, 15*time.Minute, userID, "x@x.com", "x", "account", 0)
	return token
}

func TestAccountEndpoints(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}

	router, db, userID, _ := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck
	token := accountToken(t, userID)

	t.Run("get profile", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/profile", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("get usage", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/usage", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	var databaseID string

	t.Run("create database with generated password", func(t *testing.T) {
		suffix := uuid.New().String()[:8]
		prefix := accountDatabasePrefix(t, router, token)
		body := `{"name":"` + prefix + `db_` + suffix + `","engine":"mariadb","username":"` + prefix + `user_` + suffix + `"}`
		req := httptest.NewRequest("POST", "/databases", bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 201 {
			t.Fatalf("expected 201, got %d: %s", rec.Code, rec.Body.String())
		}
		var resp struct {
			Data struct {
				Database struct {
					ID string `json:"id"`
				} `json:"database"`
				Password string `json:"password"`
			} `json:"data"`
		}
		json.NewDecoder(rec.Body).Decode(&resp) //nolint:errcheck
		databaseID = resp.Data.Database.ID
		if databaseID == "" {
			t.Fatalf("expected database id in response")
		}
		if len(resp.Data.Password) != 24 {
			t.Fatalf("expected generated 24-hex password, got %q", resp.Data.Password)
		}
	})

	t.Run("rotate database password with generated password", func(t *testing.T) {
		req := httptest.NewRequest("PATCH", "/databases/"+databaseID+"/password", bytes.NewBufferString(`{}`))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		var resp struct {
			Data struct {
				Database struct {
					ID string `json:"id"`
				} `json:"database"`
				Password string `json:"password"`
			} `json:"data"`
		}
		json.NewDecoder(rec.Body).Decode(&resp) //nolint:errcheck
		if resp.Data.Database.ID != databaseID {
			t.Fatalf("expected database id %s, got %s", databaseID, resp.Data.Database.ID)
		}
		if len(resp.Data.Password) != 24 {
			t.Fatalf("expected generated 24-hex password, got %q", resp.Data.Password)
		}
	})

	t.Run("rotate database password rejects invalid id", func(t *testing.T) {
		req := httptest.NewRequest("PATCH", "/databases/not-a-uuid/password", bytes.NewBufferString(`{}`))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 400 {
			t.Fatalf("expected 400, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	var domainID string
	var domainName string
	var emailID string
	var redirectID string
	var dirIndexRuleID string

	t.Run("add domain", func(t *testing.T) {
		suffix := uuid.New().String()[:8]
		body, _ := json.Marshal(map[string]string{
			"name": suffix + ".example.com",
			"type": "addon",
		})
		req := httptest.NewRequest("POST", "/domains", bytes.NewBuffer(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 201 {
			t.Fatalf("expected 201, got %d: %s", rec.Code, rec.Body.String())
		}

		var resp struct {
			Data struct {
				ID           string `json:"id"`
				Name         string `json:"name"`
				DocumentRoot string `json:"document_root"`
			} `json:"data"`
		}
		json.NewDecoder(rec.Body).Decode(&resp) //nolint:errcheck
		domainID = resp.Data.ID
		domainName = resp.Data.Name
		if resp.Data.DocumentRoot != "public_html" {
			t.Fatalf("document_root = %q, want public_html", resp.Data.DocumentRoot)
		}
	})

	t.Run("add domain rejects invalid type", func(t *testing.T) {
		suffix := uuid.New().String()[:8]
		body, _ := json.Marshal(map[string]string{
			"name": suffix + ".badtype.example.com",
			"type": "main",
		})
		req := httptest.NewRequest("POST", "/domains", bytes.NewBuffer(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 422 {
			t.Fatalf("expected 422, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("add domain rejects unsafe document root", func(t *testing.T) {
		suffix := uuid.New().String()[:8]
		body, _ := json.Marshal(map[string]string{
			"name":          suffix + ".escape.example.com",
			"type":          "addon",
			"document_root": "../escape",
		})
		req := httptest.NewRequest("POST", "/domains", bytes.NewBuffer(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 422 {
			t.Fatalf("expected 422, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("list domains", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/domains", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d", rec.Code)
		}
	})

	t.Run("add subdomain with absolute docroot", func(t *testing.T) {
		// Subdomains legitimately use absolute docroots (the real flow passes
		// /home/<tenant>/<subdomain>). An absolute path inside the tenant's
		// own home must be accepted; it is stored home-relative.
		var homeDir string
		if err := db.QueryRowContext(t.Context(), `SELECT home_dir FROM accounts WHERE user_id=$1`, userID).Scan(&homeDir); err != nil {
			t.Fatalf("load account home: %v", err)
		}
		body := `{"prefix":"blog","document_root":"` + homeDir + `/blog"}`
		req := httptest.NewRequest("POST", "/domains/"+domainID+"/subdomains", bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 201 {
			t.Fatalf("expected 201, got %d: %s", rec.Code, rec.Body.String())
		}
		var resp struct {
			Data struct {
				DocumentRoot string `json:"document_root"`
			} `json:"data"`
		}
		json.NewDecoder(rec.Body).Decode(&resp) //nolint:errcheck
		if resp.Data.DocumentRoot != "blog" {
			t.Fatalf("document_root = %q, want home-relative blog", resp.Data.DocumentRoot)
		}
	})

	t.Run("add subdomain rejects shell metachar in docroot", func(t *testing.T) {
		// Shell-unsafe characters in the docroot must be rejected (defence in
		// depth against cron command injection).
		body := `{"prefix":"evil","document_root":"/home/x/blog;curl evil"}`
		req := httptest.NewRequest("POST", "/domains/"+domainID+"/subdomains", bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 400 {
			t.Fatalf("expected 400 for metachar docroot, got %d: %s", rec.Code, rec.Body.String())
		}
		if !bytes.Contains(rec.Body.Bytes(), []byte("invalid_document_root")) {
			t.Fatalf("expected invalid_document_root error, got: %s", rec.Body.String())
		}
	})

	t.Run("create email account", func(t *testing.T) {
		body := `{"local_part":"info","password":"emailpass","quota_mb":500}`
		req := httptest.NewRequest("POST", "/domains/"+domainID+"/email-accounts", bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 201 {
			t.Fatalf("expected 201, got %d: %s", rec.Code, rec.Body.String())
		}
		var resp struct {
			Data struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		json.NewDecoder(rec.Body).Decode(&resp) //nolint:errcheck
		emailID = resp.Data.ID
		if emailID == "" {
			t.Fatalf("expected email id in response")
		}
	})

	t.Run("reset email account password", func(t *testing.T) {
		body := `{"password":"new-emailpass"}`
		req := httptest.NewRequest("PATCH", "/email-accounts/"+emailID+"/password", bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		var storedHash string
		if err := db.QueryRowContext(t.Context(), `SELECT password_hash FROM email_accounts WHERE id=$1`, emailID).Scan(&storedHash); err != nil {
			t.Fatalf("read updated email hash: %v", err)
		}
		if !auth.CheckPassword(storedHash, "new-emailpass") {
			t.Fatalf("stored hash does not match reset password")
		}
	})

	t.Run("reset email account password rejects invalid id", func(t *testing.T) {
		req := httptest.NewRequest("PATCH", "/email-accounts/not-a-uuid/password", bytes.NewBufferString(`{"password":"new-emailpass"}`))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 400 {
			t.Fatalf("expected 400, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("reset email account password requires password", func(t *testing.T) {
		req := httptest.NewRequest("PATCH", "/email-accounts/"+emailID+"/password", bytes.NewBufferString(`{"password":""}`))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 422 {
			t.Fatalf("expected 422, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("update email autoresponder", func(t *testing.T) {
		body := `{"enabled":true,"subject":"Out of office","body":"I am away."}`
		req := httptest.NewRequest("PATCH", "/email-accounts/"+emailID+"/autoresponder", bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		var resp struct {
			Data struct {
				AutoresponderEnabled bool   `json:"autoresponder_enabled"`
				AutoresponderSubject string `json:"autoresponder_subject"`
				AutoresponderBody    string `json:"autoresponder_body"`
			} `json:"data"`
		}
		json.NewDecoder(rec.Body).Decode(&resp) //nolint:errcheck
		if !resp.Data.AutoresponderEnabled || resp.Data.AutoresponderSubject != "Out of office" || resp.Data.AutoresponderBody != "I am away." {
			t.Fatalf("unexpected autoresponder response: %+v", resp.Data)
		}
	})

	t.Run("update email autoresponder requires body when enabled", func(t *testing.T) {
		req := httptest.NewRequest("PATCH", "/email-accounts/"+emailID+"/autoresponder", bytes.NewBufferString(`{"enabled":true,"subject":"Out"}`))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 422 {
			t.Fatalf("expected 422, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("disabling the autoresponder keeps its text", func(t *testing.T) {
		req := httptest.NewRequest("PATCH", "/email-accounts/"+emailID+"/autoresponder",
			bytes.NewBufferString(`{"enabled":false,"subject":"Away","body":"Back Monday"}`))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		var enabled bool
		var subject, body string
		if err := db.QueryRow(`SELECT autoresponder_enabled, autoresponder_subject, autoresponder_body
			FROM email_accounts WHERE id = $1`, emailID).Scan(&enabled, &subject, &body); err != nil {
			t.Fatalf("read stored autoresponder: %v", err)
		}
		if enabled || subject != "Away" || body != "Back Monday" {
			t.Fatalf("stored enabled=%v subject=%q body=%q, want disabled with the text kept", enabled, subject, body)
		}
	})

	t.Run("update email filters", func(t *testing.T) {
		body := `{"filters":[{"name":"Invoices","enabled":true,"field":"subject","operator":"contains","value":"Invoice","action":"fileinto","destination":"Invoices"}]}`
		req := httptest.NewRequest("PUT", "/email-accounts/"+emailID+"/filters", bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		var resp struct {
			Data struct {
				Filters []struct {
					ID          string `json:"id"`
					Name        string `json:"name"`
					Enabled     bool   `json:"enabled"`
					Field       string `json:"field"`
					Operator    string `json:"operator"`
					Value       string `json:"value"`
					Action      string `json:"action"`
					Destination string `json:"destination"`
				} `json:"filters"`
			} `json:"data"`
		}
		json.NewDecoder(rec.Body).Decode(&resp) //nolint:errcheck
		if len(resp.Data.Filters) != 1 || resp.Data.Filters[0].ID == "" || resp.Data.Filters[0].Action != "fileinto" || resp.Data.Filters[0].Destination != "Invoices" {
			t.Fatalf("unexpected filters response: %+v", resp.Data.Filters)
		}
	})

	t.Run("update email filters rejects invalid redirect", func(t *testing.T) {
		body := `{"filters":[{"name":"Bad","enabled":true,"field":"from","operator":"is","value":"bad@example.com","action":"redirect","destination":"not-an-address"}]}`
		req := httptest.NewRequest("PUT", "/email-accounts/"+emailID+"/filters", bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 422 {
			t.Fatalf("expected 422, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("update email filters requires filters payload", func(t *testing.T) {
		for _, body := range []string{`{}`, `{"filters":null}`} {
			req := httptest.NewRequest("PUT", "/email-accounts/"+emailID+"/filters", bytes.NewBufferString(body))
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)

			if rec.Code != 400 {
				t.Fatalf("expected 400 for %s, got %d: %s", body, rec.Code, rec.Body.String())
			}
		}
	})

	t.Run("create email forwarder", func(t *testing.T) {
		body := `{"source":"sales","destination":"forward@other.com"}`
		req := httptest.NewRequest("POST", "/domains/"+domainID+"/email-forwarders", bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 201 {
			t.Fatalf("expected 201, got %d: %s", rec.Code, rec.Body.String())
		}
		var resp struct {
			Data struct {
				Source string `json:"source"`
			} `json:"data"`
		}
		json.NewDecoder(rec.Body).Decode(&resp) //nolint:errcheck
		if want := "sales@" + domainName; resp.Data.Source != want {
			t.Fatalf("source = %q, want %q", resp.Data.Source, want)
		}
	})

	t.Run("create catch-all email forwarder", func(t *testing.T) {
		body := `{"catch_all":true,"destination":"catchall@other.com"}`
		req := httptest.NewRequest("POST", "/domains/"+domainID+"/email-forwarders", bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 201 {
			t.Fatalf("expected 201, got %d: %s", rec.Code, rec.Body.String())
		}
		var resp struct {
			Data struct {
				Source string `json:"source"`
			} `json:"data"`
		}
		json.NewDecoder(rec.Body).Decode(&resp) //nolint:errcheck
		if want := "@" + domainName; resp.Data.Source != want {
			t.Fatalf("source = %q, want %q", resp.Data.Source, want)
		}
	})

	t.Run("get domain detail", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/domains/"+domainID, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("update domain document root", func(t *testing.T) {
		req := httptest.NewRequest("PATCH", "/domains/"+domainID+"/document-root", bytes.NewBufferString(`{"document_root":"sites/main"}`))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		var resp struct {
			Data struct {
				DocumentRoot string `json:"document_root"`
			} `json:"data"`
		}
		json.NewDecoder(rec.Body).Decode(&resp) //nolint:errcheck
		if resp.Data.DocumentRoot != "sites/main" {
			t.Fatalf("document_root = %q, want sites/main", resp.Data.DocumentRoot)
		}
	})

	t.Run("update domain document root rejects traversal", func(t *testing.T) {
		req := httptest.NewRequest("PATCH", "/domains/"+domainID+"/document-root", bytes.NewBufferString(`{"document_root":"../escape"}`))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 422 {
			t.Fatalf("expected 422, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("add parked domain aliases selected document root", func(t *testing.T) {
		suffix := uuid.New().String()[:8]
		body, _ := json.Marshal(map[string]string{
			"name":                   "parked-" + suffix + ".test",
			"type":                   "parked",
			"alias_target_domain_id": domainID,
		})
		req := httptest.NewRequest("POST", "/domains", bytes.NewBuffer(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 201 {
			t.Fatalf("expected 201, got %d: %s", rec.Code, rec.Body.String())
		}
		var resp struct {
			Data struct {
				Type         string `json:"type"`
				DocumentRoot string `json:"document_root"`
			} `json:"data"`
		}
		json.NewDecoder(rec.Body).Decode(&resp) //nolint:errcheck
		if resp.Data.Type != models.DomainTypeParked {
			t.Fatalf("type = %q, want parked", resp.Data.Type)
		}
		if resp.Data.DocumentRoot != "sites/main" {
			t.Fatalf("document_root = %q, want sites/main", resp.Data.DocumentRoot)
		}
	})

	t.Run("add parked domain rejects missing alias target", func(t *testing.T) {
		suffix := uuid.New().String()[:8]
		body, _ := json.Marshal(map[string]string{
			"name":                   "missing-parked-" + suffix + ".test",
			"type":                   "parked",
			"alias_target_domain_id": uuid.NewString(),
		})
		req := httptest.NewRequest("POST", "/domains", bytes.NewBuffer(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 422 {
			t.Fatalf("expected 422, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("set domain mail routing remote", func(t *testing.T) {
		req := httptest.NewRequest("PATCH", "/domains/"+domainID+"/mail-routing", bytes.NewBufferString(`{"mail_routing":"remote"}`))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		var resp struct {
			Data struct {
				MailRouting string `json:"mail_routing"`
			} `json:"data"`
		}
		json.NewDecoder(rec.Body).Decode(&resp) //nolint:errcheck
		if resp.Data.MailRouting != "remote" {
			t.Fatalf("mail_routing = %q, want remote", resp.Data.MailRouting)
		}
	})

	t.Run("set domain mail routing rejects invalid value", func(t *testing.T) {
		req := httptest.NewRequest("PATCH", "/domains/"+domainID+"/mail-routing", bytes.NewBufferString(`{"mail_routing":"invalid"}`))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 422 {
			t.Fatalf("expected 422, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("create domain redirect", func(t *testing.T) {
		body := `{"source_path":"/old","target_url":"https://example.net/new","status_code":302,"preserve_path":false}`
		req := httptest.NewRequest("POST", "/domains/"+domainID+"/redirects", bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 201 {
			t.Fatalf("expected 201, got %d: %s", rec.Code, rec.Body.String())
		}
		var resp struct {
			Data struct {
				ID         string `json:"id"`
				SourcePath string `json:"source_path"`
				TargetURL  string `json:"target_url"`
				StatusCode int    `json:"status_code"`
			} `json:"data"`
		}
		json.NewDecoder(rec.Body).Decode(&resp) //nolint:errcheck
		redirectID = resp.Data.ID
		if redirectID == "" || resp.Data.SourcePath != "/old" || resp.Data.TargetURL != "https://example.net/new" || resp.Data.StatusCode != 302 {
			t.Fatalf("unexpected redirect response: %+v", resp.Data)
		}
	})

	t.Run("list domain redirects", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/domains/"+domainID+"/redirects", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		var resp struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		json.NewDecoder(rec.Body).Decode(&resp) //nolint:errcheck
		if len(resp.Data) == 0 || resp.Data[0].ID != redirectID {
			t.Fatalf("expected redirect %s in list, got %+v", redirectID, resp.Data)
		}
	})

	t.Run("create domain redirect rejects unsafe target", func(t *testing.T) {
		req := httptest.NewRequest("POST", "/domains/"+domainID+"/redirects", bytes.NewBufferString(`{"source_path":"/bad","target_url":"javascript:alert(1)"}`))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 422 {
			t.Fatalf("expected 422, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("delete domain redirect", func(t *testing.T) {
		req := httptest.NewRequest("DELETE", "/redirects/"+redirectID, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	var ipRuleID string
	t.Run("set hotlink protection", func(t *testing.T) {
		body := `{"enabled":true,"allowed_hosts":["cdn.example.com"],"protected_extensions":["jpg","PNG"],"allow_empty_referer":true}`
		req := httptest.NewRequest("PUT", "/domains/"+domainID+"/hotlink-protection", bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("set hotlink rejects executable extension", func(t *testing.T) {
		body := `{"enabled":true,"protected_extensions":["php"]}`
		req := httptest.NewRequest("PUT", "/domains/"+domainID+"/hotlink-protection", bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 422 {
			t.Fatalf("expected 422, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("get hotlink protection", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/domains/"+domainID+"/hotlink-protection", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		var resp struct {
			Data struct {
				Enabled             bool     `json:"enabled"`
				ProtectedExtensions []string `json:"protected_extensions"`
			} `json:"data"`
		}
		json.NewDecoder(rec.Body).Decode(&resp) //nolint:errcheck
		if !resp.Data.Enabled || len(resp.Data.ProtectedExtensions) != 2 {
			t.Fatalf("unexpected hotlink response: %+v", resp.Data)
		}
	})

	t.Run("create ip rule", func(t *testing.T) {
		body := `{"cidr":"203.0.113.7","action":"deny"}`
		req := httptest.NewRequest("POST", "/domains/"+domainID+"/ip-rules", bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 201 {
			t.Fatalf("expected 201, got %d: %s", rec.Code, rec.Body.String())
		}
		var resp struct {
			Data struct {
				ID     string `json:"id"`
				CIDR   string `json:"cidr"`
				Action string `json:"action"`
			} `json:"data"`
		}
		json.NewDecoder(rec.Body).Decode(&resp) //nolint:errcheck
		ipRuleID = resp.Data.ID
		if ipRuleID == "" || resp.Data.CIDR != "203.0.113.7" || resp.Data.Action != "deny" {
			t.Fatalf("unexpected ip rule response: %+v", resp.Data)
		}
	})

	t.Run("create ip rule rejects bad cidr", func(t *testing.T) {
		req := httptest.NewRequest("POST", "/domains/"+domainID+"/ip-rules", bytes.NewBufferString(`{"cidr":"not-an-ip","action":"deny"}`))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 422 {
			t.Fatalf("expected 422, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("create ip rule rejects duplicate", func(t *testing.T) {
		req := httptest.NewRequest("POST", "/domains/"+domainID+"/ip-rules", bytes.NewBufferString(`{"cidr":"203.0.113.7","action":"deny"}`))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 409 {
			t.Fatalf("expected 409, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("list ip rules", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/domains/"+domainID+"/ip-rules", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		var resp struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		json.NewDecoder(rec.Body).Decode(&resp) //nolint:errcheck
		if len(resp.Data) == 0 || resp.Data[0].ID != ipRuleID {
			t.Fatalf("expected ip rule %s in list, got %+v", ipRuleID, resp.Data)
		}
	})

	t.Run("delete ip rule", func(t *testing.T) {
		req := httptest.NewRequest("DELETE", "/ip-rules/"+ipRuleID, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("set directory index mode", func(t *testing.T) {
		req := httptest.NewRequest("PUT", "/domains/"+domainID+"/directory-index", bytes.NewBufferString(`{"mode":"enabled"}`))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		getReq := httptest.NewRequest("GET", "/domains/"+domainID+"/directory-index", nil)
		getReq.Header.Set("Authorization", "Bearer "+token)
		getRec := httptest.NewRecorder()
		router.ServeHTTP(getRec, getReq)
		var resp struct {
			Data struct {
				Mode string `json:"mode"`
			} `json:"data"`
		}
		json.NewDecoder(getRec.Body).Decode(&resp) //nolint:errcheck
		if resp.Data.Mode != "enabled" {
			t.Fatalf("expected directory index mode enabled, got %q", resp.Data.Mode)
		}
	})

	t.Run("set directory index rejects bad mode", func(t *testing.T) {
		req := httptest.NewRequest("PUT", "/domains/"+domainID+"/directory-index", bytes.NewBufferString(`{"mode":"on"}`))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 422 {
			t.Fatalf("expected 422, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("create directory index rule", func(t *testing.T) {
		req := httptest.NewRequest("POST", "/domains/"+domainID+"/directory-index-rules", bytes.NewBufferString(`{"path":"downloads/","mode":"enabled"}`))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 201 {
			t.Fatalf("expected 201, got %d: %s", rec.Code, rec.Body.String())
		}
		var resp struct {
			Data struct {
				ID   string `json:"id"`
				Path string `json:"path"`
				Mode string `json:"mode"`
			} `json:"data"`
		}
		json.NewDecoder(rec.Body).Decode(&resp) //nolint:errcheck
		dirIndexRuleID = resp.Data.ID
		if dirIndexRuleID == "" || resp.Data.Path != "/downloads" || resp.Data.Mode != "enabled" {
			t.Fatalf("unexpected directory index rule response: %+v", resp.Data)
		}
	})

	t.Run("create directory index rule rejects duplicate", func(t *testing.T) {
		req := httptest.NewRequest("POST", "/domains/"+domainID+"/directory-index-rules", bytes.NewBufferString(`{"path":"/downloads","mode":"disabled"}`))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 409 {
			t.Fatalf("expected 409, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("list directory index rules", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/domains/"+domainID+"/directory-index-rules", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		var resp struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		json.NewDecoder(rec.Body).Decode(&resp) //nolint:errcheck
		if len(resp.Data) == 0 || resp.Data[0].ID != dirIndexRuleID {
			t.Fatalf("expected directory index rule %s in list, got %+v", dirIndexRuleID, resp.Data)
		}
	})

	t.Run("protected directory rejects overlapping directory index rule", func(t *testing.T) {
		body := `{"path":"/downloads","realm":"Members","users":[{"username":"alice","password":"testpass"}]}`
		req := httptest.NewRequest("POST", "/domains/"+domainID+"/protected-directories", bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 409 {
			t.Fatalf("expected 409, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("delete directory index rule", func(t *testing.T) {
		req := httptest.NewRequest("DELETE", "/directory-index-rules/"+dirIndexRuleID, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("directory index rule rejects protected directory overlap", func(t *testing.T) {
		body := `{"path":"/private","realm":"Members","users":[{"username":"bob","password":"testpass"}]}`
		req := httptest.NewRequest("POST", "/domains/"+domainID+"/protected-directories", bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 201 {
			t.Fatalf("expected 201, got %d: %s", rec.Code, rec.Body.String())
		}

		req = httptest.NewRequest("POST", "/domains/"+domainID+"/directory-index-rules", bytes.NewBufferString(`{"path":"/private/files","mode":"enabled"}`))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec = httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 409 {
			t.Fatalf("expected 409, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("list git repositories empty", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/git/repositories", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		var payload struct {
			Data []models.GitRepository `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if payload.Data == nil || len(payload.Data) != 0 {
			t.Fatalf("expected empty (non-null) array, got %#v", payload.Data)
		}
	})

	t.Run("domain analytics without agent returns 503", func(t *testing.T) {
		// withLogClient fails closed when no agent dialer is wired.
		req := httptest.NewRequest("GET", "/domains/"+domainID+"/analytics", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 503 {
			t.Fatalf("expected 503, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("create git repository without agent returns 503", func(t *testing.T) {
		// setupAccountRouter wires a nil applyPusher, so the agent-driven
		// create path must fail closed rather than panic.
		body := `{"name":"site","repo_path":"repositories/site","clone_url":"https://example.com/r.git"}`
		req := httptest.NewRequest("POST", "/git/repositories", bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 503 {
			t.Fatalf("expected 503, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("toggle ssl off then on", func(t *testing.T) {
		// AddDomain defaults SSL on; flip off, expect 200 and ssl_enabled=false.
		req := httptest.NewRequest("PATCH", "/domains/"+domainID+"/ssl", bytes.NewBufferString(`{"enabled":false}`))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		var resp struct {
			Data struct {
				SSLEnabled bool `json:"ssl_enabled"`
			} `json:"data"`
		}
		json.NewDecoder(rec.Body).Decode(&resp) //nolint:errcheck
		if resp.Data.SSLEnabled {
			t.Fatalf("expected ssl_enabled=false, got true")
		}

		// Flip back on.
		req = httptest.NewRequest("PATCH", "/domains/"+domainID+"/ssl", bytes.NewBufferString(`{"enabled":true}`))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec = httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}

		// Idempotent: flipping to the current value returns 200 without error.
		req = httptest.NewRequest("PATCH", "/domains/"+domainID+"/ssl", bytes.NewBufferString(`{"enabled":true}`))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec = httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}

		// Missing body is 400.
		req = httptest.NewRequest("PATCH", "/domains/"+domainID+"/ssl", bytes.NewBufferString(`{}`))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec = httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 400 {
			t.Fatalf("expected 400 on missing enabled, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("list apps", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/apps", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("set preferences", func(t *testing.T) {
		body := `{"theme":"dark","view_mode":"grid"}`
		req := httptest.NewRequest("PUT", "/preferences/file-manager", bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("get preferences", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/preferences/file-manager", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("get runtime returns default", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/runtime", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		var resp struct {
			Data struct {
				Name    string              `json:"name"`
				Version string              `json:"version"`
				Choices map[string][]string `json:"choices"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if resp.Data.Name != "php" || resp.Data.Version != "8.5" {
			t.Errorf("default runtime = %q/%q, want php/8.5 (migration default)",
				resp.Data.Name, resp.Data.Version)
		}
		wantPHP := []string{"8.3", "8.4", "8.5"}
		if got := resp.Data.Choices["php"]; !slices.Equal(got, wantPHP) {
			t.Errorf("php choices = %v, want %v", got, wantPHP)
		}
		wantPython := []string{"3.12", "3.13", "3.14"}
		if got := resp.Data.Choices["python"]; !slices.Equal(got, wantPython) {
			t.Errorf("python choices = %v, want %v", got, wantPython)
		}
	})

	t.Run("update runtime to php/8.5", func(t *testing.T) {
		body := `{"name":"php","version":"8.5"}`
		req := httptest.NewRequest("PUT", "/runtime", bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		var resp struct {
			Data struct {
				Name    string `json:"name"`
				Version string `json:"version"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if resp.Data.Name != "php" || resp.Data.Version != "8.5" {
			t.Errorf("updated runtime = %q/%q, want php/8.5", resp.Data.Name, resp.Data.Version)
		}
	})

	t.Run("update runtime to python/3.12", func(t *testing.T) {
		body := `{"name":"python","version":"3.12"}`
		req := httptest.NewRequest("PUT", "/runtime", bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("update runtime rejects unknown name", func(t *testing.T) {
		body := `{"name":"ruby","version":"3.3"}`
		req := httptest.NewRequest("PUT", "/runtime", bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 422 {
			t.Errorf("unknown runtime name must 422, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("update runtime rejects bad version for known name", func(t *testing.T) {
		body := `{"name":"php","version":"7.4"}`
		req := httptest.NewRequest("PUT", "/runtime", bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 422 {
			t.Errorf("php/7.4 not in allowlist; expected 422, got %d", rec.Code)
		}
	})
}

func TestDatabaseUserEndpoints(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}

	router, db, userID, _ := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck
	token := accountToken(t, userID)

	var databaseID string
	t.Run("create database for grant target", func(t *testing.T) {
		suffix := uuid.New().String()[:8]
		prefix := accountDatabasePrefix(t, router, token)
		body := `{"name":"` + prefix + `grant_` + suffix + `","engine":"mariadb","username":"` + prefix + `owner_` + suffix + `"}`
		req := httptest.NewRequest("POST", "/databases", bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 201 {
			t.Fatalf("expected 201, got %d: %s", rec.Code, rec.Body.String())
		}
		var resp struct {
			Data struct {
				Database struct {
					ID string `json:"id"`
				} `json:"database"`
			} `json:"data"`
		}
		json.NewDecoder(rec.Body).Decode(&resp) //nolint:errcheck
		databaseID = resp.Data.Database.ID
		if databaseID == "" {
			t.Fatalf("expected database id in response")
		}
	})

	var userIDCreated string
	t.Run("create database user with generated password", func(t *testing.T) {
		suffix := uuid.New().String()[:8]
		prefix := accountDatabasePrefix(t, router, token)
		body := `{"engine":"mariadb","username":"` + prefix + `grant_user_` + suffix + `"}`
		req := httptest.NewRequest("POST", "/database-users", bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 201 {
			t.Fatalf("expected 201, got %d: %s", rec.Code, rec.Body.String())
		}
		var resp struct {
			Data struct {
				User struct {
					ID       string `json:"id"`
					Engine   string `json:"engine"`
					Username string `json:"username"`
				} `json:"user"`
				Password string `json:"password"`
			} `json:"data"`
		}
		json.NewDecoder(rec.Body).Decode(&resp) //nolint:errcheck
		userIDCreated = resp.Data.User.ID
		if userIDCreated == "" {
			t.Fatalf("expected database user id in response")
		}
		if resp.Data.User.Engine != "mariadb" {
			t.Fatalf("expected mariadb engine, got %q", resp.Data.User.Engine)
		}
		if len(resp.Data.Password) != 24 {
			t.Fatalf("expected generated 24-hex password, got %q", resp.Data.Password)
		}
	})

	t.Run("update database user grants", func(t *testing.T) {
		body := `{"grants":[{"database_id":"` + databaseID + `","privileges":["update","select","select"]}]}`
		req := httptest.NewRequest("PUT", "/database-users/"+userIDCreated+"/grants", bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		var resp struct {
			Data struct {
				ID     string `json:"id"`
				Grants []struct {
					DatabaseID string   `json:"database_id"`
					Privileges []string `json:"privileges"`
				} `json:"grants"`
			} `json:"data"`
		}
		json.NewDecoder(rec.Body).Decode(&resp) //nolint:errcheck
		if resp.Data.ID != userIDCreated {
			t.Fatalf("expected user id %s, got %s", userIDCreated, resp.Data.ID)
		}
		if len(resp.Data.Grants) != 1 {
			t.Fatalf("expected one grant, got %+v", resp.Data.Grants)
		}
		got := resp.Data.Grants[0].Privileges
		if len(got) != 2 || got[0] != "SELECT" || got[1] != "UPDATE" {
			t.Fatalf("expected normalized privileges [SELECT UPDATE], got %+v", got)
		}
	})

	t.Run("list database users includes grants", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/database-users", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		var resp struct {
			Data []struct {
				ID     string `json:"id"`
				Grants []struct {
					DatabaseID string `json:"database_id"`
				} `json:"grants"`
			} `json:"data"`
		}
		json.NewDecoder(rec.Body).Decode(&resp) //nolint:errcheck
		found := false
		for _, user := range resp.Data {
			if user.ID == userIDCreated && len(user.Grants) == 1 && user.Grants[0].DatabaseID == databaseID {
				found = true
			}
		}
		if !found {
			t.Fatalf("created database user/grant not found in list: %+v", resp.Data)
		}
	})

	t.Run("rotate database user password with generated password", func(t *testing.T) {
		req := httptest.NewRequest("PATCH", "/database-users/"+userIDCreated+"/password", bytes.NewBufferString(`{}`))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		var resp struct {
			Data struct {
				User struct {
					ID string `json:"id"`
				} `json:"user"`
				Password string `json:"password"`
			} `json:"data"`
		}
		json.NewDecoder(rec.Body).Decode(&resp) //nolint:errcheck
		if resp.Data.User.ID != userIDCreated {
			t.Fatalf("expected user id %s, got %s", userIDCreated, resp.Data.User.ID)
		}
		if len(resp.Data.Password) != 24 {
			t.Fatalf("expected generated 24-hex password, got %q", resp.Data.Password)
		}
	})

	t.Run("delete database user", func(t *testing.T) {
		req := httptest.NewRequest("DELETE", "/database-users/"+userIDCreated, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 204 {
			t.Fatalf("expected 204, got %d: %s", rec.Code, rec.Body.String())
		}
	})
}

// A node that reports its installed runtimes is offered only those, and a
// switch to a version it cannot launch is refused before it reaches the agent.
func TestRuntimeChoicesFollowNodeCapabilities(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, userID, accountID := setupAccountRouter(t)
	token := accountToken(t, userID)

	var nodeID uuid.UUID
	if err := db.QueryRow(`SELECT node_id FROM accounts WHERE id = $1`, accountID).Scan(&nodeID); err != nil {
		t.Fatalf("load account node: %v", err)
	}
	var previous pq.StringArray
	if err := db.QueryRow(`SELECT capabilities FROM node_health WHERE node_id = $1`, nodeID).Scan(&previous); err != nil {
		t.Fatalf("load node capabilities: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Exec(`UPDATE node_health SET capabilities = $2 WHERE node_id = $1`, nodeID, previous)
	})
	if _, err := db.Exec(`UPDATE node_health SET capabilities = $2 WHERE node_id = $1`,
		nodeID, pq.StringArray{"runtime-php-8_5", "runtime-static-1", "waf"}); err != nil {
		t.Fatalf("set node capabilities: %v", err)
	}

	req := httptest.NewRequest("GET", "/runtime", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Data struct {
			Choices map[string][]string `json:"choices"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got := resp.Data.Choices["php"]; !slices.Equal(got, []string{"8.5"}) {
		t.Errorf("php choices = %v, want [8.5]", got)
	}
	if _, ok := resp.Data.Choices["python"]; ok {
		t.Errorf("python is offered although the node reports none: %v", resp.Data.Choices)
	}

	for _, tc := range []struct {
		body string
		want int
	}{
		{`{"name":"php","version":"8.4"}`, 422},
		{`{"name":"python","version":"3.12"}`, 422},
		{`{"name":"php","version":"8.5"}`, 200},
	} {
		req := httptest.NewRequest("PUT", "/runtime", bytes.NewBufferString(tc.body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Errorf("PUT /runtime %s = %d, want %d: %s", tc.body, rec.Code, tc.want, rec.Body.String())
		}
		if tc.want == 422 && !strings.Contains(rec.Body.String(), "runtime_not_available_on_node") {
			t.Errorf("PUT /runtime %s error = %s, want runtime_not_available_on_node", tc.body, rec.Body.String())
		}
	}
}
