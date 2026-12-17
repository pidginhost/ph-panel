package staticdeploy_test

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/api/staticdeploy"
	"github.com/pidginhost/ph-panel/core/internal/auth"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/staticsite"
)

// heldBody is a slice body that arrives only when released; started
// reports that the panel began to read it.
type heldBody struct {
	r       *bytes.Reader
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func newHeldBody(data []byte) *heldBody {
	return &heldBody{r: bytes.NewReader(data), started: make(chan struct{}), release: make(chan struct{})}
}

func (b *heldBody) Read(p []byte) (int, error) {
	b.once.Do(func() { close(b.started) })
	<-b.release
	return b.r.Read(p)
}

func (b *heldBody) waitStarted(t *testing.T) {
	t.Helper()
	select {
	case <-b.started:
	case <-time.After(10 * time.Second):
		t.Fatal("the panel never read the held body")
	}
}

// untouchedBody fails the test if the panel reads it.
type untouchedBody struct{ reads atomic.Int32 }

func (b *untouchedBody) Read([]byte) (int, error) {
	b.reads.Add(1)
	return 0, errors.New("this body must not be read")
}

// panickingBody panics when read, as a broken reader would.
type panickingBody struct{}

func (panickingBody) Read([]byte) (int, error) { panic("body reader failed") }

// putReader sends body as the slice start..start+length of a total byte
// archive. A negative length sends the body without a declared length.
func (f *fixture) putReader(t *testing.T, id uuid.UUID, ticket string, start, length, total int64, body io.Reader) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPut, deployPath(id)+"/archive", body)
	span := length
	if span < 0 {
		span = -length
	}
	req.ContentLength = length
	if length < 0 {
		req.ContentLength = -1
	}
	req.Header.Set("Authorization", "Bearer "+ticket)
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, start+span-1, total))
	rec := httptest.NewRecorder()
	f.router.ServeHTTP(rec, req)
	return rec
}

// startHeld starts an upload whose body waits for release, and returns
// its answer once it arrives.
func (f *fixture) startHeld(t *testing.T, id uuid.UUID, ticket string, data []byte) (*heldBody, <-chan *httptest.ResponseRecorder) {
	t.Helper()
	body := newHeldBody(data)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		done <- f.putReader(t, id, ticket, 0, int64(len(data)), int64(len(data)), body)
	}()
	body.waitStarted(t)
	return body, done
}

func requireOK(t *testing.T, done <-chan *httptest.ResponseRecorder) {
	t.Helper()
	select {
	case rec := <-done:
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	case <-time.After(10 * time.Second):
		t.Fatal("the held upload never ended")
	}
}

// While a slice of a deploy is read, another slice of the same deploy is
// refused before it takes a place or is read, however many come.
func TestSecondSliceOfADeployIsBusyBeforeItIsRead(t *testing.T) {
	f := setup(t)
	d, ticket := f.open(t)
	held, done := f.startHeld(t, d.ID, ticket, []byte("abcd"))

	for range 8 {
		body := &untouchedBody{}
		requireError(t, f.putReader(t, d.ID, ticket, 0, 4, 4, body), http.StatusConflict, "upload_busy")
		assert.Zero(t, body.reads.Load())
	}
	// The refused slices took no place: the account still has its second.
	other, otherTicket := f.open(t)
	require.Equal(t, http.StatusOK, f.put(t, other.ID, otherTicket, 0, 4, []byte("wxyz")).Code)

	close(held.release)
	requireOK(t, done)
}

