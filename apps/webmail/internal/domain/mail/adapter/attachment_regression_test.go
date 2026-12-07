package adapter

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	wmhttp "github.com/pidginhost/ph-panel/apps/webmail/internal/http"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/mailclient"
)

func TestAttachmentFetcherDiscoversMailboxOnColdSession(t *testing.T) {
	mc := newFakeMailClient()
	inbox := mc.seedInbox(t)
	mc.attachmentByUID[10] = fakeAttachment{part: 1, filename: "note.txt", body: []byte("notes")}
	f := newAttachmentFetcherWithClient(mc, newSlugMap())
	var got []byte
	err := f.StreamAttachment(context.Background(), uuid.New(), inbox, 42, 10, 1, func(meta mailclient.AttachmentMeta, body io.Reader) error {
		require.Equal(t, "note.txt", meta.Filename)
		var err error
		got, err = io.ReadAll(body)
		return err
	})
	require.NoError(t, err)
	require.Equal(t, "notes", string(got))
	require.Equal(t, []streamAttachmentCall{{folder: "INBOX", uidvalidity: 42, uid: 10, part: 1}}, mc.streamCalls)
}

func TestAttachmentFetcherMailboxDiscoveryFailure(t *testing.T) {
	mc := newFakeMailClient()
	inbox := mc.seedInbox(t)
	mc.listFoldersErr = errors.New("IMAP unavailable")
	f := newAttachmentFetcherWithClient(mc, newSlugMap())
	err := f.StreamAttachment(context.Background(), uuid.New(), inbox, 42, 10, 1, func(mailclient.AttachmentMeta, io.Reader) error {
		t.Fatal("callback ran after folder discovery failed")
		return nil
	})
	require.ErrorIs(t, err, mc.listFoldersErr)
	require.NotErrorIs(t, err, wmhttp.ErrAttachmentNotFound)
	require.Empty(t, mc.streamCalls)
}
