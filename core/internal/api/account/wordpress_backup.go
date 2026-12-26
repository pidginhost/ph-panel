package account

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

const maxWordPressBackups = 4
const wordPressBackupStartTimeout = time.Minute

var errWordPressBackupsBusy = errors.New("too many backups before WordPress updates are running")

// A slot includes startup. Requests arriving before the catalog transaction
// commits wait for its result without starting more jobs or holding connections.
type wordPressBackups struct {
	mu     sync.Mutex
	active map[uuid.UUID]*wordPressBackup
}

type wordPressBackup struct {
	ready chan struct{}
	id    uuid.UUID
	err   error
}

func (b *wordPressBackups) reserve(accountID uuid.UUID) (*wordPressBackup, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if job := b.active[accountID]; job != nil || len(b.active) >= maxWordPressBackups {
		return job, false
	}
	if b.active == nil {
		b.active = make(map[uuid.UUID]*wordPressBackup)
	}
	job := &wordPressBackup{ready: make(chan struct{})}
	b.active[accountID] = job
	return job, true
}

func (b *wordPressBackups) release(accountID uuid.UUID) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.active, accountID)
}

func (h *Handler) startWordPressBackup(ctx context.Context, accountID uuid.UUID) (uuid.UUID, error) {
	if h.jobs == nil {
		return uuid.Nil, errors.New("background jobs are not configured")
	}
	ctx, cancel := context.WithTimeout(ctx, wordPressBackupStartTimeout)
	defer cancel()
	job, owner := h.wpBackups.reserve(accountID)
	if job == nil {
		// A full panel can still follow a backup running on another replica.
		running, err := h.backups.FindRunning(ctx, accountID, time.Now().Add(-service.JobStaleAfter))
		if err != nil {
			return uuid.Nil, err
		}
		if running != nil {
			return running.ID, nil
		}
		return uuid.Nil, errWordPressBackupsBusy
	}
	if owner {
		err := h.jobs.Go(ctx, "wordpress_update_backup", service.AccountMigrationJobTimeout, func(jobCtx context.Context) {
			defer h.wpBackups.release(accountID)
			startCtx, stop := context.WithCancel(jobCtx)
			defer stop()
			detach := context.AfterFunc(ctx, stop)
			defer detach()
			_, err := h.backupSvc.RunTrackedBackup(jobCtx, startCtx, accountID, models.BackupRetentionDaily, func(id uuid.UUID) {
				job.id = id
				close(job.ready)
			})
			if err != nil {
				slog.WarnContext(jobCtx, "wp update: background backup failed", "account_id", accountID, "error", err)
				if job.id == uuid.Nil {
					job.err = err
					close(job.ready)
				}
			}
		})
		if err != nil {
			h.wpBackups.release(accountID)
			job.err = err
			close(job.ready)
		}
	}
	select {
	case <-job.ready:
		return job.id, job.err
	case <-ctx.Done():
		return uuid.Nil, ctx.Err()
	}
}
