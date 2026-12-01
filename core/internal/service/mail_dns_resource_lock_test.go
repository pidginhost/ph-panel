package service

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"
	"github.com/pidginhost/phpanel/core/internal/models"
	"github.com/pidginhost/phpanel/core/internal/repo"
	"github.com/pidginhost/phpanel/pkg/agentclient"
)

// A mailbox create is delivered under the account's resource lock. Mail DNS
// auto-configuration must still publish the domain's DKIM record: it locks
// the account's placement row itself, which must not wait on the lock the
// delivery holds.
func TestEmailCreatePublishesDKIMUnderResourceLock(t *testing.T) {
	db, account, domain := resourceEventFixture(t)
	_, err := db.Exec(`UPDATE nodes SET agent_url='agent:50051' WHERE id=(SELECT node_id FROM accounts WHERE id=$1)`, account)
	require.NoError(t, err)
	zone := &models.DnsZone{DomainID: domain, Status: "active", AdminEmail: "hostmaster.example.com", Serial: 1}
	require.NoError(t, repo.NewDnsZoneRepo(db).Create(t.Context(), zone))
	email := &models.EmailAccount{AccountID: account, DomainID: domain, LocalPart: "alice", PasswordHash: "hash", Status: models.EmailStatusActive}
	require.NoError(t, repo.NewEmailAccountRepo(db).Create(t.Context(), email))

	pusher := NewApplyChangePusher(db, slog.New(slog.DiscardHandler), nil)
	pusher.WithDialer(func(_ uuid.UUID, endpoint string) (*agentclient.Client, error) {
		return agentclient.Dial(endpoint, agentclient.DialOptions{
			Insecure: true,
			Extra: []grpc.DialOption{grpc.WithUnaryInterceptor(func(_ context.Context, method string, _, reply any, _ *grpc.ClientConn, _ grpc.UnaryInvoker, _ ...grpc.CallOption) error {
				switch method {
				case agentv1.ProvisioningService_ApplyChange_FullMethodName:
					reply.(*agentv1.ChangeResult).Success = true
				case agentv1.MailService_GetMailDNS_FullMethodName:
					resp := reply.(*agentv1.GetMailDNSResponse)
					resp.MailIpv4 = "192.0.2.10"
					resp.DkimRecord = &agentv1.DKIMRecord{Present: true, Selector: "phpanel", Value: "v=DKIM1; k=rsa; p=TESTKEY"}
				}
				return nil
			})},
		})
	})
	wiring := WireEvents(db, pusher, nil, "https://panel.example.com", slog.New(slog.DiscardHandler))
	wiring.Push.WithSpawn(func(fn func()) { fn() })
	// A short delivery window keeps a lock wait from hiding behind the
	// default timeout.
	wiring.Push.pushTimeout = 5 * time.Second

	start := time.Now()
	wiring.Events.Emit(t.Context(), Event{Type: EventEmailCreated, AccountID: account, Email: email})
	require.Less(t, time.Since(start), 5*time.Second, "mail DNS waited on the delivery's own account lock")

	records, err := repo.NewDnsRecordRepo(db).ListByZone(t.Context(), zone.ID)
	require.NoError(t, err)
	var dkim bool
	for _, r := range records {
		if r.Type == "TXT" && strings.HasPrefix(r.Name, "phpanel._domainkey") {
			dkim = true
		}
	}
	require.True(t, dkim, "the first mailbox must publish the domain's DKIM record")
}
