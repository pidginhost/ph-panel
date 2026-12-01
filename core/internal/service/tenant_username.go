package service

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// ErrInvalidTenantUsername reports a tenant username the agent would refuse
// to create. Every account-creation path checks it before writing anything,
// so the panel never records a tenant no node can provision.
var ErrInvalidTenantUsername = errors.New("invalid tenant username")

// tenantUsernameRE is the agent's tenant charset (platform.ValidateUsername
// in phpanel-server-agent): a safe Unix account name that is also one path
// component, since it names the tenant's home directory.
var tenantUsernameRE = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)

// reservedTenantUsernameList mirrors the agent's reservedAccountNameList
// (internal/platform/validate.go in phpanel-server-agent): accounts and
// groups that ship with the supported distributions or with the services the
// agent installs. The agent runs as root, so a tenant named after one of them
// would have it lock, delete, or run jobs as a host account. Keep it sorted
// and identical to the agent's list.
var reservedTenantUsernameList = []string{
	"adm", "amavis", "apache", "audio", "avahi",
	"backup", "bin", "bind",
	"cdrom", "chrony", "clamav", "clamupdate", "crontab", "csm",
	"daemon", "dbus", "dialout", "dip", "disk", "dnsmasq", "docker", "dovecot", "dovenull",
	"etcd",
	"fax", "floppy", "ftp",
	"games", "gnats",
	"halt", "haproxy", "httpd",
	"input", "irc",
	"keepalived", "kmem", "knot", "kvm",
	"list", "lp", "lxd",
	"mail", "man", "mariadb", "memcache", "memcached", "messagebus", "mysql",
	"named", "netdev", "news", "nginx", "nobody", "nogroup", "nsjail", "ntp",
	"opendkim", "operator",
	"patroni", "pgbouncer", "plugdev", "polkitd", "postdrop", "postfix", "postgres", "proxy",
	"redis", "render", "root", "rpc", "rpcuser", "rspamd",
	"sasl", "sgx", "shadow", "shutdown", "spamd", "src", "ssh", "ssh_keys", "sshd",
	"ssl-cert", "staff", "statd", "sudo", "sync", "sys", "syslog",
	"tape", "tcpdump", "tss", "tty",
	"users", "utempter", "utmp", "uucp", "uuidd",
	"video", "vmail", "voice",
	"wheel", "www-data",
}

var reservedTenantUsernames = func() map[string]struct{} {
	set := make(map[string]struct{}, len(reservedTenantUsernameList))
	for _, name := range reservedTenantUsernameList {
		set[name] = struct{}{}
	}
	return set
}()

// reservedTenantUsernamePrefixes are the namespaces distributions allocate
// system accounts from: systemd's own, and Debian's underscore-prefixed
// package accounts (_apt, _chrony, ...). Mirrors the agent.
var reservedTenantUsernamePrefixes = []string{"systemd-", "_"}

// ValidateTenantUsername applies the agent's tenant username rules: its
// charset and length, and its reserved system names. Errors wrap
// ErrInvalidTenantUsername and are safe to show the operator.
func ValidateTenantUsername(username string) error {
	if !tenantUsernameRE.MatchString(username) {
		return fmt.Errorf("%w: use 1 to 32 characters from a-z, 0-9, _ and -, starting with a lowercase letter", ErrInvalidTenantUsername)
	}
	if _, ok := reservedTenantUsernames[username]; ok {
		return fmt.Errorf("%w: %q is reserved for a system account", ErrInvalidTenantUsername, username)
	}
	for _, prefix := range reservedTenantUsernamePrefixes {
		if strings.HasPrefix(username, prefix) {
			return fmt.Errorf("%w: names starting with %q are reserved for system accounts", ErrInvalidTenantUsername, prefix)
		}
	}
	return nil
}