// An account holds two slices at once over all its deploys; the third is
// asked to come back later, and other accounts are not held up.
func TestAnAccountHoldsTwoSlicesAtOnce(t *testing.T) {
	f := setup(t)
	neighbour := setup(t)
	first, firstTicket := f.open(t)
	second, secondTicket := f.open(t)
	third, thirdTicket := f.open(t)
	held1, done1 := f.startHeld(t, first.ID, firstTicket, []byte("abcd"))
	held2, done2 := f.startHeld(t, second.ID, secondTicket, []byte("efgh"))

	body := &untouchedBody{}
	rec := f.putReader(t, third.ID, thirdTicket, 0, 4, 4, body)
	requireError(t, rec, http.StatusTooManyRequests, "too_many_uploads")
	assert.Equal(t, "5", rec.Header().Get("Retry-After"))
	assert.Zero(t, body.reads.Load())

	d, ticket := neighbour.open(t)
	require.Equal(t, http.StatusOK, neighbour.put(t, d.ID, ticket, 0, 4, []byte("ijkl")).Code)

	close(held1.release)
	close(held2.release)
	requireOK(t, done1)
	requireOK(t, done2)
	require.Equal(t, http.StatusOK, f.put(t, third.ID, thirdTicket, 0, 4, []byte("mnop")).Code)
}

// A body slower than the panel waits for is cut off with a client error,
// and its place is free again.
func TestSlowSliceIsCutOff(t *testing.T) {
	f := setup(t)
	t.Cleanup(staticdeploy.SetSliceReadTime(func(int64) time.Duration { return 300 * time.Millisecond }))
	server := httptest.NewServer(f.router)
	t.Cleanup(server.Close)
	d, ticket := f.open(t)

	pr, pw := io.Pipe()
	t.Cleanup(func() { _ = pw.Close() })
	go func() { _, _ = pw.Write([]byte("ab")) }()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPut, server.URL+deployPath(d.ID)+"/archive", pr)
	require.NoError(t, err)
	req.ContentLength = 4
	req.Header.Set("Authorization", "Bearer "+ticket)
	req.Header.Set("Content-Range", "bytes 0-3/4")
	client := &http.Client{Transport: &http.Transport{}, Timeout: 10 * time.Second}
	started := time.Now()
	resp, err := client.Do(req)
	require.NoError(t, err)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusRequestTimeout, resp.StatusCode, string(body))
	assert.JSONEq(t, `{"error":"slice_too_slow"}`, string(body))
	assert.Less(t, time.Since(started), 5*time.Second)
	assert.Zero(t, f.node.uploadCount(), "nothing reached the node")

	require.Equal(t, http.StatusOK, f.put(t, d.ID, ticket, 0, 4, []byte("abcd")).Code, "the place was given back")
}

// Every way a slice can fail gives back its places: the deploy's, the
// account's and the process's.
func TestSlicePlacesComeBackAfterEveryFailure(t *testing.T) {
	f := setup(t)
	d, ticket := f.open(t)
	require.Equal(t, http.StatusOK, f.put(t, d.ID, ticket, 0, 8, []byte("abcd")).Code)

	for range 3 {
		requireError(t, f.put(t, d.ID, ticket, 6, 8, []byte("gh")), http.StatusConflict, "archive_range_gap")
		requireError(t, f.put(t, d.ID, ticket, 4, 9, []byte("efgh")), http.StatusConflict, "archive_total_mismatch")
		requireError(t, f.putReader(t, d.ID, ticket, 4, -4, 8, io.MultiReader(strings.NewReader("ef"))),
			http.StatusBadRequest, "archive_range_length_mismatch")
		requireError(t, f.putReader(t, d.ID, ticket, 4, -4, 8, io.MultiReader(strings.NewReader("efghX"))),
			http.StatusBadRequest, "archive_range_length_mismatch")
		f.node.set(func(n *siteNode) { n.down = true })
		requireError(t, f.put(t, d.ID, ticket, 4, 8, []byte("efgh")), http.StatusServiceUnavailable, "node_unavailable")
		f.node.set(func(n *siteNode) { n.down = false })
		func() {
			defer func() { require.NotNil(t, recover(), "the body's panic reaches the server") }()
			f.putReader(t, d.ID, ticket, 4, 4, 8, panickingBody{})
		}()
	}

	require.Equal(t, http.StatusOK, f.put(t, d.ID, ticket, 4, 8, []byte("efgh")).Code, "the deploy's place is free")
	second, secondTicket := f.open(t)
	third, thirdTicket := f.open(t)
	held1, done1 := f.startHeld(t, second.ID, secondTicket, []byte("ijkl"))
	held2, done2 := f.startHeld(t, third.ID, thirdTicket, []byte("mnop"))
	close(held1.release)
	close(held2.release)
	requireOK(t, done1)
	requireOK(t, done2)
}

