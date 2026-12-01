package account_test

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"

	"github.com/pidginhost/phpanel/pkg/agentclient"
)

const (
	agentNodeAddress = "10.9.8.7:7443"
	agentInternalErr = "maildir /var/vmail/internal is locked"
	agentSQLErr      = "Error 1064: syntax error near FROM"
)

// unreachableAgentDialer hands out a client whose every call fails the way
// a node that is down does: a gRPC transport error naming the node address.
func unreachableAgentDialer(uuid.UUID, string) (*agentclient.Client, error) {
	conn, err := grpc.NewClient(
		"passthrough:///bufnet",
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) {
			return nil, errors.New("dial tcp " + agentNodeAddress + ": connect: connection refused")
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		return nil, err
	}
	return agentclient.NewClientFromConn(conn), nil
}

type failingMailService struct {
	agentv1.UnimplementedMailServiceServer
}

func (failingMailService) GetMailboxUsage(context.Context, *agentv1.GetMailboxUsageRequest) (*agentv1.MailboxUsageResponse, error) {
	return nil, errors.New(agentInternalErr)
}

type failingLogService struct {
	agentv1.UnimplementedLogServiceServer
}

func (failingLogService) TailLogs(*agentv1.TailLogsRequest, agentv1.LogService_TailLogsServer) error {
	return errors.New(agentInternalErr)
}

type failingDatabaseService struct {
	agentv1.UnimplementedDatabaseServiceServer
}

func (failingDatabaseService) ExecuteSQL(context.Context, *agentv1.ExecuteSQLRequest) (*agentv1.ExecuteSQLResponse, error) {
	return nil, errors.New(agentSQLErr)
}

// failingAgentDialer serves an agent that answers, but refuses the call.
func failingAgentDialer(t *testing.T) func(uuid.UUID, string) (*agentclient.Client, error) {
	t.Helper()
	lis := bufconn.Listen(1 << 16)
	srv := grpc.NewServer()
	agentv1.RegisterMailServiceServer(srv, failingMailService{})
	agentv1.RegisterLogServiceServer(srv, failingLogService{})
	agentv1.RegisterDatabaseServiceServer(srv, failingDatabaseService{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.Serve(lis)
	}()
	t.Cleanup(func() {
		srv.GracefulStop()
		<-done
	})
	return func(uuid.UUID, string) (*agentclient.Client, error) {
		conn, err := grpc.NewClient(
			"passthrough:///bufnet",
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

type agentRoute struct {
	name, method, path, body string
}

func serveAgentRoute(t *testing.T, router http.Handler, token string, route agentRoute) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(route.method, route.path, strings.NewReader(route.body))
	req.Header.Set("Authorization", "Bearer "+token)
	if route.body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

// A node that cannot be reached must not show the tenant the gRPC transport
// error, which names the node address.
func TestAgentRoutes_UnreachableNodeAnswersBareCode(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, userID, accountID := setupAccountRouter(t)
	t.Cleanup(func() { _ = db.Close() })
	token := accountToken(t, userID)
	email, _ := createAccountMailboxRow(t, db, accountID, "agent-"+uuid.NewString()[:8])
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM email_accounts WHERE id=$1`, email.ID) })
	domainID := mainDomainID(t, db, accountID)
	router := accountRouterWithInstallDialer(t, db, unreachableAgentDialer)

	routes := []agentRoute{
		{"mailbox usage", http.MethodGet, "/email-accounts/" + email.ID.String() + "/usage", ""},
		{"domain error log", http.MethodGet, "/domains/" + domainID + "/logs/errors", ""},
		{"database list", http.MethodGet, "/agent-databases/list", ""},
		{"database execute", http.MethodPost, "/agent-databases/execute", `{"database":"d","sql":"SELECT 1"}`},
		{"database tables", http.MethodPost, "/agent-databases/tables", `{"database":"d"}`},
		{"file list", http.MethodGet, "/agent-files/list?path=/", ""},
	}
	for _, route := range routes {
		t.Run(route.name, func(t *testing.T) {
			rec := serveAgentRoute(t, router, token, route)
			require.Equal(t, http.StatusBadGateway, rec.Code, rec.Body.String())
			assert.JSONEq(t, `{"error":"agent_call_failed"}`, rec.Body.String())
		})
	}
}

// The mailbox and log routes are only read by the account panel, so a call
// the agent refuses also answers with the bare code.
func TestAgentRoutes_MailAndLogFailuresAnswerBareCode(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, userID, accountID := setupAccountRouter(t)
	t.Cleanup(func() { _ = db.Close() })
	token := accountToken(t, userID)
	email, _ := createAccountMailboxRow(t, db, accountID, "agent-"+uuid.NewString()[:8])
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM email_accounts WHERE id=$1`, email.ID) })
	domainID := mainDomainID(t, db, accountID)
	router := accountRouterWithInstallDialer(t, db, failingAgentDialer(t))

	routes := []agentRoute{
		{"mailbox usage", http.MethodGet, "/email-accounts/" + email.ID.String() + "/usage", ""},
		{"domain error log", http.MethodGet, "/domains/" + domainID + "/logs/errors", ""},
	}
	for _, route := range routes {
		t.Run(route.name, func(t *testing.T) {
			rec := serveAgentRoute(t, router, token, route)
			require.Equal(t, http.StatusBadGateway, rec.Code, rec.Body.String())
			assert.JSONEq(t, `{"error":"agent_call_failed"}`, rec.Body.String())
		})
	}
}

// db-manager and file-manager show the proxy's error string as is, and it is
// the only way a failure the agent reports reaches their user.
func TestAgentRoutes_ProxyKeepsAgentReportedFailure(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, userID, _ := setupAccountRouter(t)
	t.Cleanup(func() { _ = db.Close() })
	token := accountToken(t, userID)
	router := accountRouterWithInstallDialer(t, db, failingAgentDialer(t))

	rec := serveAgentRoute(t, router, token, agentRoute{
		method: http.MethodPost, path: "/agent-databases/execute", body: `{"database":"d","sql":"SELECT FROM"}`,
	})
	require.Equal(t, http.StatusBadGateway, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), "agent_call_failed")
	assert.Contains(t, rec.Body.String(), agentSQLErr)
}
