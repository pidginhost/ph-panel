package repo

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

var (
	ErrTooManyCredentials       = errors.New("two service credentials already active")
	ErrInvalidServiceCredential = errors.New("invalid service credential allowlist or expiry")
)

type ServiceClientRepo struct {
	db *sql.DB
}

func NewServiceClientRepo(db *sql.DB) *ServiceClientRepo {
	return &ServiceClientRepo{db: db}
}

func serviceNetworks(cidrs []string) ([]string, error) {
	if len(cidrs) == 0 {
		return nil, ErrInvalidServiceCredential
	}
	networks := make([]string, 0, len(cidrs))
	for _, item := range cidrs {
		item = strings.TrimSpace(item)
		if ip, err := netip.ParseAddr(item); err == nil && ip.Zone() == "" {
			ip = ip.Unmap()
			networks = append(networks, netip.PrefixFrom(ip, ip.BitLen()).String())
			continue
		}
		prefix, err := netip.ParsePrefix(item)
		if err != nil || prefix.Bits() == 0 || prefix.Addr().Is4In6() {
			return nil, ErrInvalidServiceCredential
		}
		networks = append(networks, prefix.Masked().String())
	}
	return networks, nil
}

// IssueCredential returns the plaintext once. Lock the client before counting so
// concurrent rotations cannot both take the last free slot.
func (r *ServiceClientRepo) IssueCredential(ctx context.Context, clientID uuid.UUID, cidrs []string, expiresAt *time.Time) (*models.ServiceCredential, string, error) {
	networks, err := serviceNetworks(cidrs)
	if err != nil {
		return nil, "", err
	}
	if expiresAt != nil && !expiresAt.After(time.Now()) {
		return nil, "", ErrInvalidServiceCredential
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, "", fmt.Errorf("begin service credential issuance: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	c := &models.ServiceCredential{AllowedCIDRs: networks, ExpiresAt: expiresAt}
	err = tx.QueryRowContext(ctx, `SELECT id FROM service_clients WHERE id=$1 FOR UPDATE`, clientID).Scan(&c.ClientID)
	if err != nil {
		return nil, "", fmt.Errorf("lock service client: %w", err)
	}
	var active int
	err = tx.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM service_credentials
		WHERE client_id = $1 AND revoked_at IS NULL
		  AND (expires_at IS NULL OR expires_at > NOW())`, clientID).Scan(&active)
	if err != nil {
		return nil, "", fmt.Errorf("count active service credentials: %w", err)
	}
	if active >= 2 {
		return nil, "", ErrTooManyCredentials
	}

	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return nil, "", fmt.Errorf("generate service credential: %w", err)
	}
	secret := "phsv_" + base64.RawURLEncoding.EncodeToString(raw[:])
	hash := sha256.Sum256([]byte(secret))
	c.LastFour = secret[len(secret)-4:]
	err = tx.QueryRowContext(ctx, `
		INSERT INTO service_credentials (client_id, token_hash, last_four, allowed_cidrs, expires_at)
		VALUES ($1, $2, $3, $4, $5) RETURNING id, created_at`,
		clientID, hash[:], c.LastFour, c.AllowedCIDRs, expiresAt).Scan(&c.ID, &c.CreatedAt)
	if err != nil {
		return nil, "", fmt.Errorf("insert service credential: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, "", fmt.Errorf("commit service credential: %w", err)
	}
	return c, secret, nil
}

// FindCredential reloads both records on every request so a revocation or
// pause takes effect without a cache invalidation step.
func (r *ServiceClientRepo) FindCredential(ctx context.Context, hash [32]byte) (*models.ServiceClient, *models.ServiceCredential, error) {
	var c models.ServiceClient
	var k models.ServiceCredential
	err := r.db.QueryRowContext(ctx, `
		SELECT c.id, c.reseller_id, c.owner_id, c.node_id, c.name, c.plan_id, c.paused, c.removals_per_hour,
		       c.site_removals_per_hour, c.created_at, c.updated_at, k.id, k.client_id,
		       k.last_four, k.allowed_cidrs, k.expires_at, k.revoked_at, k.last_used_at, k.created_at
		FROM service_credentials k
		JOIN service_clients c ON c.id = k.client_id
		JOIN users u ON u.status = 'active' AND (
            (u.id=c.reseller_id AND u.role='reseller') OR
            (u.id=c.owner_id AND u.role='owner'))
		WHERE k.token_hash = $1`, hash[:]).Scan(
		&c.ID, &c.ResellerID, &c.OwnerID, &c.NodeID, &c.Name, &c.PlanID, &c.Paused,
		&c.RemovalsPerHour, &c.SiteRemovalsPerHour, &c.CreatedAt, &c.UpdatedAt, &k.ID, &k.ClientID,
		&k.LastFour, &k.AllowedCIDRs, &k.ExpiresAt, &k.RevokedAt, &k.LastUsedAt, &k.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("look up service credential: %w", err)
	}
	return &c, &k, nil
}

func (r *ServiceClientRepo) MarkCredentialUsed(ctx context.Context, id uuid.UUID) error {
	_, err := r.db.ExecContext(ctx, `UPDATE service_credentials SET last_used_at=NOW() WHERE id=$1`, id)
	if err != nil {
		return fmt.Errorf("mark service credential used: %w", err)
	}
	return nil
}