// The node's write has its own short limit: a node that hangs gives
// node_unavailable and leaves the deploy free for the next slice.
func TestNodeWriteHasItsOwnLimit(t *testing.T) {
	f := setup(t)
	f.deploys.WithNodeWriteTime(300 * time.Millisecond)
	d, ticket := f.open(t)
	gate := make(chan struct{})
	f.node.set(func(n *siteNode) { n.gate, n.entered = gate, make(chan struct{}, 4) })
	t.Cleanup(func() { close(gate) })

	started := time.Now()
	requireError(t, f.put(t, d.ID, ticket, 0, 4, []byte("abcd")), http.StatusServiceUnavailable, "node_unavailable")
	assert.Less(t, time.Since(started), 5*time.Second)
	assert.Equal(t, models.StaticDeployPending, f.stored(t, d.ID).State)

	f.node.set(func(n *siteNode) { n.gate = nil })
	require.Equal(t, http.StatusOK, f.put(t, d.ID, ticket, 0, 4, []byte("abcd")).Code)
}

// A domain removed, or a site turned off, between two slices ends the
// deploy at the next slice, before anything more reaches the node.
func TestSliceForARemovedSite(t *testing.T) {
	for name, remove := range map[string]func(f *fixture){
		"domain deleted": func(f *fixture) {
			_, err := f.db.ExecContext(t.Context(), `UPDATE domains SET status='deleted' WHERE id=$1`, f.domain.ID)
			require.NoError(t, err)
		},
		"feature off": func(f *fixture) {
			_, err := f.db.ExecContext(t.Context(), `DELETE FROM static_sites WHERE domain_id=$1`, f.domain.ID)
			require.NoError(t, err)
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := setup(t)
			d, ticket := f.open(t)
			require.Equal(t, http.StatusOK, f.put(t, d.ID, ticket, 0, 8, []byte("abcd")).Code)
			sent := f.node.uploadCount()
			remove(f)

			requireError(t, f.put(t, d.ID, ticket, 4, 8, []byte("efgh")), http.StatusConflict, "site_removed")
			assert.Equal(t, sent, f.node.uploadCount(), "nothing more was sent to the node")
			stored := f.stored(t, d.ID)
			assert.Equal(t, models.StaticDeployFailed, stored.State)
			assert.Equal(t, staticsite.SiteRemovedCode, stored.ErrorCode)
			requireError(t, f.put(t, d.ID, ticket, 4, 8, []byte("efgh")), http.StatusConflict, "site_removed")
		})
	}
}

// A body longer than its range is refused like a shorter one.
func TestBodyLongerThanItsRange(t *testing.T) {
	f := setup(t)
	d, ticket := f.open(t)
	requireError(t, f.putReader(t, d.ID, ticket, 0, -4, 4, io.MultiReader(strings.NewReader("abcdef"))),
		http.StatusBadRequest, "archive_range_length_mismatch")
	requireError(t, f.do(t, http.MethodPut, deployPath(d.ID)+"/archive", ticket, []byte("abcdef"),
		http.Header{"Content-Range": {"bytes 0-3/4"}}), http.StatusBadRequest, "archive_range_length_mismatch")
	assert.Zero(t, f.node.uploadCount())
}

