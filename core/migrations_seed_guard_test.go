package core

import (
	"io/fs"
	"strings"
	"testing"
)

// A migration must never ship a usable login. Migration 000014 seeded
// `demo_reseller` and `demo_user` with a hardcoded bcrypt hash of the
// password "demo", both `status: active` and one of them holding the
// reseller role -- so every install, production included, came up with a
// working reseller account on a published password.
//
// The check reads the embedded FS rather than the source directory, so
// it covers exactly what ships in the binary.

func migrationWritesUsers(body []byte) bool {
	tokens := migrationSQLTokens(body)
	for i := 0; i < len(tokens); i++ {
		switch tokens[i] {
		case "insert", "merge":
			if i+1 < len(tokens) && tokens[i+1] == "into" && migrationTargetIsUsers(tokens, i+2) {
				return true
			}
		case "copy":
			targetEnd, users := migrationTarget(tokens, i+1)
			if !users {
				continue
			}
			for j := targetEnd; j < len(tokens); j++ {
				if tokens[j] == "from" {
					return true
				}
				if tokens[j] == "to" || tokens[j] == ";" {
					break
				}
			}
		}
	}
	return false
}

// The owner account is created by `phpanelctl create-owner` at install
// time with a generated password, never by a migration. Nothing else may
// insert a row into users.
func TestNoMigrationWritesUsers(t *testing.T) {
	entries, err := fs.ReadDir(MigrationsFS, "migrations")
	if err != nil {
		t.Fatalf("read migrations: %v", err)
	}
	if len(entries) == 0 {
		t.Fatal("no migrations found -- this test is not checking anything")
	}

	checked := 0
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".sql") {
			continue
		}
		body, err := fs.ReadFile(MigrationsFS, "migrations/"+name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		checked++
		if migrationWritesUsers(body) {
			t.Errorf("%s inserts or copies into users; accounts must be created deliberately by an operator, not seeded", name)
		}
	}
	if checked == 0 {
		t.Fatal("no .sql migrations were read -- this test is not checking anything")
	}
}

func TestMigrationWritesUsersRecognizesSupportedPostgresForms(t *testing.T) {
	tests := []struct {
		name string
		sql  string
		want bool
	}{
		{name: "different casing", sql: "InSeRt InTo UsErS (username) VALUES ('demo')", want: true},
		{name: "multi row values", sql: "INSERT INTO users (username) VALUES ('one'), ('two')", want: true},
		{name: "insert select", sql: "INSERT INTO users (username) SELECT username FROM legacy_users", want: true},
		{name: "copy from stdin", sql: "COPY users (username, password_hash) FROM STDIN;\ndemo\thash\n\\.", want: true},
		{name: "schema qualified insert", sql: "INSERT INTO public.users (username) VALUES ('demo')", want: true},
		{name: "quoted insert", sql: `INSERT INTO "users" (username) VALUES ('demo')`, want: true},
		{name: "comments between keywords", sql: "INSERT /* seed */ INTO users (username) VALUES ('demo')", want: true},
		{name: "merge", sql: "MERGE INTO users AS target USING legacy_users AS source ON false WHEN NOT MATCHED THEN INSERT DEFAULT VALUES", want: true},
		{name: "comment only", sql: "-- INSERT INTO users (username) VALUES ('demo')", want: false},
		{name: "string literal only", sql: "SELECT 'INSERT INTO users (username)'", want: false},
		{name: "copy out", sql: "COPY users (username) TO STDOUT", want: false},
		{name: "unrelated table", sql: "COPY user_imports (username) FROM STDIN", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := migrationWritesUsers([]byte(tt.sql)); got != tt.want {
				t.Fatalf("migrationWritesUsers() = %v, want %v", got, tt.want)
			}
		})
	}
}

func migrationTargetIsUsers(tokens []string, start int) bool {
	_, users := migrationTarget(tokens, start)
	return users
}

func migrationTarget(tokens []string, start int) (int, bool) {
	if start < len(tokens) && (tokens[start] == "only" || tokens[start] == "binary") {
		start++
	}
	if start >= len(tokens) || !migrationIdentifier(tokens[start]) {
		return start, false
	}
	target := tokens[start]
	end := start + 1
	for end+1 < len(tokens) && tokens[end] == "." && migrationIdentifier(tokens[end+1]) {
		target = tokens[end+1]
		end += 2
	}
	return end, target == "users"
}

func migrationIdentifier(token string) bool {
	if token == "" {
		return false
	}
	return token[0] == '_' || token[0] >= 'a' && token[0] <= 'z'
}

func migrationSQLTokens(body []byte) []string {
	var tokens []string
	for i := 0; i < len(body); {
		switch {
		case body[i] == '-' && i+1 < len(body) && body[i+1] == '-':
			i += 2
			for i < len(body) && body[i] != '\n' {
				i++
			}
		case body[i] == '/' && i+1 < len(body) && body[i+1] == '*':
			i = skipMigrationBlockComment(body, i+2)
		case body[i] == '\'':
			i = skipMigrationQuoted(body, i+1, '\'')
		case body[i] == '"':
			start := i + 1
			i = skipMigrationQuoted(body, start, '"')
			identifier := strings.ReplaceAll(string(body[start:i-1]), `""`, `"`)
			tokens = append(tokens, strings.ToLower(identifier))
		case body[i] == '$':
			if end, ok := skipMigrationDollarQuote(body, i); ok {
				i = end
			} else {
				i++
			}
		case body[i] == '.' || body[i] == '(' || body[i] == ')' || body[i] == ';':
			tokens = append(tokens, string(body[i]))
			i++
		case body[i] == '_' || body[i] >= 'A' && body[i] <= 'Z' || body[i] >= 'a' && body[i] <= 'z':
			start := i
			i++
			for i < len(body) && (body[i] == '_' || body[i] == '$' || body[i] >= 'A' && body[i] <= 'Z' || body[i] >= 'a' && body[i] <= 'z' || body[i] >= '0' && body[i] <= '9') {
				i++
			}
			tokens = append(tokens, strings.ToLower(string(body[start:i])))
		default:
			i++
		}
	}
	return tokens
}

func skipMigrationBlockComment(body []byte, start int) int {
	depth := 1
	for i := start; i < len(body); {
		switch {
		case body[i] == '/' && i+1 < len(body) && body[i+1] == '*':
			depth++
			i += 2
		case body[i] == '*' && i+1 < len(body) && body[i+1] == '/':
			depth--
			i += 2
			if depth == 0 {
				return i
			}
		default:
			i++
		}
	}
	return len(body)
}

func skipMigrationQuoted(body []byte, start int, quote byte) int {
	for i := start; i < len(body); i++ {
		if body[i] != quote {
			continue
		}
		if i+1 < len(body) && body[i+1] == quote {
			i++
			continue
		}
		return i + 1
	}
	return len(body)
}

func skipMigrationDollarQuote(body []byte, start int) (int, bool) {
	tagEnd := start + 1
	for tagEnd < len(body) && (body[tagEnd] == '_' || body[tagEnd] >= 'A' && body[tagEnd] <= 'Z' || body[tagEnd] >= 'a' && body[tagEnd] <= 'z' || tagEnd > start+1 && body[tagEnd] >= '0' && body[tagEnd] <= '9') {
		tagEnd++
	}
	if tagEnd >= len(body) || body[tagEnd] != '$' {
		return start, false
	}
	tag := body[start : tagEnd+1]
	if closeAt := strings.Index(string(body[tagEnd+1:]), string(tag)); closeAt >= 0 {
		return tagEnd + 1 + closeAt + len(tag), true
	}
	return len(body), true
}
