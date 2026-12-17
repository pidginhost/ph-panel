package staticdeploy_test

import (
	"bytes"
	"context"
	"encoding/hex"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/auth"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/staticsite"
)

// A wrong ticket, the ticket of another deploy and an unknown id get the
// same answer, so the routes tell nothing about which deploys exist. So do
// a missing ticket and the panel's own credentials.
func TestTicketIsRefusedUnlessItIsThisDeploys(t *testing.T) {
	f := setup(t)
	d, ticket := f.open(t)
	other, otherTicket := f.open(t)
	session, err := auth.GenerateAccessToken("secret", time.Minute, f.userID, "x@x.com", "x", "account", 0)
	require.NoError(t, err)
	apiToken, _, err := auth.GenerateAPIToken()
	require.NoError(t, err)

	for name, tc := range map[string]struct {
		id     uuid.UUID
		ticket string
	}{
		"wrong ticket":           {d.ID, staticsite.TicketPrefix + strings.Repeat("A", 43)},
		"ticket of other deploy": {d.ID, otherTicket},
		"unknown id":             {uuid.New(), ticket},
		"no ticket":              {d.ID, ""},
		"session":                {d.ID, session},
		"api token":              {d.ID, apiToken},
		"ticket without prefix":  {d.ID, strings.TrimPrefix(ticket, staticsite.TicketPrefix)},
	} {
		t.Run(name, func(t *testing.T) {
			requireError(t, f.get(t, tc.id, tc.ticket), http.StatusUnauthorized, "invalid_ticket")
			requireError(t, f.put(t, tc.id, tc.ticket, 0, 4, []byte("data")), http.StatusUnauthorized, "invalid_ticket")
			requireError(t, f.finish(t, tc.id, tc.ticket, hexSum([]byte("data"))), http.StatusUnauthorized, "invalid_ticket")
		})
	}
	requireError(t, f.do(t, http.MethodGet, "/api/static-deploys/not-a-uuid", ticket, nil, nil), http.StatusUnauthorized, "invalid_ticket")

	// Each ticket still works for its own deploy.
	assert.Equal(t, d.ID.String(), decodeState(t, f.get(t, d.ID, ticket))["id"])
	assert.Equal(t, other.ID.String(), decodeState(t, f.get(t, other.ID, otherTicket))["id"])
}

// A ticket uploads for one hour; after that it reads the state until a day
// after opening, then nothing.
func TestTicketExpires(t *testing.T) {
	f := setup(t)
	d, ticket := f.open(t)
	stored := f.stored(t, d.ID)
	assert.WithinDuration(t, time.Now().Add(time.Hour), stored.TicketExpiresAt, time.Minute)
	assert.WithinDuration(t, time.Now().Add(24*time.Hour), stored.StatusExpiresAt, time.Minute)

	_, err := f.db.ExecContext(t.Context(), `UPDATE static_deploys SET ticket_expires_at=NOW() - interval '1 second' WHERE id=$1`, d.ID)
	require.NoError(t, err)
	requireError(t, f.put(t, d.ID, ticket, 0, 4, []byte("data")), http.StatusUnauthorized, "ticket_expired")
	requireError(t, f.finish(t, d.ID, ticket, hexSum([]byte("data"))), http.StatusUnauthorized, "ticket_expired")
	assert.Equal(t, "pending", decodeState(t, f.get(t, d.ID, ticket))["state"])

	_, err = f.db.ExecContext(t.Context(), `UPDATE static_deploys
		SET ticket_expires_at=NOW() - interval '2 seconds', status_expires_at=NOW() - interval '1 second' WHERE id=$1`, d.ID)
	require.NoError(t, err)
	requireError(t, f.get(t, d.ID, ticket), http.StatusUnauthorized, "ticket_expired")
}

// A suspended account's tickets stop working until it is active again.
func TestTicketOfASuspendedAccount(t *testing.T) {
	f := setup(t)
	d, ticket := f.open(t)
	_, err := f.db.ExecContext(t.Context(), `UPDATE accounts SET status='suspended' WHERE id=$1`, f.accountID)
	require.NoError(t, err)
	requireError(t, f.get(t, d.ID, ticket), http.StatusForbidden, "account_suspended")
	requireError(t, f.put(t, d.ID, ticket, 0, 4, []byte("data")), http.StatusForbidden, "account_suspended")
	requireError(t, f.finish(t, d.ID, ticket, hexSum([]byte("data"))), http.StatusForbidden, "account_suspended")
	assert.Nil(t, f.node.archive("slot-1"), "nothing reaches the node")

	_, err = f.db.ExecContext(t.Context(), `UPDATE accounts SET status='active' WHERE id=$1`, f.accountID)
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, f.put(t, d.ID, ticket, 0, 4, []byte("data")).Code)
}

