package service_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/domainname/domainnametest"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// An account pinned to a DNS-only node is refused before any row is written.
func TestCreateAccountRefusesDNSOnlyNode(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	node := &models.Node{Name: "ns-" + uuid.NewString()[:8], Hostname: "ns.account.test", IPAddress: "192.0.2.53",
		Mode: models.NodeModeAllInOne, Status: models.NodeStatusActive, NodeType: models.NodeTypeDNSOnly}
	require.NoError(t, repo.NewNodeRepo(db).Create(t.Context(), node))
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM nodes WHERE id = $1`, node.ID) })
	ownerID := uuid.New()
	_, err := db.Exec(`INSERT INTO users (id, username, email, password_hash, role)
		VALUES ($1, $2, $3, 'x', 'owner')`, ownerID, "o-"+uuid.NewString()[:8], "o-"+uuid.NewString()[:8]+"@svc.test")
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM users WHERE id = $1`, ownerID) })

	username := "u-" + uuid.NewString()[:8]
	_, _, err = service.NewAccountService(db, nil, service.NewEventDispatcher()).CreateAccount(t.Context(), service.CreateAccountInput{
		Username: username, Email: username + "@svc.test", Password: "supersecret",
		ResellerID: ownerID, NodeID: &node.ID,
	})
	require.ErrorIs(t, err, models.ErrNodeDNSOnly)
	var users int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM users WHERE username = $1`, username).Scan(&users))
	require.Zero(t, users)
}

// Operator tooling creates accounts without the API's name policy; the
// main domain must still fit a servable zone.
func TestCreateAccountRefusesZoneNameTooLong(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	ownerID := uuid.New()
	_, err := db.Exec(`INSERT INTO users (id, username, email, password_hash, role)
		VALUES ($1, $2, $3, 'x', 'owner')`, ownerID, "o-"+uuid.NewString()[:8], "o-"+uuid.NewString()[:8]+"@svc.test")
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM users WHERE id = $1`, ownerID) })

	username := "u-" + uuid.NewString()[:8]
	_, _, err = service.NewAccountService(db, nil, service.NewEventDispatcher()).CreateAccount(t.Context(), service.CreateAccountInput{
		Username: username, Email: username + "@svc.test", Password: "supersecret",
		ResellerID: ownerID, MainDomain: domainnametest.OfLength(username, 235),
	})
	require.ErrorIs(t, err, service.ErrDomainNameTooLong)
	var users int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM users WHERE username = $1`, username).Scan(&users))
	require.Zero(t, users)
}

func TestCreateAccountStoresCanonicalZoneName(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	nodeID := seedNode(t, db)
	ownerID := uuid.New()
	_, err := db.Exec(`INSERT INTO users (id, username, email, password_hash, role)
		VALUES ($1, $2, $3, 'x', 'owner')`, ownerID, "o-"+uuid.NewString()[:8], "o-"+uuid.NewString()[:8]+"@svc.test")
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM users WHERE id=$1`, ownerID) })
	username := "u-" + uuid.NewString()[:8]
	name := domainnametest.OfLength(username, 234)
	account, user, err := service.NewAccountService(db, nil, service.NewEventDispatcher()).CreateAccount(t.Context(), service.CreateAccountInput{
		Username: username, Email: username + "@svc.test", Password: "supersecret",
		ResellerID: ownerID, NodeID: &nodeID, MainDomain: strings.ToUpper(name) + ".",
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM accounts WHERE id=$1`, account.ID)
		_, _ = db.Exec(`DELETE FROM users WHERE id=$1`, user.ID)
	})
	require.Equal(t, name, account.MainDomain)
	domains, err := repo.NewDomainRepo(db).ListByAccount(t.Context(), account.ID)
	require.NoError(t, err)
	require.Len(t, domains, 1)
	require.Equal(t, name, domains[0].Name)
}
