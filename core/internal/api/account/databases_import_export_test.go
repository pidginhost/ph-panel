package account_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"log/slog"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"
	"github.com/pidginhost/ph-panel/core/internal/api/account"
	"github.com/pidginhost/ph-panel/core/internal/config"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
	"github.com/pidginhost/ph-panel/pkg/agentclient"
)

func TestExportDatabaseDumpStreamsAgentSQL(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}

	stub := &databaseDumpStub{
		exportResp: &agentv1.ExportDatabaseResponse{
			Filename:    "app_db.sql",
			ContentType: "application/sql",
			Data:        []byte("-- dump\nCREATE TABLE users (id int);\n"),
			Engine:      "mariadb",
		},
	}
	dialer := startDatabaseAgentStub(t, stub)
	_, db, userID, accountID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck
	router := accountRouterWithDatabaseDialer(t, db, dialer)
	placeAccountOnAgentNode(t, db, accountID)
	dbRow := createAccountDatabaseRow(t, db, accountID, "app_db")

	req := httptest.NewRequest(http.MethodGet, "/databases/"+dbRow.ID.String()+"/export", nil)
	req.Header.Set("Authorization", "Bearer "+accountToken(t, userID))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "application/sql") {
		t.Fatalf("expected SQL content type, got %q", ct)
	}
	if cd := rec.Header().Get("Content-Disposition"); !strings.Contains(cd, "app_db.sql") {
		t.Fatalf("expected SQL attachment filename, got %q", cd)
	}
	if body := rec.Body.String(); body != "-- dump\nCREATE TABLE users (id int);\n" {
		t.Fatalf("unexpected dump body: %q", body)
	}
	if stub.exportReq == nil {
		t.Fatal("agent export RPC was not called")
	}
	if stub.exportReq.TenantId != accountID.String() || stub.exportReq.Database != dbRow.Name {
		t.Fatalf("unexpected export request: %+v", stub.exportReq)
	}
}

