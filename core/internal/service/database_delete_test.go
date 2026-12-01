package service

import (
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"
	"github.com/pidginhost/phpanel/core/internal/models"
	"github.com/pidginhost/phpanel/core/internal/repo"
)

func TestOrderedDatabaseDeleteChecksNameReuse(t *testing.T) {
	for _, recreated := range []bool{false, true} {
		name := "removed"
		if recreated {
			name = "recreated"
		}
		t.Run(name, func(t *testing.T) {
			db, account, domain := resourceEventFixture(t)
			parent, err := repo.NewDomainRepo(db).FindByID(t.Context(), domain)
			require.NoError(t, err)
			old := &models.Database{AccountID: account, DomainID: &domain,
				Name: "app_" + uuid.NewString()[:8], Engine: models.DbClusterEngineMariaDB}
			databases := repo.NewDatabaseRepo(db)
			require.NoError(t, databases.Create(t.Context(), old))
			require.NoError(t, databases.Delete(t.Context(), old.ID))
			require.NoError(t, repo.NewDomainRepo(db).Delete(t.Context(), domain))
			pusher := &statusPushRecorder{}
			var jobs []func()
			hooks := &AgentPushHooks{
				pusher: pusher, accounts: repo.NewAccountRepo(db), domains: repo.NewDomainRepo(db),
				logger: slog.Default(), pushTimeout: time.Second,
				spawn: func(job func()) { jobs = append(jobs, job) },
			}
			events := NewEventDispatcher()
			RegisterAgentPushHooks(events, hooks)
			ctx, run := OrderedAgentPushes(t.Context())
			events.Emit(ctx, Event{Type: EventDatabaseDeleted, AccountID: account, Database: old})
			events.Emit(ctx, Event{Type: EventDomainDeleted, AccountID: account, Domain: parent})
			run()
			require.Len(t, jobs, 1)
			if recreated {
				require.NoError(t, NewLimitChecker(db).AddDatabase(t.Context(), &models.Database{
					AccountID: account, Name: old.Name, Engine: old.Engine,
				}))
			}
			jobs[0]()
			if recreated {
				require.Len(t, pusher.requests, 1, "queued deletion must leave the replacement database intact")
			} else {
				require.Len(t, pusher.requests, 2)
				require.Equal(t, old.Name, pusher.requests[0].GetDatabase().GetName())
			}
			last := pusher.requests[len(pusher.requests)-1]
			require.Equal(t, agentv1.ChangeType_DELETE, last.Type)
			require.Equal(t, parent.Name, last.GetDomain().GetName(), "parent deletion must follow database deletion")
		})
	}
}

func TestOrderedDatabaseDeleteTargetsClusterBeforeDomain(t *testing.T) {
	db, account, domain := resourceEventFixture(t)
	clusters := repo.NewDbClusterRepo(db)
	cluster := &models.DbCluster{Name: "delete-" + uuid.NewString(),
		Engine: models.DbClusterEnginePostgreSQL, EndpointHost: "192.0.2.20"}
	require.NoError(t, clusters.Create(t.Context(), cluster))
	t.Cleanup(func() {
		// The fixture account outlives this cleanup and references the cluster.
		_, err := db.Exec(`UPDATE accounts SET db_cluster_id=NULL WHERE db_cluster_id=$1`, cluster.ID)
		require.NoError(t, err)
		_, err = db.Exec(`DELETE FROM db_clusters WHERE id=$1`, cluster.ID)
		require.NoError(t, err)
	})
	members := []uuid.UUID{uuid.New(), uuid.New()}
	for _, node := range members {
		_, err := db.Exec(`INSERT INTO nodes (id, name, hostname, ip_address, postgresql_enabled)
			VALUES ($1, $2, $2, '192.0.2.21', true)`, node, node.String())
		require.NoError(t, err)
		t.Cleanup(func() {
			_, err := db.Exec(`DELETE FROM nodes WHERE id=$1`, node)
			require.NoError(t, err)
		})
		require.NoError(t, clusters.AddMember(t.Context(), &models.DbClusterMember{
			ClusterID: cluster.ID, NodeID: node, PatroniName: node.String(), RestURL: "http://192.0.2.21:8008",
		}))
	}
	_, err := db.Exec(`UPDATE accounts SET db_cluster_id=$1 WHERE id=$2`, cluster.ID, account)
	require.NoError(t, err)
	parent, err := repo.NewDomainRepo(db).FindByID(t.Context(), domain)
	require.NoError(t, err)
	require.NoError(t, repo.NewDomainRepo(db).Delete(t.Context(), domain))
	pusher := &statusPushRecorder{}
	var jobs []func()
	hooks := &AgentPushHooks{pusher: pusher, accounts: repo.NewAccountRepo(db), domains: repo.NewDomainRepo(db),
		logger: slog.Default(), pushTimeout: time.Second, spawn: func(job func()) { jobs = append(jobs, job) }}
	hooks.WithDBClusters(clusters)
	events := NewEventDispatcher()
	RegisterAgentPushHooks(events, hooks)
	ctx, run := OrderedAgentPushes(t.Context())
	events.Emit(ctx, Event{Type: EventDatabaseDeleted, AccountID: account, Database: &models.Database{
		AccountID: account, Name: "removed_app", Engine: models.DbClusterEnginePostgreSQL,
	}})
	events.Emit(ctx, Event{Type: EventDomainDeleted, AccountID: account, Domain: parent})
	run()
	require.Len(t, jobs, 1)
	jobs[0]()
	require.Len(t, pusher.requests, 3)
	require.ElementsMatch(t, members, pusher.nodes[:2])
	for _, req := range pusher.requests[:2] {
		require.Equal(t, agentv1.ChangeType_DELETE, req.Type)
		require.Equal(t, "removed_app", req.GetDatabase().GetName())
	}
	require.Equal(t, parent.Name, pusher.requests[2].GetDomain().GetName())
	var home uuid.UUID
	require.NoError(t, db.QueryRow(`SELECT node_id FROM accounts WHERE id=$1`, account).Scan(&home))
	require.Equal(t, home, pusher.nodes[2], "the domain belongs on the hosting node")
}
