package admin

import (
	"context"
	"crypto/tls"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"

	"github.com/pidginhost/phpanel/core/internal/ca/catest"
	"github.com/pidginhost/phpanel/core/internal/repo"
)

func TestMailQueueActionProto(t *testing.T) {
	cases := map[string]agentv1.MailQueueAction{
		"hold":      agentv1.MailQueueAction_MAIL_QUEUE_ACTION_HOLD,
		" release ": agentv1.MailQueueAction_MAIL_QUEUE_ACTION_RELEASE,
		"DELETE":    agentv1.MailQueueAction_MAIL_QUEUE_ACTION_DELETE,
		"requeue":   agentv1.MailQueueAction_MAIL_QUEUE_ACTION_REQUEUE,
	}
	for raw, want := range cases {
		got, err := mailQueueActionProto(raw)
		require.NoError(t, err)
		assert.Equal(t, want, got)
	}

	got, err := mailQueueActionProto("flush")
	require.Error(t, err)
	assert.Equal(t, agentv1.MailQueueAction_MAIL_QUEUE_ACTION_UNSPECIFIED, got)
	assert.Equal(t, "invalid_action", err.Error())
}

func TestRspamdLearnClassProto(t *testing.T) {
	spam, err := rspamdLearnClassProto("spam")
	require.NoError(t, err)
	assert.Equal(t, agentv1.RspamdLearnClass_RSPAMD_LEARN_CLASS_SPAM, spam)

	ham, err := rspamdLearnClassProto(" HAM ")
	require.NoError(t, err)
	assert.Equal(t, agentv1.RspamdLearnClass_RSPAMD_LEARN_CLASS_HAM, ham)

	got, err := rspamdLearnClassProto("junk")
	require.Error(t, err)
	assert.Equal(t, agentv1.RspamdLearnClass_RSPAMD_LEARN_CLASS_UNSPECIFIED, got)
	assert.Equal(t, "invalid_learn_class", err.Error())
}

func TestNormalizePanelMailQueueIDRejectsBulkOrShellLikeSelectors(t *testing.T) {
	got, ok := normalizePanelMailQueueID(" ab12c ")
	require.True(t, ok)
	assert.Equal(t, "AB12C", got)

	for _, raw := range []string{"ALL", "AB12C*", "AB12C;postsuper -d ALL", "AB 12C"} {
		_, ok := normalizePanelMailQueueID(raw)
		assert.False(t, ok, raw)
	}
}

// Mail queue actions go to one node's agent; any other enrolled agent
// that answers at that node's agent_url must be refused.
func TestMailClientForNodeOnlyTalksToThatNodesAgent(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openAdminBackupLifecycleDB(t)
	defer db.Close() //nolint:errcheck

	fleet := catest.NewFleet(t)
	nodeID := seedAdminBackupLifecycleNode(t, db)
	defer func() { _, _ = db.Exec(`DELETE FROM nodes WHERE id = $1`, nodeID) }()
	h := &Handler{nodes: repo.NewNodeRepo(db), agentDialTLS: fleet.NodeTLS(t)}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	holdVia := func(leaf tls.Certificate) (<-chan error, error) {
		t.Helper()
		endpoint, handshake := fleet.ServeAgentTLS(t, leaf)
		_, err := db.Exec(`UPDATE nodes SET agent_url = $2 WHERE id = $1`, nodeID, endpoint)
		require.NoError(t, err)
		client, closeFn, _, errCode := h.mailClientForNode(ctx, nodeID)
		require.Empty(t, errCode)
		defer closeFn()
		_, err = client.ManageMailQueue(ctx, &agentv1.ManageMailQueueRequest{
			QueueId: "AB12C",
			Action:  agentv1.MailQueueAction_MAIL_QUEUE_ACTION_HOLD,
		})
		return handshake, err
	}

	_, err := holdVia(fleet.AgentLeaf(t, uuid.New()))
	require.ErrorContains(t, err, "does not match node")

	handshake, err := holdVia(fleet.AgentLeaf(t, nodeID))
	require.Error(t, err, "nothing speaks gRPC behind the test listener")
	catest.RequireHandshake(t, handshake)
}