func TestImportDatabaseDumpForwardsMultipartPayload(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}

	stub := &databaseDumpStub{
		importResp: &agentv1.ImportDatabaseResponse{Success: true, Message: "database import completed", BytesImported: 21},
	}
	dialer := startDatabaseAgentStub(t, stub)
	_, db, userID, accountID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck
	router := accountRouterWithDatabaseDialer(t, db, dialer)
	placeAccountOnAgentNode(t, db, accountID)
	dbRow := createAccountDatabaseRow(t, db, accountID, "app_db")

	body := &bytes.Buffer{}
	writer := multipart.NewWriter(body)
	file, err := writer.CreateFormFile("file", "dump.sql")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = file.Write([]byte("CREATE TABLE t(id int);"))
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodPost, "/databases/"+dbRow.ID.String()+"/import", body)
	req.Header.Set("Authorization", "Bearer "+accountToken(t, userID))
	req.Header.Set("Content-Type", writer.FormDataContentType())
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if stub.importReq == nil {
		t.Fatal("agent import RPC was not called")
	}
	if stub.importReq.TenantId != accountID.String() || stub.importReq.Database != dbRow.Name {
		t.Fatalf("unexpected import request: %+v", stub.importReq)
	}
	if string(stub.importReq.Data) != "CREATE TABLE t(id int);" {
		t.Fatalf("unexpected import payload: %q", string(stub.importReq.Data))
	}
	var out struct {
		Data struct {
			Success       bool   `json:"success"`
			Message       string `json:"message"`
			BytesImported int64  `json:"bytes_imported"`
		} `json:"data"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if !out.Data.Success || out.Data.BytesImported != 21 {
		t.Fatalf("unexpected response: %+v", out.Data)
	}
}

func TestImportDatabaseDumpRejectsEmptyPayloadBeforeAgentCall(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}

	stub := &databaseDumpStub{}
	dialer := startDatabaseAgentStub(t, stub)
	_, db, userID, accountID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck
	router := accountRouterWithDatabaseDialer(t, db, dialer)
	placeAccountOnAgentNode(t, db, accountID)
	dbRow := createAccountDatabaseRow(t, db, accountID, "app_db")

	req := httptest.NewRequest(http.MethodPost, "/databases/"+dbRow.ID.String()+"/import", strings.NewReader(" \n\t"))
	req.Header.Set("Authorization", "Bearer "+accountToken(t, userID))
	req.Header.Set("Content-Type", "application/sql")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d: %s", rec.Code, rec.Body.String())
	}
	if stub.importReq != nil {
		t.Fatalf("agent import RPC should not have been called: %+v", stub.importReq)
	}
}

type databaseDumpStub struct {
	agentv1.UnimplementedDatabaseServiceServer
	exportReq  *agentv1.ExportDatabaseRequest
	exportResp *agentv1.ExportDatabaseResponse
	importReq  *agentv1.ImportDatabaseRequest
	importResp *agentv1.ImportDatabaseResponse
}

func (s *databaseDumpStub) ExportDatabase(_ context.Context, req *agentv1.ExportDatabaseRequest) (*agentv1.ExportDatabaseResponse, error) {
	s.exportReq = req
	if s.exportResp != nil {
		return s.exportResp, nil
	}
	return &agentv1.ExportDatabaseResponse{Filename: req.Database + ".sql", ContentType: "application/sql", Data: []byte("-- dump\n")}, nil
}

func (s *databaseDumpStub) ImportDatabase(_ context.Context, req *agentv1.ImportDatabaseRequest) (*agentv1.ImportDatabaseResponse, error) {
	s.importReq = req
	if s.importResp != nil {
		return s.importResp, nil
	}
	return &agentv1.ImportDatabaseResponse{Success: true, Message: "database import completed", BytesImported: int64(len(req.Data))}, nil
}

func startDatabaseAgentStub(t *testing.T, stub agentv1.DatabaseServiceServer) func(uuid.UUID, string) (*agentclient.Client, error) {
	t.Helper()
	lis := bufconn.Listen(1 << 16)
	srv := grpc.NewServer()
	agentv1.RegisterDatabaseServiceServer(srv, stub)
	go func() {
		_ = srv.Serve(lis)
	}()
	t.Cleanup(func() {
		srv.Stop()
		_ = lis.Close()
	})
	return func(uuid.UUID, string) (*agentclient.Client, error) {
		conn, err := grpc.NewClient(
			"passthrough:///database-agent",
			grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
				return lis.DialContext(ctx)
			}),
			grpc.WithTransportCredentials(insecure.NewCredentials()),
		)
		if err != nil {
			return nil, err
		}
		return agentclient.NewClientFromConn(conn), nil
	}
}

func accountRouterWithDatabaseDialer(t *testing.T, db *sql.DB, dialer func(uuid.UUID, string) (*agentclient.Client, error)) *chi.Mux {
	t.Helper()
	userRepo := repo.NewUserRepo(db)
	pusher := service.NewApplyChangePusher(db, slog.New(slog.NewTextHandler(io.Discard, nil)), nil)
	pusher.WithDialer(dialer)

	router := chi.NewRouter()
	router.Use(mw.Authenticator([]string{testSecret}, userRepo, nil))
	router.Use(mw.RequireRole(models.RoleOwner, models.RoleReseller, models.RoleAccount))
	router.Use(mw.AccountScope(db))
	handler := account.NewHandler(db, config.Load(), service.NewAuditLogger(db), service.NewEventDispatcher(), pusher)
	handler.Routes(router)
	return router
}

func placeAccountOnAgentNode(t *testing.T, db *sql.DB, accountID uuid.UUID) {
	t.Helper()
	node := &models.Node{
		Name:         "db-agent-" + uuid.NewString()[:8],
		Hostname:     "db-agent.test",
		IPAddress:    "127.0.0.1",
		Mode:         models.NodeModeAllInOne,
		Status:       models.NodeStatusActive,
		MaxAccounts:  25,
		AgentURL:     "bufnet",
		AgentToken:   "test-agent-token",
		MysqlEnabled: true,
	}
	if err := repo.NewNodeRepo(db).Create(t.Context(), node); err != nil {
		t.Fatalf("create node: %v", err)
	}
	acctRepo := repo.NewAccountRepo(db)
	acct, err := acctRepo.FindByID(t.Context(), accountID)
	if err != nil {
		t.Fatalf("find account: %v", err)
	}
	acct.NodeID = &node.ID
	if err := acctRepo.Update(t.Context(), acct); err != nil {
		t.Fatalf("place account: %v", err)
	}
}

// createAccountDatabaseRow stores a database row named after stem. Names are
// unique across accounts, so each call adds a random suffix.
func createAccountDatabaseRow(t *testing.T, db *sql.DB, accountID uuid.UUID, stem string) *models.Database {
	t.Helper()
	name := stem + "_" + uniqueSuffix()
	row := &models.Database{
		AccountID: accountID,
		Name:      name,
		Engine:    "mariadb",
		Username:  name + "_u",
	}
	if err := repo.NewDatabaseRepo(db).Create(t.Context(), row); err != nil {
		t.Fatalf("create database row: %v", err)
	}
	return row
}
