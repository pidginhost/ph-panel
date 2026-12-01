package mailclient

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2/imapclient"
	"github.com/stretchr/testify/require"
)

// A failed HTTP download cancels its fetch context before returning from
// the callback. Even a server that never finishes its literal must then
// release the session lock, with the closed connection detached for redial.
func TestStreamAttachmentCancellationInterruptsLiteralDrain(t *testing.T) {
	clientConn, serverConn := net.Pipe()
	t.Cleanup(func() { require.NoError(t, serverConn.Close()) })
	client := imapclient.New(clientConn, nil)
	t.Cleanup(func() { client.Close() }) //nolint:errcheck // cancellation already closes the client
	mc := &MailClient{imap: client}
	serverDone := make(chan error, 1)
	go func() {
		prefix := "Content-Type: application/octet-stream\r\nContent-Disposition: attachment; filename=file.bin\r\n\r\n" + strings.Repeat("x", 1024)
		serverDone <- serveUnfinishedAttachment(serverConn, prefix)
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	called := false
	err := mc.StreamAttachment(ctx, "INBOX", 42, 7, 1, func(_ AttachmentMeta, body io.Reader) error {
		called = true
		var prefix [16]byte
		if _, err := io.ReadFull(body, prefix[:]); err != nil {
			return err
		}
		cancel()
		return errors.New("download stopped")
	})
	require.True(t, called)
	require.ErrorIs(t, err, context.Canceled)
	require.Nil(t, mc.imap, "the canceled connection must be redialed on the next request")
	select {
	case err := <-serverDone:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("canceling the download did not close the IMAP connection")
	}
}

func TestStreamAttachmentParseFailureInterruptsLiteralDrain(t *testing.T) {
	clientConn, serverConn := net.Pipe()
	t.Cleanup(func() { require.NoError(t, serverConn.Close()) })
	client := imapclient.New(clientConn, nil)
	t.Cleanup(func() { client.Close() }) //nolint:errcheck // cancellation already closes the client
	mc := &MailClient{imap: client}
	serverDone := make(chan error, 1)
	go func() {
		prefix := "Content-Type: text/plain\r\nContent-Transfer-Encoding: x-bogus\r\n\r\n" + strings.Repeat("x", 1024)
		serverDone <- serveUnfinishedAttachment(serverConn, prefix)
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	called := false
	err := mc.StreamAttachment(ctx, "INBOX", 42, 7, 1, func(AttachmentMeta, io.Reader) error {
		called = true
		return errors.New("malformed MIME reached the download callback")
	})
	require.False(t, called)
	require.ErrorContains(t, err, "unsupported transfer encoding")
	require.NoError(t, ctx.Err(), "a parse error must stop FETCH without waiting for cancellation")
	require.Nil(t, mc.imap)
	require.NoError(t, <-serverDone)
}

func serveUnfinishedAttachment(conn net.Conn, prefix string) error {
	if _, err := io.WriteString(conn, "* PREAUTH [CAPABILITY IMAP4rev1] ready\r\n"); err != nil {
		return err
	}
	r := bufio.NewReader(conn)
	tag, err := readIMAPCommand(r, "EXAMINE")
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(conn, "* 1 EXISTS\r\n* OK [UIDVALIDITY 42] valid\r\n%s OK [READ-ONLY] selected\r\n", tag); err != nil {
		return err
	}
	if _, err := readIMAPCommand(r, "UID"); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(conn, "* 1 FETCH (UID 7 BODY[] {1048576}\r\n%s", prefix); err != nil {
		return err
	}
	// The literal is deliberately incomplete. Only closing the client
	// connection can unblock both this read and the FETCH drain.
	var probe [1]byte
	_, err = conn.Read(probe[:])
	if !errors.Is(err, io.EOF) {
		return fmt.Errorf("expected client disconnect, got %w", err)
	}
	return nil
}