// Revoking the API token that opened a deploy ends the deploy and its
// ticket for good.
func TestTicketOfARevokedToken(t *testing.T) {
	f := setup(t)
	_, hash, err := auth.GenerateAPIToken()
	require.NoError(t, err)
	token := &models.APIToken{UserID: f.userID, Name: "ci", TokenHash: hash, Scopes: []string{"sites:deploy"}}
	tokens := repo.NewAPITokenRepo(f.db)
	require.NoError(t, tokens.Create(t.Context(), token))
	d, ticket := f.openWith(t, staticsite.OpenInput{
		Domain: &f.domain, Source: models.StaticDeploySourceAPIToken, CreatedBy: f.userID, APITokenID: &token.ID,
	})
	require.Equal(t, http.StatusOK, f.put(t, d.ID, ticket, 0, 4, []byte("data")).Code)

	require.NoError(t, tokens.Delete(t.Context(), token.ID))
	requireError(t, f.get(t, d.ID, ticket), http.StatusUnauthorized, "invalid_ticket")
	stored := f.stored(t, d.ID)
	assert.Equal(t, models.StaticDeployFailed, stored.State)
	assert.Equal(t, "cancelled", stored.ErrorCode)
	requireError(t, f.put(t, d.ID, ticket, 4, 8, []byte("more")), http.StatusUnauthorized, "invalid_ticket")
	requireError(t, f.finish(t, d.ID, ticket, hexSum([]byte("data"))), http.StatusUnauthorized, "invalid_ticket")
}

// A ticket whose token was revoked is refused at once, also while an
// upload holds the deploy; the first use after the upload ends the deploy.
func TestTicketOfARevokedTokenDuringAnUpload(t *testing.T) {
	f := setup(t)
	_, hash, err := auth.GenerateAPIToken()
	require.NoError(t, err)
	token := &models.APIToken{UserID: f.userID, Name: "ci", TokenHash: hash, Scopes: []string{"sites:deploy"}}
	tokens := repo.NewAPITokenRepo(f.db)
	require.NoError(t, tokens.Create(t.Context(), token))
	d, ticket := f.openWith(t, staticsite.OpenInput{
		Domain: &f.domain, Source: models.StaticDeploySourceAPIToken, CreatedBy: f.userID, APITokenID: &token.ID,
	})
	gate, entered := make(chan struct{}), make(chan struct{}, 1)
	f.node.set(func(n *siteNode) { n.gate, n.entered = gate, entered })
	uploaded := make(chan int, 1)
	go func() { uploaded <- f.put(t, d.ID, ticket, 0, 8, []byte("data")).Code }()
	<-entered

	require.NoError(t, tokens.Delete(t.Context(), token.ID))
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- f.get(t, d.ID, ticket) }()
	select {
	case answer := <-answered:
		requireError(t, answer, http.StatusUnauthorized, "invalid_ticket")
	case <-time.After(3 * time.Second):
		t.Error("the refusal waits for the upload")
	}
	close(gate)
	<-uploaded

	requireError(t, f.get(t, d.ID, ticket), http.StatusUnauthorized, "invalid_ticket")
	stored := f.stored(t, d.ID)
	assert.Equal(t, models.StaticDeployFailed, stored.State)
	assert.Equal(t, "cancelled", stored.ErrorCode)
}

// Three slices arrive whole and in order on the node.
func TestSlicesArriveWhole(t *testing.T) {
	f := setup(t)
	d, ticket := f.open(t)
	archive := []byte("0123456789abcdefghijKLMNO")
	for _, span := range [][2]int{{0, 10}, {10, 20}, {20, 25}} {
		rec := f.put(t, d.ID, ticket, int64(span[0]), int64(len(archive)), archive[span[0]:span[1]])
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		assert.JSONEq(t, `{"data":{"received_bytes":`+strconv.Itoa(span[1])+`,"total_bytes":25}}`, rec.Body.String())
	}
	stored := f.stored(t, d.ID)
	assert.Equal(t, archive, f.node.archive(stored.StagingID))
	assert.Equal(t, models.StaticDeployUploading, stored.State)
	assert.Equal(t, int64(25), stored.ReceivedBytes)
	assert.Equal(t, int64(25), stored.TotalBytes)

	st := decodeState(t, f.get(t, d.ID, ticket))
	assert.Equal(t, "uploading", st["state"])
	assert.EqualValues(t, 25, st["received_bytes"])
	assert.EqualValues(t, 25, st["total_bytes"])
}

