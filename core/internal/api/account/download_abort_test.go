package account_test

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"
)

// brokenDownloads sends part of each download and then fails, or fails
// before the first byte.
type brokenDownloads struct {
	agentv1.UnimplementedMailServiceServer
	agentv1.UnimplementedFileServiceServer
	agentv1.UnimplementedLogServiceServer
	atOnce    bool
	remaining time.Duration
}

func (s *brokenDownloads) fail(ctx context.Context, send func([]byte) error) error {
	if deadline, ok := ctx.Deadline(); ok {
		s.remaining = time.Until(deadline)
	}
	if !s.atOnce {
		if err := send(bytes.Repeat([]byte("x"), 64<<10)); err != nil {
			return err
		}
	}
	return status.Error(codes.Internal, "disk error")
}

func (s *brokenDownloads) ExportMailbox(_ *agentv1.ExportMailboxRequest, stream agentv1.MailService_ExportMailboxServer) error {
	return s.fail(stream.Context(), func(b []byte) error { return stream.Send(&agentv1.MailboxArchiveChunk{Data: b}) })
}

func (s *brokenDownloads) Read(_ *agentv1.FileReadRequest, stream agentv1.FileService_ReadServer) error {
	return s.fail(stream.Context(), func(b []byte) error { return stream.Send(&agentv1.FileChunk{Data: b}) })
}

func (s *brokenDownloads) ReadLog(_ *agentv1.ReadLogRequest, stream agentv1.LogService_ReadLogServer) error {
	return s.fail(stream.Context(), func(b []byte) error { return stream.Send(&agentv1.LogChunk{Data: b}) })
}

func (s *brokenDownloads) Write(stream agentv1.FileService_WriteServer) error {
	if deadline, ok := stream.Context().Deadline(); ok {
		s.remaining = time.Until(deadline)
	}
	return stream.SendAndClose(&agentv1.FileWriteResponse{Success: true})
}

func TestBrokenDownloadIsNotReportedAsComplete(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	stub := &brokenDownloads{}
	dialer := startAgentStub(t, func(srv *grpc.Server) {
		agentv1.RegisterMailServiceServer(srv, stub)
		agentv1.RegisterFileServiceServer(srv, stub)
		agentv1.RegisterLogServiceServer(srv, stub)
	})
	_, db, userID, accountID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck
	placeAccountOnAgentNode(t, db, accountID)
	email, _ := createAccountMailboxRow(t, db, accountID, "alice")
	srv := httptest.NewServer(accountRouterWithDatabaseDialer(t, db, dialer))
	defer srv.Close()

	call := func(t *testing.T, method, path string) (int, string, error) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, srv.URL+path, nil)
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer "+accountToken(t, userID))
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close() //nolint:errcheck
		body, err := io.ReadAll(resp.Body)
		return resp.StatusCode, string(body), err
	}

	for name, path := range map[string]string{
		"mailbox":    "/email-accounts/" + email.ID.String() + "/export",
		"file":       "/agent-files/read?path=backup.zip",
		"access log": "/domains/" + email.DomainID.String() + "/logs/access/download",
	} {
		t.Run(name, func(t *testing.T) {
			stub.atOnce = false
			code, body, err := call(t, http.MethodGet, path)
			require.Equal(t, http.StatusOK, code)
			require.Error(t, err, "the client must see that the download broke off")
			require.NotContains(t, body, "agent_call_failed", "the error must not end up in the file")
			require.Greater(t, stub.remaining, 30*time.Minute, "a large download needs its time")

			stub.atOnce = true
			code, body, err = call(t, http.MethodGet, path)
			require.NoError(t, err)
			require.Equal(t, http.StatusBadGateway, code)
			require.Contains(t, body, "agent_call_failed")
		})
	}

	t.Run("upload", func(t *testing.T) {
		code, _, err := call(t, http.MethodPost, "/agent-files/write?path=backup.zip")
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, code)
		require.Greater(t, stub.remaining, 30*time.Minute, "a large upload needs its time")
	})
}
