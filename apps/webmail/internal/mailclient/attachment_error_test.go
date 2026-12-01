package mailclient

import (
	"context"
	"io"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestStreamAttachmentDeletedMailboxIsNotFound(t *testing.T) {
	f := newFetchMessageFixture(t)
	uid := f.appendMessage([]byte(nestedAttachmentMessage))
	uv := f.uidValidity()
	require.NoError(t, f.user.Delete(f.mailbox))
	err := f.client.StreamAttachment(context.Background(), f.mailbox, uv, uid, 3, func(AttachmentMeta, io.Reader) error {
		t.Fatal("callback ran for a deleted mailbox")
		return nil
	})
	require.ErrorIs(t, err, ErrAttachmentNotFound)
}

func TestStreamAttachmentFailedSelectDoesNotBreakNextFetch(t *testing.T) {
	f := newFetchMessageFixture(t)
	uid := f.appendMessage([]byte(nestedAttachmentMessage))
	before, err := f.client.FetchMessage(context.Background(), f.mailbox, uid, false)
	require.NoError(t, err)

	err = f.client.StreamAttachment(context.Background(), "deleted", 42, uid, 3, func(AttachmentMeta, io.Reader) error {
		t.Fatal("callback ran for a missing mailbox")
		return nil
	})
	require.Error(t, err)
	// A rejected EXAMINE deselects INBOX on the server. The next read
	// must select it again instead of trusting the old cached selection.
	after, err := f.client.FetchMessage(context.Background(), f.mailbox, uid, false)
	require.NoError(t, err)
	require.Equal(t, before.Raw, after.Raw)
}