// A slice that does not continue what the node holds is refused, and the
// state then gives the node's offset, so the client knows where to go on.
func TestSliceGapGivesTheNodeOffset(t *testing.T) {
	f := setup(t)
	d, ticket := f.open(t)
	requireError(t, f.put(t, d.ID, ticket, 5, 20, []byte("fghij")), http.StatusConflict, "archive_range_gap")
	require.Equal(t, http.StatusOK, f.put(t, d.ID, ticket, 0, 20, []byte("abcde")).Code)
	requireError(t, f.put(t, d.ID, ticket, 10, 20, []byte("klmno")), http.StatusConflict, "archive_range_gap")
	assert.EqualValues(t, 5, decodeState(t, f.get(t, d.ID, ticket))["received_bytes"])

	// A write the node took but the panel never recorded: the node is
	// asked, not the panel's record.
	slot := f.stored(t, d.ID).StagingID
	f.node.set(func(n *siteNode) { n.slots[slot].data = append(n.slots[slot].data, "fgh"...) })
	assert.EqualValues(t, 8, decodeState(t, f.get(t, d.ID, ticket))["received_bytes"])
	require.Equal(t, http.StatusOK, f.put(t, d.ID, ticket, 8, 20, []byte("ijklmnopqrst")).Code)
	assert.Equal(t, []byte("abcdefghijklmnopqrst"), f.node.archive(slot))
}

// A slice sent again, after a lost answer, is accepted and changes nothing.
func TestRepeatedSliceIsAccepted(t *testing.T) {
	f := setup(t)
	d, ticket := f.open(t)
	require.Equal(t, http.StatusOK, f.put(t, d.ID, ticket, 0, 12, []byte("abcd")).Code)
	require.Equal(t, http.StatusOK, f.put(t, d.ID, ticket, 4, 12, []byte("efgh")).Code)
	rec := f.put(t, d.ID, ticket, 0, 12, []byte("abcd"))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.JSONEq(t, `{"data":{"received_bytes":8,"total_bytes":12}}`, rec.Body.String())
	rec = f.put(t, d.ID, ticket, 6, 12, []byte("ghij"))
	require.Equal(t, http.StatusOK, rec.Code, "a slice that overlaps the end continues the archive: %s", rec.Body.String())
	assert.Equal(t, []byte("abcdefghij"), f.node.archive(f.stored(t, d.ID).StagingID))
	assert.Equal(t, int64(10), f.stored(t, d.ID).ReceivedBytes)
}

// The total of the first slice is the archive's size from then on.
func TestChangedTotalIsRefused(t *testing.T) {
	f := setup(t)
	d, ticket := f.open(t)
	require.Equal(t, http.StatusOK, f.put(t, d.ID, ticket, 0, 8, []byte("abcd")).Code)
	requireError(t, f.put(t, d.ID, ticket, 4, 9, []byte("efgh")), http.StatusConflict, "archive_total_mismatch")
	requireError(t, f.put(t, d.ID, ticket, 0, 9, []byte("abcd")), http.StatusConflict, "archive_total_mismatch")
}