// Revoking the token that opened a deploy after its finish leaves the
// deploy to be applied; only the ticket stops working.
func TestRevokedTokenLeavesAFinishedDeploy(t *testing.T) {
	f := setup(t)
	_, hash, err := auth.GenerateAPIToken()
	require.NoError(t, err)
	token := &models.APIToken{UserID: f.userID, Name: "ci", TokenHash: hash, Scopes: []string{"sites:deploy"}}
	tokens := repo.NewAPITokenRepo(f.db)
	require.NoError(t, tokens.Create(t.Context(), token))
	d, ticket := f.openWith(t, staticsite.OpenInput{
		Domain: &f.domain, Source: models.StaticDeploySourceAPIToken, CreatedBy: f.userID, APITokenID: &token.ID,
	})
	require.Equal(t, http.StatusOK, f.put(t, d.ID, ticket, 0, 4, []byte("abcd")).Code)
	require.Equal(t, http.StatusAccepted, f.finish(t, d.ID, ticket, hexSum([]byte("abcd"))).Code)

	require.NoError(t, tokens.Delete(t.Context(), token.ID))
	requireError(t, f.get(t, d.ID, ticket), http.StatusUnauthorized, "invalid_ticket")
	requireError(t, f.finish(t, d.ID, ticket, hexSum([]byte("abcd"))), http.StatusUnauthorized, "invalid_ticket")
	stored := f.stored(t, d.ID)
	assert.Equal(t, models.StaticDeployApplying, stored.State)
	assert.Empty(t, stored.ErrorCode)
}

// Finishes sent at once with the same hash start the deploy once and
// audit it once.
func TestFinishesAtOnceAuditOnce(t *testing.T) {
	f := setup(t)
	d, ticket := f.open(t)
	require.Equal(t, http.StatusOK, f.put(t, d.ID, ticket, 0, 4, []byte("abcd")).Code)
	sum := hexSum([]byte("abcd"))

	const callers = 6
	codes := make(chan int, callers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			codes <- f.finish(t, d.ID, ticket, sum).Code
		}()
	}
	close(start)
	wg.Wait()
	close(codes)
	accepted := 0
	for code := range codes {
		require.Contains(t, []int{http.StatusAccepted, http.StatusConflict}, code)
		if code == http.StatusAccepted {
			accepted++
		}
	}
	require.Positive(t, accepted)
	require.Equal(t, http.StatusAccepted, f.finish(t, d.ID, ticket, sum).Code)
	f.audit.Flush()

	var rows int
	require.NoError(t, f.db.QueryRowContext(t.Context(), `SELECT count(*) FROM audit_logs
		WHERE resource_type='static_deploy' AND resource_id=$1`, d.ID.String()).Scan(&rows))
	assert.Equal(t, 1, rows)

	changed, err := f.deploys.Finish(t.Context(), d.ID, mustHex(t, sum))
	require.NoError(t, err)
	assert.False(t, changed, "a repeated finish changes nothing")
}

func mustHex(t *testing.T, s string) []byte {
	t.Helper()
	out, err := hex.DecodeString(s)
	require.NoError(t, err)
	return out
}

// The time a slice body may take ends with the body: the node may then
// write for longer than that. It needs a real connection, where the
// deadline is one of the connection and the server reads on.
func TestReadTimeOfTheBodyDoesNotCutTheNodeWrite(t *testing.T) {
	f := setup(t)
	const readTime = 300 * time.Millisecond
	t.Cleanup(staticdeploy.SetSliceReadTime(func(int64) time.Duration { return readTime }))
	server := httptest.NewServer(f.router)
	t.Cleanup(server.Close)
	client := server.Client()

	for name, length := range map[string]int64{"declared length": 4, "chunked": -1} {
		t.Run(name, func(t *testing.T) {
			d, ticket := f.open(t)
			gate := make(chan struct{})
			entered := make(chan struct{}, 1)
			f.node.set(func(n *siteNode) { n.gate, n.entered = gate, entered })
			go func() {
				<-entered
				time.Sleep(3 * readTime)
				close(gate)
			}()
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPut, server.URL+deployPath(d.ID)+"/archive",
				io.MultiReader(strings.NewReader("abcd")))
			require.NoError(t, err)
			req.ContentLength = length
			req.Header.Set("Authorization", "Bearer "+ticket)
			req.Header.Set("Content-Range", "bytes 0-3/4")
			resp, err := client.Do(req)
			require.NoError(t, err)
			body, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			_ = resp.Body.Close()
			require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
			assert.Equal(t, int64(4), f.stored(t, d.ID).ReceivedBytes)
		})
	}
}
