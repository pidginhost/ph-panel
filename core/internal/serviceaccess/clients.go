package serviceaccess

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

type ClientInfo struct {
	models.ServiceClient
	AdditionalPlanIDs pq.StringArray             `json:"additional_plan_ids"`
	Credentials       []models.ServiceCredential `json:"credentials"`
}
type Management struct{ DB *sql.DB }

func (m Management) List(ctx context.Context) ([]ClientInfo, error) {
	clients := []ClientInfo{}
	rows, err := m.DB.QueryContext(ctx, "SELECT id,reseller_id,owner_id,node_id,plan_id,name,paused,removals_per_hour,site_removals_per_hour,created_at,updated_at,ARRAY(SELECT plan_id FROM service_client_plans WHERE client_id=service_clients.id ORDER BY plan_id) FROM service_clients ORDER BY name")
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck
	byID := map[uuid.UUID]int{}
	for rows.Next() {
		var c ClientInfo
		if err := rows.Scan(&c.ID, &c.ResellerID, &c.OwnerID, &c.NodeID, &c.PlanID, &c.Name, &c.Paused, &c.RemovalsPerHour, &c.SiteRemovalsPerHour, &c.CreatedAt, &c.UpdatedAt, &c.AdditionalPlanIDs); err != nil {
			return nil, err
		}
		c.Credentials = []models.ServiceCredential{}
		byID[c.ID] = len(clients)
		clients = append(clients, c)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	keys, err := m.DB.QueryContext(ctx, `SELECT id,client_id,last_four,allowed_cidrs,expires_at,revoked_at,last_used_at,created_at FROM service_credentials ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer keys.Close() //nolint:errcheck
	for keys.Next() {
		var k models.ServiceCredential
		if err := keys.Scan(&k.ID, &k.ClientID, &k.LastFour, &k.AllowedCIDRs, &k.ExpiresAt, &k.RevokedAt, &k.LastUsedAt, &k.CreatedAt); err != nil {
			return nil, err
		}
		if i, ok := byID[k.ClientID]; ok {
			clients[i].Credentials = append(clients[i].Credentials, k)
		}
	}
	return clients, keys.Err()
}
func (m Management) Create(ctx context.Context, name string, reseller, plan uuid.UUID) (*models.ServiceClient, error) {
	return m.create(ctx, name, &models.ServiceClient{ResellerID: reseller, PlanID: plan})
}

// CreateDirect is restricted to the owner's own plan and a named static node.
func (m Management) CreateDirect(ctx context.Context, name string, owner, node, plan uuid.UUID) (*models.ServiceClient, error) {
	return m.create(ctx, name, &models.ServiceClient{OwnerID: owner, NodeID: node, PlanID: plan})
}

func (m Management) create(ctx context.Context, name string, c *models.ServiceClient) (*models.ServiceClient, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 100 || strings.ContainsAny(name, "\r\n\x00") {
		return nil, Refusal("invalid_name")
	}
	c.Name = name
	if _, _, err := Allocation(ctx, m.DB, c); err != nil {
		return nil, err
	}
	if c.OwnerID != uuid.Nil {
		n, err := repo.NewNodeRepo(m.DB).FindByID(ctx, c.NodeID)
		if err != nil {
			return nil, err
		}
		if n == nil || n.NodeType != models.NodeTypeStatic || n.Status != models.NodeStatusActive || n.RevokedAt != nil {
			return nil, NoCapacity
		}
	}
	nullable := func(id uuid.UUID) uuid.NullUUID { return uuid.NullUUID{UUID: id, Valid: id != uuid.Nil} }
	err := m.DB.QueryRowContext(ctx, `INSERT INTO service_clients(name,reseller_id,owner_id,node_id,plan_id) VALUES($1,$2,$3,$4,$5)
 RETURNING id,removals_per_hour,site_removals_per_hour,created_at,updated_at`, name, nullable(c.ResellerID), nullable(c.OwnerID), nullable(c.NodeID), c.PlanID).Scan(&c.ID, &c.RemovalsPerHour, &c.SiteRemovalsPerHour, &c.CreatedAt, &c.UpdatedAt)
	var pe *pq.Error
	if errors.As(err, &pe) && pe.Code == "23505" {
		return nil, Refusal("client_exists")
	}
	return c, err
}

func (m Management) Update(ctx context.Context, id uuid.UUID, paused *bool, accounts, sites *int) error {
	if (paused == nil && accounts == nil && sites == nil) || (accounts != nil && *accounts < 1) || (sites != nil && *sites < 1) {
		return InvalidLimits
	}
	return m.DB.QueryRowContext(ctx, `UPDATE service_clients SET paused=COALESCE($2,paused),removals_per_hour=COALESCE($3,removals_per_hour),
 site_removals_per_hour=COALESCE($4,site_removals_per_hour),updated_at=now() WHERE id=$1 RETURNING id`, id, paused, accounts, sites).Scan(&id)
}
func (m Management) Delete(ctx context.Context, id uuid.UUID) error {
	err := m.DB.QueryRowContext(ctx, "DELETE FROM service_clients WHERE id=$1 RETURNING id", id).Scan(&id)
	var pe *pq.Error
	if errors.As(err, &pe) && pe.Code == "23503" {
		return Refusal("client_has_accounts")
	}
	return err
}
func (m Management) Issue(ctx context.Context, id uuid.UUID, allow []string, until *time.Time) (*models.ServiceCredential, string, error) {
	return repo.NewServiceClientRepo(m.DB).IssueCredential(ctx, id, allow, until)
}

// Revoke runs before any cleanup. Serializing on the credential prevents a
// concurrent issuance from escaping the incident window.
func (m Management) Revoke(ctx context.Context, id, key uuid.UUID, since *time.Time) error {
	if since != nil && since.After(time.Now()) {
		return Refusal("invalid_since")
	}
	tx, err := m.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer Rollback(tx)
	if err := tx.QueryRowContext(ctx, `UPDATE service_credentials SET revoked_at=COALESCE(revoked_at,now()) WHERE client_id=$1 AND id=$2 RETURNING id`, id, key).Scan(&key); err != nil {
		return err
	}
	if since != nil {
		_, err = tx.ExecContext(ctx, `UPDATE static_deploys SET ticket_hash=sha256(uuid_send(gen_random_uuid())),
  state='failed',error_code='cancelled',updated_at=now() WHERE created_at>=$2 AND
  (service_credential_id=$1 OR api_token_id IN(SELECT id FROM api_tokens WHERE service_credential_id=$1 AND created_at>=$2))
  AND (state IN('pending','uploading') OR (state='applying' AND claimed_by=''))`, key, *since)
		if err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, "DELETE FROM api_tokens WHERE service_credential_id=$1 AND created_at>=$2", key, *since); err != nil {
			return err
		}
	}
	return tx.Commit()
}