// A slice is at most 16 MiB and an archive at most the limit in force;
// both are refused before the body is read.
func TestSliceAndArchiveLimits(t *testing.T) {
	f := setup(t)
	d, ticket := f.open(t)
	header := func(rangeValue string) http.Header {
		h := http.Header{}
		h.Set("Content-Range", rangeValue)
		return h
	}
	requireError(t, f.do(t, http.MethodPut, deployPath(d.ID)+"/archive", ticket, []byte("x"),
		header("bytes 0-16777216/33554432")), http.StatusRequestEntityTooLarge, "slice_too_large")
	requireError(t, f.do(t, http.MethodPut, deployPath(d.ID)+"/archive", ticket, []byte("x"),
		header("bytes 0-0/536870913")), http.StatusRequestEntityTooLarge, "archive_too_large")
	requireError(t, f.do(t, http.MethodPut, deployPath(d.ID)+"/archive", ticket, []byte("x"),
		header("bytes 0-0/*")), http.StatusBadRequest, "invalid_content_range")
	requireError(t, f.do(t, http.MethodPut, deployPath(d.ID)+"/archive", ticket, []byte("x"),
		header("bytes 4-2/10")), http.StatusBadRequest, "invalid_content_range")
	requireError(t, f.do(t, http.MethodPut, deployPath(d.ID)+"/archive", ticket, []byte("xy"),
		header("bytes 0-0/10")), http.StatusBadRequest, "archive_range_length_mismatch")
	requireError(t, f.do(t, http.MethodPut, deployPath(d.ID)+"/archive", ticket, []byte("x"),
		header("bytes 0-1/10")), http.StatusBadRequest, "archive_range_length_mismatch")
	assert.Equal(t, models.StaticDeployPending, f.stored(t, d.ID).State)

	settings := repo.NewSystemSettingsRepo(f.db)
	require.NoError(t, settings.Set(t.Context(), staticsite.SettingMaxArchiveBytes, "100"))
	t.Cleanup(func() {
		_, _ = f.db.ExecContext(context.WithoutCancel(t.Context()), `DELETE FROM system_settings WHERE key=$1`, staticsite.SettingMaxArchiveBytes)
	})
	requireError(t, f.put(t, d.ID, ticket, 0, 101, []byte("x")), http.StatusRequestEntityTooLarge, "archive_too_large")
	require.Equal(t, http.StatusOK, f.put(t, d.ID, ticket, 0, 100, []byte("x")).Code)
}

// Two uploads to one deploy at once: the second is refused at once and
// the archive holds only the first.
func TestTwoUploadsAtOnce(t *testing.T) {
	f := setup(t)
	d, ticket := f.open(t)
	gate := make(chan struct{})
	f.node.set(func(n *siteNode) { n.gate, n.entered = gate, make(chan struct{}, 1) })

	var (
		wg    sync.WaitGroup
		first *httptest.ResponseRecorder
	)
	wg.Add(1)
	go func() {
		defer wg.Done()
		first = f.put(t, d.ID, ticket, 0, 8, []byte("abcd"))
	}()
	select {
	case <-f.node.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the first upload never reached the node")
	}
	requireError(t, f.put(t, d.ID, ticket, 0, 8, []byte("WXYZ")), http.StatusConflict, "upload_busy")
	requireError(t, f.finish(t, d.ID, ticket, hexSum([]byte("abcdefgh"))), http.StatusConflict, "upload_busy")
	f.node.set(func(n *siteNode) { n.gate = nil })
	close(gate)
	wg.Wait()
	require.Equal(t, http.StatusOK, first.Code, first.Body.String())
	assert.Equal(t, []byte("abcd"), f.node.archive(f.stored(t, d.ID).StagingID))
}

// A node that lost the slot, as after an agent restart, ends the deploy:
// the client opens a new one.
func TestLostSlotEndsTheDeploy(t *testing.T) {
	f := setup(t)
	d, ticket := f.open(t)
	require.Equal(t, http.StatusOK, f.put(t, d.ID, ticket, 0, 8, []byte("abcd")).Code)
	f.node.set(func(n *siteNode) { n.slots = map[string]*stagedSlot{} })

	requireError(t, f.put(t, d.ID, ticket, 4, 8, []byte("efgh")), http.StatusConflict, "upload_lost")
	stored := f.stored(t, d.ID)
	assert.Equal(t, models.StaticDeployFailed, stored.State)
	assert.Equal(t, "upload_lost", stored.ErrorCode)
	requireError(t, f.put(t, d.ID, ticket, 4, 8, []byte("efgh")), http.StatusConflict, "upload_lost")
	requireError(t, f.finish(t, d.ID, ticket, hexSum([]byte("abcdefgh"))), http.StatusConflict, "upload_lost")
	st := decodeState(t, f.get(t, d.ID, ticket))
	assert.Equal(t, "failed", st["state"])
	assert.Equal(t, "upload_lost", st["error"].(map[string]any)["code"])
}

