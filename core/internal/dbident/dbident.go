// Package dbident holds the naming rules for tenant databases and database
// users.
//
// Tenant databases share one MariaDB or PostgreSQL server per node or cluster,
// and the agent provisions them as the server superuser. A name is therefore
// an authority claim: whoever gets to name a database or a user gets GRANT ALL
// on it and can reset its password. The rules here keep tenant names out of
// the server's own namespace and, for names a tenant chooses, inside the
// account's own prefix. Uniqueness across accounts is enforced by the
// database_identifier_claims table, not here.
package dbident

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// ErrReserved marks a name the database server, the PostgreSQL HA stack, or
// the panel itself owns. No account may create or adopt one.
var ErrReserved = errors.New("reserved database identifier")

// reservedError carries a message fit for a form field and still matches
// ErrReserved under errors.Is.
type reservedError string

func (e reservedError) Error() string        { return string(e) }
func (e reservedError) Is(target error) bool { return target == ErrReserved }

// reservedNames are compared lowercased. Keep the per-engine lists in step
// with the agent; new names are checked against their union.
var reservedNames = map[string]map[string]struct{}{
	"mariadb": {
		// MariaDB/MySQL system schemas and accounts. "mysql" is also the
		// unix_socket superuser MariaDB 10.4+ creates next to root.
		"mysql":              {},
		"information_schema": {},
		"performance_schema": {},
		"sys":                {},
		"root":               {},
		"mariadb.sys":        {},
		"mysql.sys":          {},
		"mysql.session":      {},
		"mysql.infoschema":   {},
	},
	"postgresql": {
		// PostgreSQL system databases and roles.
		"postgres":  {},
		"template0": {},
		"template1": {},
		"public":    {},
		// Roles the PostgreSQL HA stack authenticates as.
		"replicator": {},
		"patroni":    {},
		"pgbouncer":  {},
	},
}

// reservedPrefix covers PostgreSQL's predefined roles (pg_monitor,
// pg_read_all_data, ...) and any it adds later.
const reservedPrefix = "pg_"

// sharedNameRe is the shape of the per-account shared database the app
// installer creates (see api/account sharedDBName). The name is derived from
// the account id, so a tenant who could choose it could take another
// account's shared database before that account first uses it.
var sharedNameRe = regexp.MustCompile(`^shared_[0-9a-f]{12}$`)

// shapeRe accepts identifiers that are safe unquoted on both engines: a
// leading letter, then letters, digits and underscore, two characters at
// least.
var shapeRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]+$`)

const (
	maxMariaDBLength    = 64 // MariaDB database names; user names are capped by the panel column (VARCHAR(64))
	maxPostgreSQLLength = 63 // NAMEDATALEN - 1; PostgreSQL truncates longer identifiers
)

// Reserved reports whether name belongs to either database server or the HA
// stack. The comparison ignores case.
func Reserved(name string) bool {
	return ReservedForEngine("", name)
}

// ReservedForEngine checks existing objects against their own server's
// namespace. An unknown engine is checked against both servers.
func ReservedForEngine(engine, name string) bool {
	engine = strings.ToLower(strings.TrimSpace(engine))
	return ReservedDatabaseForEngine(engine, name) ||
		(engine != "mysql" && engine != "mariadb" && strings.HasPrefix(strings.ToLower(name), reservedPrefix))
}

// ReservedDatabaseForEngine excludes PostgreSQL's pg_ role prefix: existing
// databases may use it without referring to a predefined role.
func ReservedDatabaseForEngine(engine, name string) bool {
	engine = strings.ToLower(strings.TrimSpace(engine))
	if engine == "mysql" {
		engine = "mariadb"
	}
	lower := strings.ToLower(name)
	for family, names := range reservedNames {
		if _, known := reservedNames[engine]; known && engine != family {
			continue
		}
		if _, ok := names[lower]; ok {
			return true
		}
	}
	return false
}

// Prefix returns the "<username>_" prefix every database and database user
// an account creates must carry. The username is lowercased and any character
// an unquoted SQL identifier cannot hold becomes an underscore. An empty
// username has no prefix. Prefixes that would make every name invalid or
// reserved get a leading "acct_".
func Prefix(username string) string {
	if username == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(username) + 1)
	for _, r := range strings.ToLower(username) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	b.WriteByte('_')
	prefix := b.String()
	if prefix[0] < 'a' || prefix[0] > 'z' || strings.HasPrefix(prefix, reservedPrefix) {
		prefix = "acct_" + prefix
	}
	return prefix
}

// MaxLength is the longest identifier the engine stores unchanged.
func MaxLength(engine string) int {
	switch strings.ToLower(strings.TrimSpace(engine)) {
	case "mariadb", "mysql":
		return maxMariaDBLength
	default:
		return maxPostgreSQLLength
	}
}

// Validate checks a database or database-user name against the identifier
// shape, the engine's length limit and the reserved names. It does not check
// the account prefix: imported cPanel names keep the source server's naming.
func Validate(engine, name string) error {
	if err := ValidateExistingDatabase(engine, name); err != nil {
		return err
	}
	if Reserved(name) {
		return reservedError(fmt.Sprintf("%q is reserved for the database server", name))
	}
	if sharedNameRe.MatchString(strings.ToLower(name)) {
		return reservedError(fmt.Sprintf("%q is reserved for panel-managed shared databases", name))
	}
	return nil
}

// ValidateExistingDatabase checks an already-owned database name. It permits
// names reserved only on the other engine, PostgreSQL's pg_ role prefix and
// panel-managed shared names. Callers must establish ownership separately.
func ValidateExistingDatabase(engine, name string) error {
	if !shapeRe.MatchString(name) {
		return errors.New("must start with a letter and contain only letters, digits, and underscore (at least 2 characters)")
	}
	if limit := MaxLength(engine); len(name) > limit {
		return fmt.Errorf("must be at most %d characters for %s", limit, engine)
	}
	if ReservedDatabaseForEngine(engine, name) {
		return reservedError(fmt.Sprintf("%q is reserved for the database server", name))
	}
	return nil
}

// ValidateOwned is Validate plus the account prefix rule for names a tenant
// chooses. The prefix match is exact: prefixes are lowercase.
func ValidateOwned(engine, prefix, name string) error {
	if err := Validate(engine, name); err != nil {
		return err
	}
	if prefix == "" || len(name) <= len(prefix) || !strings.HasPrefix(name, prefix) {
		return fmt.Errorf("must start with %q followed by at least one character", prefix)
	}
	return nil
}
