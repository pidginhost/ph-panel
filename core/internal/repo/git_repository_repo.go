package repo

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

type GitRepositoryRepo struct {
	db *sql.DB
}

func NewGitRepositoryRepo(db *sql.DB) *GitRepositoryRepo {
	return &GitRepositoryRepo{db: db}
}

const gitRepoColumns = `id, account_id, name, repo_path, clone_url, deploy_path,
	default_branch, last_commit, last_commit_message, last_commit_at, created_at, updated_at`

func scanGitRepository(row interface {
	Scan(dest ...interface{}) error
}) (*models.GitRepository, error) {
	g := &models.GitRepository{}
	err := row.Scan(&g.ID, &g.AccountID, &g.Name, &g.RepoPath, &g.CloneURL, &g.DeployPath,
		&g.DefaultBranch, &g.LastCommit, &g.LastCommitMessage, &g.LastCommitAt,
		&g.CreatedAt, &g.UpdatedAt)
	return g, err
}

func (r *GitRepositoryRepo) ListByAccount(ctx context.Context, accountID uuid.UUID) ([]models.GitRepository, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT `+gitRepoColumns+` FROM git_repositories WHERE account_id=$1 ORDER BY created_at`,
		accountID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck

	repos := []models.GitRepository{}
	for rows.Next() {
		g, err := scanGitRepository(rows)
		if err != nil {
			return nil, err
		}
		repos = append(repos, *g)
	}
	return repos, rows.Err()
}

func (r *GitRepositoryRepo) FindByID(ctx context.Context, id uuid.UUID) (*models.GitRepository, error) {
	g, err := scanGitRepository(r.db.QueryRowContext(ctx,
		`SELECT `+gitRepoColumns+` FROM git_repositories WHERE id=$1`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return g, err
}

func (r *GitRepositoryRepo) FindByAccountPath(ctx context.Context, accountID uuid.UUID, repoPath string) (*models.GitRepository, error) {
	g, err := scanGitRepository(r.db.QueryRowContext(ctx,
		`SELECT `+gitRepoColumns+` FROM git_repositories WHERE account_id=$1 AND repo_path=$2`,
		accountID, repoPath,
	))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return g, err
}

func (r *GitRepositoryRepo) CountByAccount(ctx context.Context, accountID uuid.UUID) (int, error) {
	var n int
	err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM git_repositories WHERE account_id=$1`, accountID).Scan(&n)
	return n, err
}

func (r *GitRepositoryRepo) Create(ctx context.Context, g *models.GitRepository) error {
	return r.db.QueryRowContext(ctx,
		`INSERT INTO git_repositories
		   (account_id, name, repo_path, clone_url, deploy_path, default_branch,
		    last_commit, last_commit_message, last_commit_at)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)
		 RETURNING id, created_at, updated_at`,
		g.AccountID, g.Name, g.RepoPath, g.CloneURL, g.DeployPath, g.DefaultBranch,
		g.LastCommit, g.LastCommitMessage, g.LastCommitAt,
	).Scan(&g.ID, &g.CreatedAt, &g.UpdatedAt)
}

// UpdateStatus persists the branch + last-commit fields reported by the
// agent after a create/pull/deploy.
func (r *GitRepositoryRepo) UpdateStatus(ctx context.Context, id uuid.UUID, branch, commit, message string, at *time.Time) error {
	res, err := r.db.ExecContext(ctx,
		`UPDATE git_repositories
		 SET default_branch=$2, last_commit=$3, last_commit_message=$4, last_commit_at=$5, updated_at=NOW()
		 WHERE id=$1`,
		id, branch, commit, message, at,
	)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// SetDeployPath records the deploy target chosen for a repository.
func (r *GitRepositoryRepo) SetDeployPath(ctx context.Context, id uuid.UUID, deployPath string) error {
	res, err := r.db.ExecContext(ctx,
		`UPDATE git_repositories SET deploy_path=$2, updated_at=NOW() WHERE id=$1`, id, deployPath)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (r *GitRepositoryRepo) Delete(ctx context.Context, id uuid.UUID) error {
	res, err := r.db.ExecContext(ctx, `DELETE FROM git_repositories WHERE id=$1`, id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return sql.ErrNoRows
	}
	return nil
}
