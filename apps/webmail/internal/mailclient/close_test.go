package mailclient

import (
	"bufio"
	"context"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2/imapclient"
	"github.com/stretchr/testify/require"
)

// Session cleanup must not wait for a server that ignores LOGOUT or an
// outstanding command, otherwise one connection stalls the entire sweeper.
func TestMailClientCloseInterruptsStalledServer(t *testing.T) {
	for _, active := range []bool{false, true} {
		name := "idle"
		if active {
			name = "active command"
		}
		t.Run(name, func(t *testing.T) {
			clientConn, serverConn := net.Pipe()
			serverDone := make(chan struct{})
			commandStarted := make(chan struct{})
			go func() {
				defer close(serverDone)
				if _, err := serverConn.Write([]byte("* PREAUTH [CAPABILITY IMAP4rev1] ready\r\n")); err != nil {
					return
				}
				reader := bufio.NewScanner(serverConn)
				for reader.Scan() {
					if strings.Contains(reader.Text(), " LIST ") {
						close(commandStarted)
					}
				}
			}()
			t.Cleanup(func() {
				require.NoError(t, clientConn.Close())
				require.NoError(t, serverConn.Close())
				<-serverDone
			})
			mc := &MailClient{imap: imapclient.New(clientConn, nil)}
			require.NoError(t, mc.imap.WaitGreeting())
			events, unsubscribe := mc.Idle().Subscribe(1)
			defer unsubscribe()
			operationDone := make(chan error, 1)
			if active {
				go func() {
					_, err := mc.ListFolders(context.Background())
					operationDone <- err
				}()
				select {
				case <-commandStarted:
				case <-time.After(time.Second):
					t.Fatal("LIST did not reach the server")
				}
			}
			closed := make(chan error, 1)
			go func() { closed <- mc.Close() }()
			select {
			case err := <-closed:
				require.NoError(t, err)
			case <-time.After(time.Second):
				require.NoError(t, clientConn.Close())
				_ = <-closed
				t.Fatal("Close waited for the stalled IMAP server")
			}
			requireIdleChannelClosed(t, events, "Close")
			if active {
				select {
				case err := <-operationDone:
					require.Error(t, err)
				case <-time.After(time.Second):
					t.Fatal("Close did not interrupt LIST")
				}
			}
			require.NoError(t, mc.Close())
			_, err := mc.ListFolders(context.Background())
			require.ErrorContains(t, err, "mail client closed")
		})
	}
}

func TestMailClientCloseDuringReconnect(t *testing.T) {
	for _, lateSuccess := range []bool{false, true} {
		name := "cancel dial"
		if lateSuccess {
			name = "reject late connection"
		}
		t.Run(name, func(t *testing.T) {
			fixture := newTLSIdleFixture(t)
			roots, err := loadRootCAs(fixture.caFile)
			require.NoError(t, err)
			started := make(chan struct{})
			release := make(chan struct{})
			defer close(release)
			mc := &MailClient{cfg: Config{
				IMAPHost: fixture.host,
				IMAPPort: fixture.port,
				Username: idleTestUser,
				rootCAs:  roots,
				PasswordSource: func(ctx context.Context, _ func(string) error) error {
					close(started)
					if lateSuccess {
						<-release
						return nil
					}
					select {
					case <-ctx.Done():
						return ctx.Err()
					case <-release:
						return context.Canceled
					}
				},
			}}
			operationDone := make(chan error, 1)
			go func() {
				_, err := mc.ListFolders(context.Background())
				operationDone <- err
			}()
			select {
			case <-started:
			case <-time.After(time.Second):
				t.Fatal("reconnect did not reach password source")
			}
			closed := make(chan error, 1)
			go func() { closed <- mc.Close() }()
			select {
			case err := <-closed:
				require.NoError(t, err)
			case <-time.After(time.Second):
				t.Fatal("Close waited for reconnect")
			}
			if lateSuccess {
				release <- struct{}{}
			}
			select {
			case err := <-operationDone:
				require.Error(t, err)
			case <-time.After(time.Second):
				t.Fatal("reconnect did not end after Close")
			}
			mc.mu.Lock()
			require.Nil(t, mc.imap, "a reconnect must not repopulate a closed client")
			mc.mu.Unlock()
		})
	}
}
