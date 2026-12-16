package repo

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

var (
	// ErrStaticActivationRunning reports that another version of the site is
	// being made live.
	ErrStaticActivationRunning = errors.New("an activation of the static site is running")
	// ErrStaticActivationLost reports that the caller no longer holds the
	// activation: its time passed, another took it over, or the site was
	// turned off. Whoever worked on it must stop.
	ErrStaticActivationLost = errors.New("static activation is no longer held")
)

// StaticActivationRepo stores which version of a site is being made live,
// or why the last one was not. Every write runs in a transaction that holds
// the domain's static_sites row. Times are compared with the clock, not with
// the start of the transaction, which may have waited for that row.
type StaticActivationRepo struct {
	db DBTX
}

func NewStaticActivationRepo(db DBTX) *StaticActivationRepo {
	return &StaticActivationRepo{db: db}
}

const staticActivationColumns = `domain_id, release_id, holder, running_until IS NOT NULL, error_code, error_message, error_line`

func scanStaticActivation(row rowScanner) (*models.StaticActivation, error) {
	var a models.StaticActivation
	if err := row.Scan(&a.DomainID, &a.Release, &a.Holder, &a.Running, &a.ErrorCode, &a.ErrorMessage, &a.ErrorLine); err != nil {
		return nil, err
	}
	return &a, nil
}

// Find returns the activation of the domain's site, or nil when there is
// none.
func (r *StaticActivationRepo) Find(ctx context.Context, domainID uuid.UUID) (*models.StaticActivation, error) {
	a, err := scanStaticActivation(r.db.QueryRowContext(ctx,
		`SELECT `+staticActivationColumns+` FROM static_activations WHERE domain_id=$1`, domainID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load static activation of %s: %w", domainID, err)
	}
	return a, nil
}

// Start records that holder makes release live and has limit to do it. It
// replaces an activation that failed or whose time passed; a running one
// gives ErrStaticActivationRunning.
func (r *StaticActivationRepo) Start(ctx context.Context, domainID, release, holder uuid.UUID, limit time.Duration) error {
	return r.write(ctx, "start", domainID, ErrStaticActivationRunning, `
		INSERT INTO static_activations AS a (domain_id, release_id, holder, running_until)
		VALUES ($1, $2, $3, clock_timestamp() + $4::interval)
		ON CONFLICT (domain_id) DO UPDATE SET
		    release_id = EXCLUDED.release_id, holder = EXCLUDED.holder, running_until = EXCLUDED.running_until,
		    error_code = '', error_message = '', error_line = 0
		WHERE a.running_until IS NULL OR a.running_until <= clock_timestamp()`,
		domainID, release, holder, intervalArg(limit))
}

// Extend gives holder limit from now, or ErrStaticActivationLost.
func (r *StaticActivationRepo) Extend(ctx context.Context, domainID, holder uuid.UUID, limit time.Duration) error {
	return r.write(ctx, "extend", domainID, ErrStaticActivationLost, `
		UPDATE static_activations SET running_until = clock_timestamp() + $3::interval
		WHERE domain_id=$1 AND holder=$2 AND running_until > clock_timestamp()`,
		domainID, holder, intervalArg(limit))
}

// Held returns ErrStaticActivationLost unless holder holds the activation.
func (r *StaticActivationRepo) Held(ctx context.Context, domainID, holder uuid.UUID) error {
	var held bool
	if err := r.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM static_activations
		WHERE domain_id=$1 AND holder=$2 AND running_until > clock_timestamp())`, domainID, holder).Scan(&held); err != nil {
		return fmt.Errorf("look up the static activation of %s: %w", domainID, err)
	}
	if !held {
		return ErrStaticActivationLost
	}
	return nil
}

// Finish ends holder's activation whose version is live.
func (r *StaticActivationRepo) Finish(ctx context.Context, domainID, holder uuid.UUID) error {
	return r.write(ctx, "finish", domainID, ErrStaticActivationLost, `
		DELETE FROM static_activations WHERE domain_id=$1 AND holder=$2 AND running_until > clock_timestamp()`,
		domainID, holder)
}

// Fail ends holder's activation with the reason, which needs a code.
func (r *StaticActivationRepo) Fail(ctx context.Context, domainID, holder uuid.UUID, why StaticDeployFailure) error {
	return r.write(ctx, "fail", domainID, ErrStaticActivationLost, `
		UPDATE static_activations SET running_until = NULL, error_code=$3, error_message=$4, error_line=$5
		WHERE domain_id=$1 AND holder=$2 AND running_until > clock_timestamp()`,
		domainID, holder, why.Code, why.Message, why.Line)
}

// ListLost returns the activations whose time passed before they ended, the
// oldest first.
func (r *StaticActivationRepo) ListLost(ctx context.Context) ([]models.StaticActivation, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT `+staticActivationColumns+` FROM static_activations
		WHERE running_until <= clock_timestamp() ORDER BY running_until`)
	if err != nil {
		return nil, fmt.Errorf("list lost static activations: %w", err)
	}
	defer rows.Close() //nolint:errcheck
	var out []models.StaticActivation
	for rows.Next() {
		a, err := scanStaticActivation(rows)
		if err != nil {
			return nil, fmt.Errorf("scan lost static activation: %w", err)
		}
		out = append(out, *a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list lost static activations: %w", err)
	}
	return out, nil
}

// TakeOver hands the activation that lost left to holder, or gives
// ErrStaticActivationLost when somebody else was first.
func (r *StaticActivationRepo) TakeOver(ctx context.Context, domainID, lost, holder uuid.UUID, limit time.Duration) error {
	return r.write(ctx, "take over", domainID, ErrStaticActivationLost, `
		UPDATE static_activations SET holder=$3, running_until = clock_timestamp() + $4::interval
		WHERE domain_id=$1 AND holder=$2 AND running_until <= clock_timestamp()`,
		domainID, lost, holder, intervalArg(limit))
}

// Drop removes holder's activation, whatever its time. One that is gone is
// not an error.
func (r *StaticActivationRepo) Drop(ctx context.Context, domainID, holder uuid.UUID) error {
	return r.write(ctx, "drop", domainID, nil,
		`DELETE FROM static_activations WHERE domain_id=$1 AND holder=$2`, domainID, holder)
}

// write runs a statement on one activation; none means that it changed no
// row.
func (r *StaticActivationRepo) write(ctx context.Context, what string, domainID uuid.UUID, none error, query string, args ...any) error {
	res, err := r.db.ExecContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("%s the static activation of %s: %w", what, domainID, err)
	}
	if none == nil {
		return nil
	}
	return requireOneRow(res, none)
}