// A node that does not answer refuses the slice and changes nothing.
func TestSliceToANodeThatDoesNotAnswer(t *testing.T) {
	f := setup(t)
	d, ticket := f.open(t)
	require.Equal(t, http.StatusOK, f.put(t, d.ID, ticket, 0, 8, []byte("abcd")).Code)
	f.node.set(func(n *siteNode) { n.down = true })
	requireError(t, f.put(t, d.ID, ticket, 4, 8, []byte("efgh")), http.StatusServiceUnavailable, "node_unavailable")
	assert.Equal(t, models.StaticDeployUploading, f.stored(t, d.ID).State)
	assert.EqualValues(t, 4, decodeState(t, f.get(t, d.ID, ticket))["received_bytes"], "the record stands in for the node")
}

// A site turned off while its deploy uploads ends the deploy; its ticket
// says so.
func TestSliceForASiteTurnedOff(t *testing.T) {
	f := setup(t)
	d, ticket := f.open(t)
	require.Equal(t, http.StatusOK, f.put(t, d.ID, ticket, 0, 8, []byte("abcd")).Code)
	tx, err := f.db.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	_, err = repo.NewStaticDeployRepo(tx).FailRunning(t.Context(), f.domain.ID, staticsite.SiteRemovedCode, "off")
	require.NoError(t, err)
	require.NoError(t, repo.NewStaticSiteRepo(tx).Delete(t.Context(), f.domain.ID))
	require.NoError(t, tx.Commit())

	requireError(t, f.put(t, d.ID, ticket, 4, 8, []byte("efgh")), http.StatusConflict, "site_removed")
	requireError(t, f.finish(t, d.ID, ticket, hexSum([]byte("abcdefgh"))), http.StatusConflict, "site_removed")
}

// A domain removed before finish ends the deploy at finish.
func TestFinishForARemovedDomain(t *testing.T) {
	f := setup(t)
	d, ticket := f.open(t)
	require.Equal(t, http.StatusOK, f.put(t, d.ID, ticket, 0, 4, []byte("abcd")).Code)
	_, err := f.db.ExecContext(t.Context(), `UPDATE domains SET status='deleted' WHERE id=$1`, f.domain.ID)
	require.NoError(t, err)
	requireError(t, f.finish(t, d.ID, ticket, hexSum([]byte("abcd"))), http.StatusConflict, "site_removed")
	stored := f.stored(t, d.ID)
	assert.Equal(t, models.StaticDeployFailed, stored.State)
	assert.Equal(t, staticsite.SiteRemovedCode, stored.ErrorCode)
	assert.Nil(t, stored.FinishSeq)
}

// An archive is thousands of slices; the ticket routes' own per-address
// limit lets a busy upload through.
func TestTwoHundredSlicesInAMinute(t *testing.T) {
	f := setup(t)
	d, ticket := f.open(t)
	const slices = 200
	archive := bytes.Repeat([]byte("z"), slices)
	for i := range slices {
		rec := f.put(t, d.ID, ticket, int64(i), slices, archive[i:i+1])
		require.Equal(t, http.StatusOK, rec.Code, "slice %d: %s", i+1, rec.Body.String())
	}
	assert.Equal(t, archive, f.node.archive(f.stored(t, d.ID).StagingID))
}

// finish checks the upload is whole and the hash well formed, starts the
// deploy once, and answers the same call again the same way.
func TestFinish(t *testing.T) {
	f := setup(t)
	d, ticket := f.open(t)
	archive := []byte("abcdefgh")
	sum := hexSum(archive)

	requireError(t, f.finish(t, d.ID, ticket, sum), http.StatusConflict, "upload_incomplete")
	require.Equal(t, http.StatusOK, f.put(t, d.ID, ticket, 0, 8, archive[:4]).Code)
	requireError(t, f.finish(t, d.ID, ticket, sum), http.StatusConflict, "upload_incomplete")
	require.Equal(t, http.StatusOK, f.put(t, d.ID, ticket, 4, 8, archive[4:]).Code)

	for _, bad := range []string{"", "abc", sum[:63], sum + "0", strings.ToUpper(sum[:62]) + "zz"} {
		requireError(t, f.finish(t, d.ID, ticket, bad), http.StatusUnprocessableEntity, "invalid_sha256")
	}
	requireError(t, f.do(t, http.MethodPost, deployPath(d.ID)+"/finish", ticket, []byte("{"), nil), http.StatusBadRequest, "invalid_request_body")

	rec := f.finish(t, d.ID, ticket, sum)
	require.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())
	stored := f.stored(t, d.ID)
	assert.Equal(t, models.StaticDeployApplying, stored.State)
	assert.Equal(t, sum, hex.EncodeToString(stored.ArchiveSHA256))
	require.NotNil(t, stored.FinishSeq)

	rec = f.finish(t, d.ID, ticket, strings.ToUpper(sum))
	require.Equal(t, http.StatusAccepted, rec.Code, "the same hash again: %s", rec.Body.String())
	assert.Equal(t, *stored.FinishSeq, *f.stored(t, d.ID).FinishSeq, "a repeated finish keeps its place")
	requireError(t, f.finish(t, d.ID, ticket, hexSum([]byte("other"))), http.StatusConflict, "already_finished")

	// Once finish is accepted the ticket only reads.
	requireError(t, f.put(t, d.ID, ticket, 0, 8, archive[:4]), http.StatusUnauthorized, "ticket_expired")
	st := decodeState(t, f.get(t, d.ID, ticket))
	assert.Equal(t, "applying", st["state"])
}

