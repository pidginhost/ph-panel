package crypto

import (
	"database/sql"
	"os"
	"testing"

	_ "github.com/lib/pq"
)

// Every bytea column named like ciphertext must be in the rotation plan,
// or the rotation leaves it under the old key and it becomes unreadable
// once ENCRYPTION_KEY_PREVIOUS is dropped. The migrated schema, not a
// list kept by hand, is the source of truth here.
func TestRotationPlanCoversEveryEncryptedColumn(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		dbURL = "postgres://phpanel:phpanel@localhost:5432/phpanel?sslmode=disable"
	}
	db, err := sql.Open("postgres", dbURL)
	if err != nil {
		t.Skipf("skipping: %v", err)
	}
	defer db.Close() //nolint:errcheck
	if err := db.Ping(); err != nil {
		t.Skipf("skipping: postgres not available: %v", err)
	}

	// Columns that look encrypted but are not sealed with ENCRYPTION_KEY.
	notPanelKeyed := map[string]string{
		"webmail_user_openpgp_key.privkey_ciphertext": "wrapped in the browser with a key the panel never holds",
	}

	planned := map[string]bool{}
	for _, table := range RotationPlan() {
		planned[table.name+"."+table.encColumn] = true
	}

	rows, err := db.QueryContext(t.Context(), `
		SELECT table_name, column_name
		  FROM information_schema.columns
		 WHERE table_schema = current_schema()
		   AND data_type = 'bytea'
		   AND (column_name LIKE '%\_enc' OR column_name LIKE '%\_encrypted' OR column_name LIKE '%\_ciphertext')
		 ORDER BY table_name, column_name`)
	if err != nil {
		t.Fatalf("list encrypted columns: %v", err)
	}
	defer rows.Close() //nolint:errcheck
	var seen int
	for rows.Next() {
		var table, column string
		if err := rows.Scan(&table, &column); err != nil {
			t.Fatalf("scan: %v", err)
		}
		seen++
		key := table + "." + column
		if _, excluded := notPanelKeyed[key]; excluded {
			continue
		}
		if !planned[key] {
			t.Errorf("%s holds ciphertext but is not in RotationPlan", key)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows: %v", err)
	}
	if seen == 0 {
		t.Fatal("found no encrypted columns; is the test database migrated?")
	}
}
