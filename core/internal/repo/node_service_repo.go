package repo

import (
	"context"
	"database/sql"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

type NodeServiceRepo struct {
	db *sql.DB
}

func NewNodeServiceRepo(db *sql.DB) *NodeServiceRepo {
	return &NodeServiceRepo{db: db}
}

func scanNodeService(row interface {
	Scan(dest ...interface{}) error
}) (*models.NodeService, error) {
	s := &models.NodeService{}
	err := row.Scan(&s.ID, &s.NodeID, &s.ServiceType, &s.Engine, &s.Protocol, &s.Host, &s.Port, &s.RootPath, &s.ExtraConfig, &s.IsDefault, &s.CreatedAt, &s.UpdatedAt)
	return s, err
}

func (r *NodeServiceRepo) ListByNode(ctx context.Context, nodeID uuid.UUID) ([]models.NodeService, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT id, node_id, service_type, engine, protocol, host, port, root_path, extra_config, is_default, created_at, updated_at
		 FROM node_services WHERE node_id = $1 ORDER BY service_type, engine`, nodeID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck

	var services []models.NodeService
	for rows.Next() {
		s, err := scanNodeService(rows)
		if err != nil {
			return nil, err
		}
		services = append(services, *s)
	}
	return services, rows.Err()
}

func (r *NodeServiceRepo) ListDefaultsByNode(ctx context.Context, nodeID uuid.UUID) ([]models.NodeService, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT id, node_id, service_type, engine, protocol, host, port, root_path, extra_config, is_default, created_at, updated_at
		 FROM node_services WHERE node_id = $1 AND is_default = true ORDER BY service_type`, nodeID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck

	var services []models.NodeService
	for rows.Next() {
		s, err := scanNodeService(rows)
		if err != nil {
			return nil, err
		}
		services = append(services, *s)
	}
	return services, rows.Err()
}

func (r *NodeServiceRepo) FindByID(ctx context.Context, id uuid.UUID) (*models.NodeService, error) {
	row := r.db.QueryRowContext(ctx,
		`SELECT id, node_id, service_type, engine, protocol, host, port, root_path, extra_config, is_default, created_at, updated_at
		 FROM node_services WHERE id = $1`, id,
	)
	s, err := scanNodeService(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return s, err
}

func (r *NodeServiceRepo) Create(ctx context.Context, s *models.NodeService) error {
	return r.db.QueryRowContext(ctx,
		`INSERT INTO node_services (node_id, service_type, engine, protocol, host, port, root_path, extra_config, is_default)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		 RETURNING id, created_at, updated_at`,
		s.NodeID, s.ServiceType, s.Engine, s.Protocol, s.Host, s.Port, s.RootPath, s.ExtraConfig, s.IsDefault,
	).Scan(&s.ID, &s.CreatedAt, &s.UpdatedAt)
}

func (r *NodeServiceRepo) Update(ctx context.Context, s *models.NodeService) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE node_services SET service_type=$2, engine=$3, protocol=$4, host=$5, port=$6, root_path=$7, extra_config=$8, is_default=$9, updated_at=NOW()
		 WHERE id=$1`,
		s.ID, s.ServiceType, s.Engine, s.Protocol, s.Host, s.Port, s.RootPath, s.ExtraConfig, s.IsDefault,
	)
	return err
}

func (r *NodeServiceRepo) Delete(ctx context.Context, id uuid.UUID) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM node_services WHERE id = $1`, id)
	return err
}