// The state answer, the same shape for the ticket and the account.
func TestStateAnswer(t *testing.T) {
	f := setup(t)
	d, ticket := f.openWith(t, staticsite.OpenInput{
		Domain: &f.domain, Source: models.StaticDeploySourceSession, CreatedBy: f.userID, Note: "release 7",
	})
	_, err := f.db.ExecContext(t.Context(), `UPDATE static_deploys SET state='failed', error_code='config_invalid',
		error_message='unknown key "x"', error_line=3, files=2, bytes=90, skipped=1, notices='["a notice"]' WHERE id=$1`, d.ID)
	require.NoError(t, err)
	rec := f.get(t, d.ID, ticket)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.JSONEq(t, `{"data":{
		"id":"`+d.ID.String()+`","state":"failed","received_bytes":0,"total_bytes":0,
		"files":2,"bytes":90,"skipped":1,"notices":["a notice"],"note":"release 7",
		"error":{"code":"config_invalid","message":"unknown key \"x\"","line":3},
		"limits":{"archive_bytes":536870912,"extracted_bytes":2147483648,"entries":50000,"slice_bytes":16777216},
		"created_at":"`+d.CreatedAt.UTC().Format(time.RFC3339Nano)+`"}}`, rec.Body.String())

	other, otherTicket := f.open(t)
	assert.Nil(t, decodeState(t, f.get(t, other.ID, otherTicket))["error"], "no error is null")
}

// The ticket is in the opening answer only: never in a log line, an audit
// row or an error.
func TestTicketNeverLeaks(t *testing.T) {
	f := setup(t)
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previous) })

	d, ticket := f.open(t)
	other, _ := f.open(t)
	var answers bytes.Buffer
	record := func(rec *httptest.ResponseRecorder) { answers.Write(rec.Body.Bytes()) }
	record(f.put(t, d.ID, ticket, 0, 8, []byte("abcd")))
	record(f.put(t, d.ID, ticket, 6, 8, []byte("gh")))
	record(f.put(t, d.ID, ticket, 4, 8, []byte("efgh")))
	record(f.get(t, other.ID, ticket))
	record(f.get(t, d.ID, ticket))
	record(f.finish(t, d.ID, ticket, "nonsense"))
	record(f.finish(t, d.ID, ticket, hexSum([]byte("abcdefgh"))))
	record(f.finish(t, d.ID, ticket, hexSum([]byte("other"))))
	f.audit.Flush()

	var audits []string
	rows, err := f.db.QueryContext(t.Context(), `SELECT action, COALESCE(user_id::text, ''), COALESCE(details::text, '')
		FROM audit_logs WHERE resource_type='static_deploy' AND resource_id=$1`, d.ID.String())
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var action, user, details string
		require.NoError(t, rows.Scan(&action, &user, &details))
		audits = append(audits, action+" "+user+" "+details)
	}
	require.NoError(t, rows.Err())
	require.Len(t, audits, 1, "one finish was accepted: %v", audits)
	assert.True(t, strings.HasPrefix(audits[0], "update "+f.userID.String()), "finish is audited as the user who opened the deploy: %s", audits[0])

	hash := hex.EncodeToString(f.stored(t, d.ID).TicketHash)
	secret := strings.TrimPrefix(ticket, staticsite.TicketPrefix)
	for name, text := range map[string]string{"logs": logs.String(), "audit": strings.Join(audits, "\n"), "answers": answers.String()} {
		assert.NotContains(t, text, secret, name)
		assert.NotContains(t, text, hash, name)
	}
}
