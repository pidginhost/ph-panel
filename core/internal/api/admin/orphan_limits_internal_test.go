package admin

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"
	"github.com/pidginhost/phpanel/core/internal/config"
	"github.com/pidginhost/phpanel/core/internal/models"
	"github.com/pidginhost/phpanel/core/internal/repo"
	"github.com/pidginhost/phpanel/core/internal/service"
	"github.com/pidginhost/phpanel/pkg/agentclient"
)

func TestAdoptAgentResourcesEnforcesPlanCountLimits(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openAdminBackupLifecycleDB(t)
	t.Cleanup(func() { db.Close() }) //nolint:errcheck
	nodeID := seedAdminBackupLifecycleNode(t, db)
	owner := seedAdminBackupLifecycleUser(t, db, models.RoleOwner)
	user := seedAdminBackupLifecycleUser(t, db, models.RoleAccount)
	plan := &models.Plan{Name: "adopt-" + uuid.NewString(), MaxDatabases: 1, MaxEmailAccounts: 1, MaxEmailForwarders: 1}
	require.NoError(t, repo.NewPlanRepo(db).Create(t.Context(), plan))
	account := &models.Account{UserID: user.ID, ResellerID: owner.ID, NodeID: &nodeID, PlanID: &plan.ID, Status: models.StatusActive}
	require.NoError(t, repo.NewAccountRepo(db).Create(t.Context(), account))
	t.Cleanup(func() {
		_, err := db.Exec(`DELETE FROM accounts WHERE id=$1`, account.ID)
		require.NoError(t, err)
		_, err = db.Exec(`DELETE FROM plans WHERE id=$1`, plan.ID)
		require.NoError(t, err)
		_, err = db.Exec(`DELETE FROM users WHERE id IN ($1, $2)`, owner.ID, user.ID)
		require.NoError(t, err)
		_, err = db.Exec(`DELETE FROM nodes WHERE id=$1`, nodeID)
		require.NoError(t, err)
	})
	domain := &models.Domain{AccountID: account.ID, Name: "adopt-" + uuid.NewString() + ".test", Type: models.DomainTypeAddon, Status: models.StatusActive}
	require.NoError(t, repo.NewDomainRepo(db).Create(t.Context(), domain))
	h := NewHandler(db, &config.Config{EncryptionKey: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"},
		service.NewAuditLogger(db), service.NewEventDispatcher(), nil, nil)
	var returnedForwarder *agentv1.EmailForwarder
	h.applyPusher.WithDialer(func(uuid.UUID, string) (*agentclient.Client, error) {
		return agentclient.Dial("unused:1", agentclient.DialOptions{
			Insecure: true,
			Extra: []grpc.DialOption{grpc.WithUnaryInterceptor(func(_ context.Context, method string, req, reply any, _ *grpc.ClientConn, _ grpc.UnaryInvoker, _ ...grpc.CallOption) error {
				require.Equal(t, agentv1.ProvisioningService_GetResource_FullMethodName, method, "adoption must never push a create")
				in := req.(*agentv1.GetResourceRequest)
				out := reply.(*agentv1.GetResourceResponse)
				switch in.GetResourceType() {
				case "database":
					out.Resource = &agentv1.GetResourceResponse_Database{Database: &agentv1.Database{Name: in.GetResourceId(), Engine: "mysql"}}
				case "email":
					out.Resource = &agentv1.GetResourceResponse_Email{Email: &agentv1.EmailAccount{PasswordHash: "hash"}}
				case "email_forwarder":
					source, destination, _ := strings.Cut(in.GetResourceId(), ":")
					out.Resource = &agentv1.GetResourceResponse_Forwarder{Forwarder: &agentv1.EmailForwarder{Source: source, Destination: destination}}
					if returnedForwarder != nil {
						out.Resource = &agentv1.GetResourceResponse_Forwarder{Forwarder: returnedForwarder}
					}
				default:
					return fmt.Errorf("unexpected resource type: %s", in.GetResourceType())
				}
				return nil
			})},
		})
	})
	t.Run("forwarder response identity", func(t *testing.T) {
		source := "sales@" + domain.Name
		for _, fwd := range []*agentv1.EmailForwarder{
			{Source: source, Destination: "alice@example.com"},
			{Source: "other@" + domain.Name, Destination: "Alice@example.com"},
		} {
			returnedForwarder = fwd
			out, aerr := h.adoptEmailForwarder(t.Context(), nodeID, account.ID, adoptOrphanRequest{
				TenantID: account.ID.String(), ResourceType: "email_forwarder", ResourceID: source + ":Alice@example.com",
			})
			require.Nil(t, out)
			require.NotNil(t, aerr)
			require.Equal(t, http.StatusBadGateway, aerr.code)
			count, err := h.forwarders.CountByAccount(t.Context(), account.ID)
			require.NoError(t, err)
			require.Zero(t, count, "adoption must not insert a different resource than the one checked for ownership")
		}
	})
	returnedForwarder = nil
	for _, tc := range []struct {
		kind, label string
		adopt       func(context.Context, uuid.UUID, uuid.UUID, adoptOrphanRequest) (*adoptOutcome, *adoptError)
		count       func(context.Context, uuid.UUID) (int, error)
	}{
		{"database", "database", h.adoptDatabase, h.databases.CountByAccount},
		{"email", "email account", h.adoptEmail, h.emails.CountByAccount},
		{"email_forwarder", "email forwarder", h.adoptEmailForwarder, h.forwarders.CountByAccount},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			for i := range 2 {
				name := "adopt_" + uuid.NewString()[:8]
				if tc.kind != "database" {
					name += "@" + domain.Name
				}
				if tc.kind == "email_forwarder" {
					name += ":outside@example.net"
				}
				out, err := tc.adopt(t.Context(), nodeID, account.ID, adoptOrphanRequest{
					TenantID: account.ID.String(), ResourceType: tc.kind, ResourceID: name,
				})
				if i == 0 {
					require.Nil(t, err)
					require.NotNil(t, out)
				} else {
					require.NotNil(t, err)
					require.Nil(t, out)
					require.Equal(t, http.StatusForbidden, err.code)
					require.Equal(t, tc.label+" limit reached (1/1)", err.message)
				}
			}
			count, err := tc.count(t.Context(), account.ID)
			require.NoError(t, err)
			require.Equal(t, 1, count)
		})
	}
}
