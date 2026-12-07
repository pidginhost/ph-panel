package repo

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

// ErrBootstrapTokenNotFound is returned when no pending token matches the
// supplied plaintext (either never issued, expired, or already consumed).
var ErrBootstrapTokenNotFound = errors.New("bootstrap token not found")

type BootstrapTokenRepo struct {
	db *sql.DB
}

func NewBootstrapTokenRepo(db *sql.DB) *BootstrapTokenRepo {
	return &BootstrapTokenRepo{db: db}
}

// Issue mints a new token for the given node. Any existing pending (not
// consumed, regardless of expiry) token for the node is deleted first so
// the partial unique index on (node_id) WHERE consumed_at IS NULL holds.
// Caller is responsible for distributing the plaintext token out-of-band.
func (r *BootstrapTokenRepo) Issue(ctx context.Context, nodeID uuid.UUID, plaintext string, ttl time.Duration) (*models.BootstrapToken, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx,
		`DELETE FROM bootstrap_tokens WHERE node_id = $1 AND consumed_at IS NULL`,
		nodeID,
	); err != nil {
		return nil, fmt.Errorf("delete prior pending tokens: %w", err)
	}

	hash := sha256.Sum256([]byte(plaintext))
	tok := &models.BootstrapToken{
		NodeID:    nodeID,
		TokenHash: hash[:],
		ExpiresAt: time.Now().Add(ttl),
	}
	err = tx.QueryRowContext(ctx,
		`INSERT INTO bootstrap_tokens (node_id, token_hash, expires_at)
		 VALUES ($1, $2, $3)
		 RETURNING id, created_at`,
		tok.NodeID, tok.TokenHash, tok.ExpiresAt,
	).Scan(&tok.ID, &tok.CreatedAt)
	if err != nil {
		return nil, fmt.Errorf("insert token: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return tok, nil
}

// Consume atomically validates that a plaintext token matches a pending
// (unconsumed, unexpired) row for the given node, marks it consumed, and
// returns the row. The UPDATE ... RETURNING pattern means two concurrent
// bootstrap attempts with the same token cannot both succeed.
func (r *BootstrapTokenRepo) Consume(ctx context.Context, nodeID uuid.UUID, plaintext string) (*models.BootstrapToken, error) {
	hash := sha256.Sum256([]byte(plaintext))
	tok := &models.BootstrapToken{}
	err := r.db.QueryRowContext(ctx,
		`UPDATE bootstrap_tokens
		 SET consumed_at = NOW()
		 WHERE node_id      = $1
		   AND token_hash   = $2
		   AND consumed_at IS NULL
		   AND expires_at   > NOW()
		 RETURNING id, node_id, token_hash, expires_at, consumed_at, created_at`,
		nodeID, hash[:],
	).Scan(&tok.ID, &tok.NodeID, &tok.TokenHash, &tok.ExpiresAt, &tok.ConsumedAt, &tok.CreatedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrBootstrapTokenNotFound
		}
		return nil, fmt.Errorf("consume token: %w", err)
	}
	return tok, nil
}

// GetPending returns the single unconsumed, unexpired token for a node, or
// ErrBootstrapTokenNotFound. Used by the admin UI / CLI to check whether a
// reissue is needed.
// FindByPlaintext locates a token row by its plaintext (hashed
// here on the way to the lookup). Used by the install-script
// endpoint to identify which node a curl request is for without
// requiring the operator to also supply the node id. Returns
// ErrBootstrapTokenNotFound when no row matches OR the row has
// already been consumed / expired — same opacity as Consume so
// callers can't enumerate token state.
func (r *BootstrapTokenRepo) FindByPlaintext(ctx context.Context, plaintext string) (*models.BootstrapToken, error) {
	hash := sha256.Sum256([]byte(plaintext))
	row := r.db.QueryRowContext(ctx,
		`SELECT id, node_id, token_hash, expires_at, consumed_at, created_at
		 FROM bootstrap_tokens WHERE token_hash = $1`,
		hash[:],
	)
	tok := &models.BootstrapToken{}
	err := row.Scan(&tok.ID, &tok.NodeID, &tok.TokenHash, &tok.ExpiresAt, &tok.ConsumedAt, &tok.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrBootstrapTokenNotFound
	}
	if err != nil {
		return nil, err
	}
	if tok.ConsumedAt != nil || time.Now().After(tok.ExpiresAt) {
		return nil, ErrBootstrapTokenNotFound
	}
	return tok, nil
}

func (r *BootstrapTokenRepo) GetPending(ctx context.Context, nodeID uuid.UUID) (*models.BootstrapToken, error) {
	tok := &models.BootstrapToken{}
	err := r.db.QueryRowContext(ctx,
		`SELECT id, node_id, token_hash, expires_at, consumed_at, created_at
		 FROM bootstrap_tokens
		 WHERE node_id     = $1
		   AND consumed_at IS NULL
		   AND expires_at  > NOW()`,
		nodeID,
	).Scan(&tok.ID, &tok.NodeID, &tok.TokenHash, &tok.ExpiresAt, &tok.ConsumedAt, &tok.CreatedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrBootstrapTokenNotFound
		}
		return nil, err
	}
	return tok, nil
}
