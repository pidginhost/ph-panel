package staticdeploy_test

import (
	"context"
	"crypto/sha256"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"
	"github.com/pidginhost/ph-panel/core/internal/cpanel"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/staticsite"
)

// A finish that holds the site while a slice finds the archive lost must
// not start the deploy: the slice ends it in the same hold of the deploy
// in which it found the archive gone.
func TestFinishNeverStartsADeployWhoseArchiveIsLost(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	d, ticket := f.open(t)
	require.Equal(t, http.StatusOK, f.put(t, d.ID, ticket, 0, 4, []byte("abcd")).Code)
	f.node.set(func(n *siteNode) { n.slots = map[string]*stagedSlot{} })

	// The finish has the site's row, as Deploys.Finish does, and has not
	// yet reached the deploy.
	tx, err := f.db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer tx.Rollback() //nolint:errcheck
	site, err := repo.NewStaticSiteRepo(tx).FindForUpdate(ctx, f.domain.ID)
	require.NoError(t, err)
	require.NotNil(t, site)

	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- f.put(t, d.ID, ticket, 0, 4, []byte("abcd")) }()
	var answer *httptest.ResponseRecorder
	select {
	case answer = <-done:
	case <-time.After(2 * time.Second):
	}
	sum := sha256.Sum256([]byte("abcd"))
	require.ErrorIs(t, repo.NewStaticDeployRepo(tx).MarkFinished(ctx, d.ID, sum[:]), repo.ErrStaticDeployNotUploading)
	require.NoError(t, tx.Commit())
	if answer == nil {
		answer = <-done
	}
	requireError(t, answer, http.StatusConflict, "upload_lost")
	stored := f.stored(t, d.ID)
	assert.Equal(t, models.StaticDeployFailed, stored.State)
	assert.Equal(t, "upload_lost", stored.ErrorCode)
	assert.NotEmpty(t, stored.ErrorMessage)
}

// leavingClient is a node client whose caller goes away right after the
// node answered how much of the archive it holds.
type leavingClient struct {
	agentv1.SiteServiceClient
	leave context.CancelFunc
}

func (c leavingClient) GetUploadStatus(ctx context.Context, in *agentv1.GetSiteUploadStatusRequest, opts ...grpc.CallOption) (*agentv1.GetSiteUploadStatusResponse, error) {
	resp, err := c.SiteServiceClient.GetUploadStatus(ctx, in, opts...)
	c.leave()
	return resp, err
}

// A client that goes away does not keep a deploy open whose archive the
// node said it lost.
func TestLostArchiveEndsTheDeployWithoutItsClient(t *testing.T) {
	f := setup(t)
	d, ticket := f.open(t)
	require.Equal(t, http.StatusOK, f.put(t, d.ID, ticket, 0, 4, []byte("abcd")).Code)
	f.node.set(func(n *siteNode) { n.slots = map[string]*stagedSlot{} })

	dial := f.node.serve(t)
	ctx, leave := context.WithCancel(t.Context())
	defer leave()
	deploys := staticsite.NewDeploys(f.db, func(ctx context.Context, node uuid.UUID) (agentv1.SiteServiceClient, func() error, error) {
		client, closeClient, err := dial(ctx, node)
		return leavingClient{client, leave}, closeClient, err
	}, time.Minute)
	_, err := deploys.Upload(ctx, d.ID, cpanel.ArchiveRange{Start: 0, End: 4, Total: 4}, strings.NewReader("abcd"))
	require.Error(t, err)
	stored := f.stored(t, d.ID)
	assert.Equal(t, models.StaticDeployFailed, stored.State)
	assert.Equal(t, "upload_lost", stored.ErrorCode)
}
