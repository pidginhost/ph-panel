package account_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"
	"github.com/pidginhost/phpanel/core/internal/models"
	"github.com/pidginhost/phpanel/core/internal/repo"
	"github.com/pidginhost/phpanel/pkg/agentclient"
)

func TestExportMailboxStreamsAgentArchive(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}

	stub := &mailboxArchiveStub{exportChunks: [][]byte{[]byte("maildir-"), []byte("archive")}}
	dialer := startAgentStub(t, func(srv *grpc.Server) { agentv1.RegisterMailServiceServer(srv, stub) })
	_, db, userID, accountID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck
	router := accountRouterWithDatabaseDialer(t, db, dialer)
	placeAccountOnAgentNode(t, db, accountID)
	email, address := createAccountMailboxRow(t, db, accountID, "alice")

	req := httptest.NewRequest(http.MethodGet, "/email-accounts/"+email.ID.String()+"/export", nil)
	req.Header.Set("Authorization", "Bearer "+accountToken(t, userID))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "application/gzip") {
		t.Fatalf("expected gzip content type, got %q", ct)
	}
	if cd := rec.Header().Get("Content-Disposition"); !strings.Contains(cd, "alice@") || !strings.Contains(cd, ".maildir.tar.gz") {
		t.Fatalf("expected mailbox archive attachment, got %q", cd)
	}
	if body := rec.Body.String(); body != "maildir-archive" {
		t.Fatalf("unexpected archive body: %q", body)
	}
	if stub.exportAddress != address {
		t.Fatalf("expected export address %q, got %q", address, stub.exportAddress)
	}
}

func TestImportMailboxStreamsMultipartArchive(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}

	stub := &mailboxArchiveStub{}
	dialer := startAgentStub(t, func(srv *grpc.Server) { agentv1.RegisterMailServiceServer(srv, stub) })
	_, db, userID, accountID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck
	router := accountRouterWithDatabaseDialer(t, db, dialer)
	placeAccountOnAgentNode(t, db, accountID)
	email, address := createAccountMailboxRow(t, db, accountID, "alice")

	body := &bytes.Buffer{}
	writer := multipart.NewWriter(body)
	file, err := writer.CreateFormFile("file", "alice.maildir.tar.gz")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = file.Write([]byte("maildir-archive"))
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodPost, "/email-accounts/"+email.ID.String()+"/import", body)
	req.Header.Set("Authorization", "Bearer "+accountToken(t, userID))
	req.Header.Set("Content-Type", writer.FormDataContentType())
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if stub.importAddress != address {
		t.Fatalf("expected import address %q, got %q", address, stub.importAddress)
	}
	if stub.importFilename != "alice.maildir.tar.gz" {
		t.Fatalf("expected import filename, got %q", stub.importFilename)
	}
	if got := stub.importData.String(); got != "maildir-archive" {
		t.Fatalf("unexpected import payload: %q", got)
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
	if !out.Data.Success || out.Data.BytesImported != int64(len("maildir-archive")) {
		t.Fatalf("unexpected response: %+v", out.Data)
	}
}

func TestImportMailboxRejectsEmptyPayloadBeforeAgentCall(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}

	stub := &mailboxArchiveStub{}
	dialer := startAgentStub(t, func(srv *grpc.Server) { agentv1.RegisterMailServiceServer(srv, stub) })
	_, db, userID, accountID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck
	router := accountRouterWithDatabaseDialer(t, db, dialer)
	placeAccountOnAgentNode(t, db, accountID)
	email, _ := createAccountMailboxRow(t, db, accountID, "alice")

	req := httptest.NewRequest(http.MethodPost, "/email-accounts/"+email.ID.String()+"/import", strings.NewReader(""))
	req.Header.Set("Authorization", "Bearer "+accountToken(t, userID))
	req.Header.Set("Content-Type", "application/gzip")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d: %s", rec.Code, rec.Body.String())
	}
	if stub.importCalled {
		t.Fatal("agent import RPC should not have been called")
	}
}

type mailboxArchiveStub struct {
	agentv1.UnimplementedMailServiceServer
	exportAddress  string
	exportChunks   [][]byte
	importCalled   bool
	importAddress  string
	importFilename string
	importData     bytes.Buffer
}

func (s *mailboxArchiveStub) ExportMailbox(req *agentv1.ExportMailboxRequest, stream agentv1.MailService_ExportMailboxServer) error {
	s.exportAddress = req.Address
	chunks := s.exportChunks
	if len(chunks) == 0 {
		chunks = [][]byte{[]byte("maildir-archive")}
	}
	for _, chunk := range chunks {
		if err := stream.Send(&agentv1.MailboxArchiveChunk{Data: chunk}); err != nil {
			return err
		}
	}
	return nil
}

func (s *mailboxArchiveStub) ImportMailbox(stream agentv1.MailService_ImportMailboxServer) error {
	s.importCalled = true
	first, err := stream.Recv()
	if err != nil {
		return err
	}
	meta := first.GetMetadata()
	if meta == nil {
		return fmt.Errorf("first import message must be metadata")
	}
	s.importAddress = meta.Address
	s.importFilename = meta.Filename
	for {
		msg, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return stream.SendAndClose(&agentv1.MailboxImportResponse{
				Success:       true,
				Message:       "mailbox import completed",
				BytesImported: int64(s.importData.Len()),
			})
		}
		if err != nil {
			return err
		}
		if msg.GetMetadata() != nil {
			return fmt.Errorf("metadata must be sent once")
		}
		if data := msg.GetData(); len(data) > 0 {
			s.importData.Write(data)
		}
	}
}

// startAgentStub serves the services register adds over bufconn and returns
// a dialer that reaches them.
func startAgentStub(t *testing.T, register func(*grpc.Server)) func(uuid.UUID, string) (*agentclient.Client, error) {
	t.Helper()
	lis := bufconn.Listen(1 << 16)
	srv := grpc.NewServer()
	register(srv)
	go func() {
		_ = srv.Serve(lis)
	}()
	t.Cleanup(func() {
		srv.Stop()
		_ = lis.Close()
	})
	return func(uuid.UUID, string) (*agentclient.Client, error) {
		conn, err := grpc.NewClient(
			"passthrough:///mailbox-agent",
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

func createAccountMailboxRow(t *testing.T, db *sql.DB, accountID uuid.UUID, localPart string) (*models.EmailAccount, string) {
	t.Helper()
	domains, err := repo.NewDomainRepo(db).ListByAccount(t.Context(), accountID)
	if err != nil {
		t.Fatalf("list account domains: %v", err)
	}
	if len(domains) == 0 {
		t.Fatal("expected setup account to have a main domain")
	}
	email := &models.EmailAccount{
		AccountID:    accountID,
		DomainID:     domains[0].ID,
		LocalPart:    localPart,
		PasswordHash: "hash",
		QuotaMB:      250,
		Status:       models.EmailStatusActive,
	}
	if err := repo.NewEmailAccountRepo(db).Create(t.Context(), email); err != nil {
		t.Fatalf("create email row: %v", err)
	}
	return email, localPart + "@" + domains[0].Name
}
