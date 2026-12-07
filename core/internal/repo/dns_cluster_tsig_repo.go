package repo

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strconv"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/crypto"
)

// ErrTSIGEncryptionNotConfigured means the panel has no ENCRYPTION_KEY, so
// it cannot store or read DNS transfer keys.
var ErrTSIGEncryptionNotConfigured = errors.New("dns transfer keys need ENCRYPTION_KEY")

// TSIGSecretBytes is the hmac-sha256 secret length the agent requires.
const TSIGSecretBytes = 32

// TSIGKey is a primary's transfer key in the form the agent receives it.
// Printing, logging or encoding it as JSON shows the name only.
type TSIGKey struct {
	Name   string
	Secret []byte
}

func (k TSIGKey) String() string { return k.Name + " (secret redacted)" }

// Format applies to every fmt verb, including %#v and %+v.
func (k TSIGKey) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, k.String()) }

func (k TSIGKey) LogValue() slog.Value { return slog.StringValue(k.String()) }

// MarshalJSON encodes the name only, so no response or dump carries the secret.
func (k TSIGKey) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Name string `json:"name"`
	}{k.Name})
}

// TSIGKeyName names a primary's key generation the way the agent expects:
// phc-<node uuid hex>-g<generation>. Generations start at 1.
func TSIGKeyName(primary uuid.UUID, gen int) (string, error) {
	if gen < 1 {
		return "", fmt.Errorf("dns transfer key generation %d for node %s is below 1", gen, primary)
	}
	return "phc-" + hex.EncodeToString(primary[:]) + "-g" + strconv.Itoa(gen), nil
}

// DNSClusterTSIGRepo stores each DNS primary's transfer keys sealed with
// the panel keyring.
type DNSClusterTSIGRepo struct {
	keyring *crypto.Keyring
}

func NewDNSClusterTSIGRepo(keyring *crypto.Keyring) *DNSClusterTSIGRepo {
	return &DNSClusterTSIGRepo{keyring: keyring}
}

// EnsureCurrent returns the primary's highest key generation, creating
// generation 1 with a random secret when the primary has none. Concurrent
// callers agree on one key: a losing insert does nothing and re-reads the
// winner's row once its transaction commits.
func (r *DNSClusterTSIGRepo) EnsureCurrent(ctx context.Context, tx DBTX, primaryNodeID uuid.UUID) (TSIGKey, error) {
	if !r.keyring.Configured() {
		return TSIGKey{}, ErrTSIGEncryptionNotConfigured
	}
	key, err := r.current(ctx, tx, primaryNodeID)
	if !errors.Is(err, sql.ErrNoRows) {
		return key, err
	}

	secret := make([]byte, TSIGSecretBytes)
	if _, err := rand.Read(secret); err != nil {
		return TSIGKey{}, fmt.Errorf("generate dns transfer key for node %s: %w", primaryNodeID, err)
	}
	sealed, err := r.keyring.Encrypt(secret)
	if err != nil {
		return TSIGKey{}, fmt.Errorf("seal dns transfer key for node %s: %w", primaryNodeID, err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO dns_cluster_tsig_keys (primary_node_id, generation, secret_enc)
		 VALUES ($1, 1, $2) ON CONFLICT (primary_node_id, generation) DO NOTHING`,
		primaryNodeID, sealed); err != nil {
		return TSIGKey{}, fmt.Errorf("create dns transfer key for node %s: %w", primaryNodeID, err)
	}
	return r.current(ctx, tx, primaryNodeID)
}

func (r *DNSClusterTSIGRepo) current(ctx context.Context, tx DBTX, primaryNodeID uuid.UUID) (TSIGKey, error) {
	var (
		gen    int
		sealed []byte
	)
	err := tx.QueryRowContext(ctx,
		`SELECT generation, secret_enc FROM dns_cluster_tsig_keys
		 WHERE primary_node_id = $1 ORDER BY generation DESC LIMIT 1`,
		primaryNodeID).Scan(&gen, &sealed)
	if err != nil {
		return TSIGKey{}, fmt.Errorf("read dns transfer key for node %s: %w", primaryNodeID, err)
	}
	name, err := TSIGKeyName(primaryNodeID, gen)
	if err != nil {
		return TSIGKey{}, err
	}
	secret, err := r.keyring.Decrypt(sealed)
	if err != nil {
		return TSIGKey{}, fmt.Errorf("open dns transfer key %s: %w", name, err)
	}
	return TSIGKey{Name: name, Secret: secret}, nil
}
