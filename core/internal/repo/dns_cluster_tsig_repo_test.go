package repo_test

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"regexp"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/crypto"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// The agent accepts only key names matching this pattern, at most 63 bytes.
var agentTSIGKeyName = regexp.MustCompile(`^phc-[0-9a-f]{32}-g[1-9][0-9]*$`)

func TestTSIGKeyName(t *testing.T) {
	id := uuid.MustParse("0123abcd-4567-89ef-0123-456789abcdef")
	tests := []struct {
		gen  int
		want string
	}{
		{1, "phc-0123abcd456789ef0123456789abcdef-g1"},
		{42, "phc-0123abcd456789ef0123456789abcdef-g42"},
	}
	for _, tt := range tests {
		got, err := repo.TSIGKeyName(id, tt.gen)
		require.NoError(t, err)
		assert.Equal(t, tt.want, got)
		assert.Regexp(t, agentTSIGKeyName, got)
		assert.LessOrEqual(t, len(got), 63)
	}
	for _, gen := range []int{0, -1} {
		_, err := repo.TSIGKeyName(id, gen)
		assert.Error(t, err, "generation %d", gen)
	}
}

func TestTSIGKeyPrintsNoSecret(t *testing.T) {
	secret := sha256.Sum256([]byte("phpanel TSIG print test fixture"))
	key := repo.TSIGKey{Name: "phc-0123abcd456789ef0123456789abcdef-g1", Secret: secret[:]}
	redacted := key.Name + " (secret redacted)"
	check := func(name, got, want string) {
		t.Helper()
		// Compare the whole output: byte-slice literals and escaped strings
		// can leak the secret without matching a raw, hex or base64 substring.
		if got != want {
			// Do not include potentially leaked secret bytes in test failures.
			t.Errorf("%s did not emit the expected redacted output", name)
		}
	}
	for name, value := range map[string]any{"value": key, "pointer": &key} {
		check("Sprint/"+name, fmt.Sprint(value), redacted)
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%x", "%X", "%q"} {
			check(verb+"/"+name, fmt.Sprintf(verb, value), redacted)
		}
	}

	var logged bytes.Buffer
	slog.New(slog.NewJSONHandler(&logged, &slog.HandlerOptions{
		ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
			if len(groups) == 0 && a.Key == slog.TimeKey {
				return slog.Attr{}
			}
			return a
		},
	})).Info("key", "key", key)
	check("slog", logged.String(), `{"level":"INFO","msg":"key","key":"`+redacted+`"}`+"\n")

	encoded, err := json.Marshal(struct{ Keys []repo.TSIGKey }{[]repo.TSIGKey{key}})
	require.NoError(t, err)
	check("JSON", string(encoded), `{"Keys":[{"name":"`+key.Name+`"}]}`)
}

func mustTSIGKeyName(t *testing.T, id uuid.UUID, gen int) string {
	t.Helper()
	name, err := repo.TSIGKeyName(id, gen)
	require.NoError(t, err)
	return name
}

func tsigDB(t *testing.T) *sql.DB {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// createTSIGNode adds a node and removes its keys before the node, since
// the keys restrict node deletion.
func createTSIGNode(t *testing.T, db *sql.DB) uuid.UUID {
	t.Helper()
	nodeID, cleanup := createTestNode(t, db)
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM dns_cluster_tsig_keys WHERE primary_node_id = $1`, nodeID)
		cleanup()
	})
	return nodeID
}

func TestDNSClusterTSIGRepo_EnsureCurrentCreatesSealedGenerationOne(t *testing.T) {
	db := tsigDB(t)
	nodeID := createTSIGNode(t, db)
	r := repo.NewDNSClusterTSIGRepo(testKeyring())

	key, err := r.EnsureCurrent(t.Context(), db, nodeID)
	require.NoError(t, err)
	assert.Equal(t, mustTSIGKeyName(t, nodeID, 1), key.Name)
	require.Len(t, key.Secret, 32)
	assert.False(t, bytes.Equal(key.Secret, make([]byte, 32)), "secret must be random, not zero")

	var stored []byte
	require.NoError(t, db.QueryRow(
		`SELECT secret_enc FROM dns_cluster_tsig_keys WHERE primary_node_id = $1 AND generation = 1`,
		nodeID).Scan(&stored))
	assert.False(t, bytes.Contains(stored, key.Secret), "stored ciphertext must not contain the secret")
	plain, err := testKeyring().Decrypt(stored)
	require.NoError(t, err)
	assert.Equal(t, key.Secret, plain)

	again, err := r.EnsureCurrent(t.Context(), db, nodeID)
	require.NoError(t, err)
	assert.Equal(t, key, again)
}

func TestDNSClusterTSIGRepo_EnsureCurrentReturnsHighestGeneration(t *testing.T) {
	db := tsigDB(t)
	nodeID := createTSIGNode(t, db)
	r := repo.NewDNSClusterTSIGRepo(testKeyring())

	_, err := r.EnsureCurrent(t.Context(), db, nodeID)
	require.NoError(t, err)
	secret2 := bytes.Repeat([]byte{7}, 32)
	sealed, err := testKeyring().Encrypt(secret2)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO dns_cluster_tsig_keys (primary_node_id, generation, secret_enc) VALUES ($1, 2, $2)`,
		nodeID, sealed)
	require.NoError(t, err)

	key, err := r.EnsureCurrent(t.Context(), db, nodeID)
	require.NoError(t, err)
	assert.Equal(t, mustTSIGKeyName(t, nodeID, 2), key.Name)
	assert.Equal(t, secret2, key.Secret)
}

func TestDNSClusterTSIGRepo_ConcurrentEnsureCurrentCreatesOneRow(t *testing.T) {
	db := tsigDB(t)
	nodeID := createTSIGNode(t, db)
	r := repo.NewDNSClusterTSIGRepo(testKeyring())

	const callers = 8
	keys := make([]repo.TSIGKey, callers)
	errs := make([]error, callers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range callers {
		wg.Go(func() {
			<-start
			tx, err := db.BeginTx(t.Context(), nil)
			if err != nil {
				errs[i] = err
				return
			}
			keys[i], errs[i] = r.EnsureCurrent(t.Context(), tx, nodeID)
			if errs[i] != nil {
				_ = tx.Rollback()
				return
			}
			errs[i] = tx.Commit()
		})
	}
	close(start)
	wg.Wait()

	for i := range callers {
		require.NoError(t, errs[i])
		assert.Equal(t, keys[0], keys[i])
	}
	var rows int
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM dns_cluster_tsig_keys WHERE primary_node_id = $1`,
		nodeID).Scan(&rows))
	assert.Equal(t, 1, rows)
}

func TestDNSClusterTSIGRepo_EnsureCurrentNeedsEncryptionKey(t *testing.T) {
	db := tsigDB(t)
	nodeID := createTSIGNode(t, db)
	unconfigured, err := crypto.NewKeyring("", "")
	require.NoError(t, err)

	_, err = repo.NewDNSClusterTSIGRepo(unconfigured).EnsureCurrent(t.Context(), db, nodeID)
	require.ErrorIs(t, err, repo.ErrTSIGEncryptionNotConfigured)
	var rows int
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM dns_cluster_tsig_keys WHERE primary_node_id = $1`,
		nodeID).Scan(&rows))
	assert.Zero(t, rows)
}
