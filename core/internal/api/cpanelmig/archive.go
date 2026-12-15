package cpanelmig

import (
	"context"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/pidginhost/ph-panel/core/internal/cpanel"
	"github.com/pidginhost/ph-panel/core/internal/httputil"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// ArchiveOffset reports how much of the archive the node already holds, which
// is where an interrupted upload continues from.
// @Summary Read a cPanel migration's staged archive offset
// @Tags Migrations
// @Security BearerAuth
// @Produce json
// @Success 200 {object} httputil.JSONResponse
// @Router /cpanel-migrations/{id}/archive [get]
func (h *Handler) ArchiveOffset(w http.ResponseWriter, r *http.Request) {
	job, ok := h.job(w, r)
	if !ok {
		return
	}
	offset, err := h.svc.StagedArchiveOffset(r.Context(), job)
	if err != nil {
		respondMigrationError(w, err)
		return
	}
	httputil.RespondJSON(w, http.StatusOK, map[string]int64{
		"offset": offset,
		"total":  job.ArchiveBytes,
	})
}

// UploadArchive accepts one slice of an operator-supplied archive and forwards
// it to the destination node.
//
// The panel keeps none of it. The request body is streamed straight into the
// node's staging slot, so an archive larger than the panel's memory is not a
// special case, and a dropped upload resumes from what the node holds rather
// than from anything recorded here.
// @Summary Upload part of a cPanel migration archive
// @Tags Migrations
// @Security BearerAuth
// @Accept octet-stream
// @Produce json
// @Success 200 {object} httputil.JSONResponse
// @Router /cpanel-migrations/{id}/archive [post]
func (h *Handler) UploadArchive(w http.ResponseWriter, r *http.Request) {
	job, ok := h.job(w, r)
	if !ok {
		return
	}
	span, err := cpanel.ParseContentRange(r.Header.Get("Content-Range"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_content_range")
		return
	}
	// A header can parse and still describe a slice that cannot exist, such as
	// an end before its start. That is bad input, not a server fault.
	if err := span.Validate(); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_content_range")
		return
	}
	if r.ContentLength >= 0 && r.ContentLength != span.End-span.Start {
		httputil.RespondError(w, http.StatusBadRequest, "archive_range_length_mismatch")
		return
	}
	// Header timeouts do not bound a body that stops mid-range. Bound both the
	// socket read and the database/RPC work while this request holds the row.
	deadline := time.Now().Add(2 * time.Minute)
	if err := http.NewResponseController(w).SetReadDeadline(deadline); err != nil && !errors.Is(err, http.ErrNotSupported) {
		httputil.RespondError(w, http.StatusInternalServerError, "archive_upload_failed")
		return
	}
	ctx, cancel := context.WithDeadline(r.Context(), deadline)
	defer cancel()
	// Bounds the body to what the range declares, so a client cannot announce
	// a kilobyte and then stream until the node's disk is full.
	r.Body = http.MaxBytesReader(w, r.Body, span.End-span.Start)

	var slot string
	err = h.jobs.WithArchiveUpload(ctx, job.ID, func(current *models.CpanelMigration) error {
		var uploadErr error
		slot, uploadErr = h.svc.UploadArchiveRange(ctx, current, r.Body, span)
		return uploadErr
	})
	if err != nil {
		var tooLarge *http.MaxBytesError
		switch {
		case errors.As(err, &tooLarge):
			httputil.RespondError(w, http.StatusRequestEntityTooLarge, "archive_range_length_mismatch")
		case errors.Is(err, io.ErrUnexpectedEOF):
			httputil.RespondError(w, http.StatusBadRequest, "archive_range_length_mismatch")
		case errors.Is(err, repo.ErrCpanelMigrationUploadBusy):
			httputil.RespondError(w, http.StatusConflict, "archive_upload_busy")
		case errors.Is(err, cpanel.ErrArchiveTotalMismatch):
			httputil.RespondError(w, http.StatusConflict, "archive_total_mismatch")
		case errors.Is(err, cpanel.ErrArchiveUploadNotAccepted):
			httputil.RespondError(w, http.StatusConflict, "archive_upload_not_accepted")
		case errors.Is(err, cpanel.ErrArchiveRangeGap):
			// The client asks for the offset and re-sends from there. A plain
			// 400 would leave it guessing which part the node is missing.
			httputil.RespondError(w, http.StatusConflict, "archive_range_gap")
		default:
			respondMigrationError(w, err)
		}
		return
	}

	h.audit.Log(r, models.AuditUpdate, "cpanel_migration", job.ID.String(), map[string]string{
		"archive_range": r.Header.Get("Content-Range"),
	})
	httputil.RespondJSON(w, http.StatusOK, map[string]any{
		"staging_id": slot,
		"offset":     span.End,
		"total":      span.Total,
	})
}
