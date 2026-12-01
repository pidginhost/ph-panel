package session

import (
	"strings"
	"testing"
)

// A mailbox whose login is suspended has no live session. The panel's
// trigger deletes its sessions when the suspension starts; the query keeps a
// session left over by any other path from being served.
func TestLiveSessionsExcludeLoginSuspendedMailboxes(t *testing.T) {
	for _, fragment := range []string{"e.status = 'active'", "NOT e.login_suspended", "d.status = 'active'", "a.status = 'active'"} {
		if !strings.Contains(liveSessions, fragment) {
			t.Fatalf("liveSessions does not scope %s: %s", fragment, liveSessions)
		}
	}
}
