package adapter

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The browser holds JSON numbers as doubles, so a key above 2^53 sent as a
// number comes back as its neighbour, and saving a row would change another
// one.
func TestIntegrationBigIntKeysSurviveTheBrowser(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration tests in short mode")
	}
	for _, f := range allAdapters(t) {
		t.Run(f.name, func(t *testing.T) {
			ctx := context.Background()
			a := f.create(t)
			t.Cleanup(func() { _ = a.Close() })
			db := "main"
			if f.hasDBs {
				db = uniqueDB(t)
				require.NoError(t, a.CreateDatabase(ctx, db, "", ""))
				t.Cleanup(func() { _ = a.DropDatabase(ctx, db) })
			}
			_, err := a.ExecuteQuery(ctx, db, "CREATE TABLE big (id BIGINT PRIMARY KEY, note VARCHAR(20))")
			require.NoError(t, err)
			_, err = a.ExecuteQuery(ctx, db, "INSERT INTO big VALUES (9007199254740992, 'a'), (9007199254740993, 'b'), (9007199254740994, 'c')")
			require.NoError(t, err)

			data, err := a.GetTableData(ctx, db, "big", TableDataOptions{Limit: 10, SortBy: "id"})
			require.NoError(t, err)
			require.Len(t, data.Rows, 3)
			// Decoding into any gives a float64, which is what the browser keeps.
			encoded, err := json.Marshal(data.Rows[1])
			require.NoError(t, err)
			var row map[string]any
			require.NoError(t, json.Unmarshal(encoded, &row))
			require.Equal(t, "b", row["note"])

			key := map[string]any{"id": row["id"]}
			require.NoError(t, a.UpdateRow(ctx, db, "big", key, map[string]any{"note": "edited"}))
			res, err := a.ExecuteQuery(ctx, db, "SELECT note FROM big ORDER BY id")
			require.NoError(t, err)
			assert.Equal(t, []map[string]any{{"note": "a"}, {"note": "edited"}, {"note": "c"}}, res.Rows)

			require.NoError(t, a.DeleteRows(ctx, db, "big", []map[string]any{key}))
			res, err = a.ExecuteQuery(ctx, db, "SELECT note FROM big ORDER BY id")
			require.NoError(t, err)
			assert.Equal(t, []map[string]any{{"note": "a"}, {"note": "c"}}, res.Rows)
		})
	}
}
