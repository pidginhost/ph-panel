package desktop

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/apps/db-manager/internal/adapter"
	"github.com/pidginhost/ph-panel/apps/db-manager/internal/testutil"
)

// An export holds text that site visitors typed. Every value must come back
// byte for byte, and none may run as a statement of its own. The database
// reports the stored bytes itself, so the comparison does not depend on how
// the adapters read values.
func TestExportImportKeepsStoredValues(t *testing.T) {
	texts := []string{
		`plain`, ``, `NULL`, `it's`, `''`, `\`, `C:\dir\`, `App\Models\User`, `\n is not a newline`, `"quoted"`,
		`hi\'); DELETE FROM victims; -- `,
		`hi'); DELETE FROM victims; -- `,
		"line one\r\nline two\n\ttabbed;\n", "ctrl-z \x1a end", "Bucure\u0219ti \U0001F600",
	}
	// The second column starts a statement if the first one leaves its quote open.
	const second = `; DELETE FROM victims; -- `
	binary := []byte{0x00, 0xff, 0x27, 0x5c, 0x0a, 0x0d, 0x1a, 0x3b, 0x80, 0x22}
	moment := time.Date(2026, 1, 2, 3, 4, 5, 678901000, time.UTC)

	mysqlDDL := "CREATE TABLE samples (id INT PRIMARY KEY, txt TEXT, other TEXT, bin BLOB, vbin VARBINARY(32), at DATETIME(6), ts TIMESTAMP(6) NULL, day DATE, clock TIME(6), bits BIT(10), num DECIMAL(20,5), big BIGINT, dbl DOUBLE, doc JSON)"
	mysqlDump := "SELECT id, HEX(txt) a, HEX(other) b, HEX(bin) c, HEX(vbin) d, CAST(at AS CHAR) e, CAST(ts AS CHAR) f, CAST(day AS CHAR) g, CAST(clock AS CHAR) h, HEX(bits) i, CAST(num AS CHAR) j, CAST(big AS CHAR) k, CAST(dbl AS CHAR) l, HEX(CAST(doc AS CHAR)) m FROM samples ORDER BY id"
	mysqlFill := "UPDATE samples SET bits = b'1000000111', clock = '-12:34:56.789', num = '12345678901234.56789', big = 9007199254740993, dbl = 0.1, doc = '{\"a\": \"x\\\\\\\\y\\'z\"}'"

	for _, tc := range []struct {
		name, ddl, fill, dump string
		noNUL                 bool // the engine cannot store NUL in text
		open                  func() (adapter.DatabaseAdapter, error)
	}{
		{name: "mysql", ddl: mysqlDDL, fill: mysqlFill, dump: mysqlDump, open: func() (adapter.DatabaseAdapter, error) {
			return adapter.NewMySQLAdapter(adapter.MySQLConfig{
				Host: envOr("TEST_MYSQL_HOST", "127.0.0.1"), Port: envIntOr("TEST_MYSQL_PORT", 3307),
				Username: envOr("TEST_MYSQL_USER", "root"), Password: envOr("TEST_MYSQL_PASS", "testpass"),
			})
		}},
		{name: "mariadb", ddl: mysqlDDL, fill: mysqlFill, dump: mysqlDump, open: func() (adapter.DatabaseAdapter, error) {
			return adapter.NewMySQLAdapter(adapter.MySQLConfig{
				Host: envOr("TEST_MARIA_HOST", "127.0.0.1"), Port: envIntOr("TEST_MARIA_PORT", 3308),
				Username: envOr("TEST_MARIA_USER", "root"), Password: envOr("TEST_MARIA_PASS", "testpass"),
			})
		}},
		{
			name: "postgresql", noNUL: true,
			ddl:  "CREATE TABLE samples (id INT PRIMARY KEY, txt TEXT, other TEXT, bin BYTEA, vbin BYTEA, at TIMESTAMP, ts TIMESTAMPTZ, day DATE, clock TIME, num NUMERIC, big BIGINT, dbl DOUBLE PRECISION, doc JSONB, tags TEXT[], ok BOOLEAN, uid UUID)",
			fill: `UPDATE samples SET clock = '12:34:56.789', num = 12345678901234.56789, big = 9007199254740993, dbl = 0.1, doc = '{"a": "x\\y''z"}', tags = ARRAY['a''b', 'c\d', 'e,f'], ok = true, uid = '6ba7b810-9dad-11d1-80b4-00c04fd430c8'`,
			dump: "SELECT id, encode(convert_to(txt, 'UTF8'), 'hex') a, encode(convert_to(other, 'UTF8'), 'hex') b, encode(bin, 'hex') c, encode(vbin, 'hex') d, at::text e, ts::text f, day::text g, clock::text h, num::text i, big::text j, dbl::text k, doc::text l, tags::text m, ok::text n, uid::text o FROM samples ORDER BY id",
			open: func() (adapter.DatabaseAdapter, error) {
				return adapter.NewPostgresAdapter(adapter.PostgresConfig{
					Host: envOr("TEST_PG_HOST", "127.0.0.1"), Port: envIntOr("TEST_PG_PORT", 5433),
					Username: envOr("TEST_PG_USER", "testuser"), Password: envOr("TEST_PG_PASS", "testpass"), SSLMode: "disable",
				})
			},
		},
		{
			name: "sqlite", noNUL: true,
			ddl:  "CREATE TABLE samples (id INTEGER PRIMARY KEY, txt TEXT, other TEXT, bin BLOB, vbin BLOB, at DATETIME, ts TIMESTAMP, day DATE, num REAL, big INTEGER)",
			fill: "UPDATE samples SET num = 0.1, big = 9007199254740993",
			dump: "SELECT id, hex(txt) a, hex(other) b, hex(bin) c, hex(vbin) d, CAST(at AS TEXT) e, CAST(ts AS TEXT) f, CAST(day AS TEXT) g, CAST(num AS TEXT) h, CAST(big AS TEXT) i FROM samples ORDER BY id",
			open: func() (adapter.DatabaseAdapter, error) { return adapter.NewSQLiteAdapter(t.TempDir() + "/values.db") },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if testing.Short() && tc.name != "sqlite" {
				t.Skip("skipping integration tests in short mode")
			}
			a, err := tc.open()
			testutil.RequireService(t, tc.name, err)
			t.Cleanup(func() { _ = a.Close() })
			ctx := context.Background()
			db := "main"
			if tc.name != "sqlite" {
				db = fmt.Sprintf("test_values_%d", time.Now().UnixNano())
				require.NoError(t, a.CreateDatabase(ctx, db, "", ""))
				t.Cleanup(func() { _ = a.DropDatabase(ctx, db) })
			}
			run := func(q string) *adapter.QueryResult {
				t.Helper()
				res, err := a.ExecuteQuery(ctx, db, q)
				require.NoError(t, err, q)
				return res
			}
			run("CREATE TABLE victims (id INTEGER PRIMARY KEY)")
			run("INSERT INTO victims VALUES (1)")
			run(tc.ddl)

			values := texts
			if !tc.noNUL {
				values = append(values, "nul \x00 end")
			}
			at := moment.Format("2006-01-02 15:04:05.999999")
			for i, txt := range values {
				require.NoError(t, a.InsertRow(ctx, db, "samples", map[string]any{
					"id": i, "txt": txt, "other": second, "bin": binary, "vbin": []byte{}, "at": at, "ts": at, "day": "2026-01-02",
				}))
			}
			require.NoError(t, a.InsertRow(ctx, db, "samples", map[string]any{"id": len(values)}))
			if tc.fill != "" {
				run(tc.fill)
			}
			before := run(tc.dump)

			var buf bytes.Buffer
			zw := zip.NewWriter(&buf)
			w, err := zw.Create("schema/samples.sql")
			require.NoError(t, err)
			ddl, err := a.GetTableDDL(ctx, db, "samples")
			require.NoError(t, err)
			_, err = w.Write([]byte(ddl + ";"))
			require.NoError(t, err)
			w, err = zw.Create("data/samples.sql")
			require.NoError(t, err)
			require.NoError(t, a.ExportTableSQL(ctx, db, "samples", w))
			require.NoError(t, zw.Close())
			run("DROP TABLE samples")

			svc := &DBService{ctx: ctx, adapter: a}
			_, err = svc.importDatabaseFromBytes(db, buf.Bytes(), false)
			require.NoError(t, err)

			assert.Equal(t, before.Rows, run(tc.dump).Rows)
			assert.Len(t, run("SELECT id FROM victims").Rows, 1, "stored text ran as a statement")
		})
	}
}
