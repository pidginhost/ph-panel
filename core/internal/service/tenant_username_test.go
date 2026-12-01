package service

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestValidateTenantUsernameAcceptsAgentCharset(t *testing.T) {
	for _, name := range []string{
		"a",
		"bob",
		"a1",
		"acct-1234abcd",
		"jdoe_wp",
		"x" + strings.Repeat("y", 31),
	} {
		if err := ValidateTenantUsername(name); err != nil {
			t.Errorf("ValidateTenantUsername(%q) = %v, want nil", name, err)
		}
	}
}

func TestValidateTenantUsernameRejectsBadCharset(t *testing.T) {
	for _, name := range []string{
		"",
		"Bob",
		"1bob",
		"-bob",
		"bob!",
		"bo b",
		" bob",
		"bob\n",
		"bob.smith",
		"bøb",
		"x" + strings.Repeat("y", 32),
	} {
		err := ValidateTenantUsername(name)
		if !errors.Is(err, ErrInvalidTenantUsername) {
			t.Errorf("ValidateTenantUsername(%q) = %v, want ErrInvalidTenantUsername", name, err)
		}
	}
}

func TestValidateTenantUsernameRejectsReservedNames(t *testing.T) {
	names := append([]string{}, reservedTenantUsernameList...)
	names = append(names, "systemd-network", "systemd-timesync", "_apt", "_rspamd")
	for _, name := range names {
		err := ValidateTenantUsername(name)
		if !errors.Is(err, ErrInvalidTenantUsername) {
			t.Errorf("ValidateTenantUsername(%q) = %v, want ErrInvalidTenantUsername", name, err)
			continue
		}
		if !strings.Contains(err.Error(), "reserved") {
			t.Errorf("ValidateTenantUsername(%q) = %q, want it to say the name is reserved", name, err)
		}
	}
}

// The list mirrors the agent's reservedAccountNameList entry for entry. Both
// are kept sorted so a diff between the two files shows a drift at a glance.
func TestReservedTenantUsernameListIsSortedAndMirrorsAgent(t *testing.T) {
	if !slices.IsSorted(reservedTenantUsernameList) {
		t.Fatal("reservedTenantUsernameList must stay sorted")
	}
	for _, name := range []string{
		"root", "bin", "daemon", "nobody", "www-data", "nginx", "apache", "mysql",
		"mariadb", "postgres", "postfix", "dovecot", "vmail", "csm", "nsjail",
		"sshd", "sudo", "wheel", "shadow", "docker", "redis", "rspamd", "opendkim",
		"patroni", "pgbouncer", "haproxy", "keepalived", "etcd",
	} {
		if _, ok := reservedTenantUsernames[name]; !ok {
			t.Errorf("reserved list is missing %q", name)
		}
	}
}

func TestCreateAccountRejectsInvalidUsernameBeforeWriting(t *testing.T) {
	// A nil database proves the check runs before any query: reaching the
	// placer or the user insert would panic on the nil handle.
	svc := NewAccountService(nil, nil, nil)
	for _, name := range []string{"root", "www-data", "systemd-resolve", "Bad Name"} {
		_, _, err := svc.CreateAccount(t.Context(), CreateAccountInput{
			Username:   name,
			Email:      "x@example.test",
			Password:   "secret-password",
			ResellerID: uuid.New(),
		})
		if !errors.Is(err, ErrInvalidTenantUsername) {
			t.Errorf("CreateAccount(%q) = %v, want ErrInvalidTenantUsername", name, err)
		}
	}
}
