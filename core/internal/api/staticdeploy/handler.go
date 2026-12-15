// Package staticdeploy serves the routes a deploy ticket opens: upload the
// archive of one static site deploy, finish it, and read its state. The
// ticket is the only credential these routes take; sessions and API tokens
// are refused here, and the ticket is refused everywhere else.
package staticdeploy

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/cpanel"
	"github.com/pidginhost/ph-panel/core/internal/httputil"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
	"github.com/pidginhost/ph-panel/core/internal/staticsite"
)

const (
	// requestsPerMinute is the routes' own limit per client address. An
	// archive is many slices, and a browser polls the state while the
	// site is applied.
	requestsPerMinute = 300
	// maxFinishBody is far more than {"sha256":"<64 hex>"} needs.
	maxFinishBody = 4 << 10
)

// sliceReadTime is how long a slice body may take to arrive; tests
// shorten it.
var sliceReadTime = staticsite.SliceReadTime

// Handler serves /api/static-deploys.
type Handler struct {
	deploys *staticsite.Deploys
	audit   *service.AuditLogger
	limiter *mw.IPRateLimiter
}

// NewHandler builds the ticket routes over deploys.
func NewHandler(deploys *staticsite.Deploys, audit *service.AuditLogger) *Handler {
	return &Handler{deploys: deploys, audit: audit, limiter: mw.NewIPRateLimiter(requestsPerMinute, time.Minute)}
}

// Routes mounts the ticket routes; mount them at /api/static-deploys.
func (h *Handler) Routes(r chi.Router) {
	r.Use(h.limiter.Middleware)
	r.Get("/{id}", h.State)
	r.Put("/{id}/archive", h.UploadArchive)
	r.Post("/{id}/finish", h.Finish)
}

// authorize returns the deploy of the URL when the request carries its
// ticket, and answers the request otherwise.
func (h *Handler) authorize(w http.ResponseWriter, r *http.Request, write bool) (*models.StaticDeploy, bool) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusUnauthorized, "invalid_ticket")
		return nil, false
	}
	dep, err := h.deploys.Authorize(r.Context(), id, bearer(r), write)
	if err != nil {
		respondError(w, r, err)
		return nil, false
	}
	return dep, true
}

func bearer(r *http.Request) string {
	value, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return ""
	}
	return strings.TrimSpace(value)
}

// State reports a deploy's state.
// @Summary Read the state of a static site deploy
// @Tags StaticDeploys
// @Security DeployTicket
// @Param id path string true "Deploy ID"
// @Produce json
// @Success 200 {object} httputil.JSONResponse
// @Router /static-deploys/{id} [get]
func (h *Handler) State(w http.ResponseWriter, r *http.Request) {
	dep, ok := h.authorize(w, r, false)
	if !ok {
		return
	}
	h.respondState(w, r, http.StatusOK, dep)
}

func (h *Handler) respondState(w http.ResponseWriter, r *http.Request, code int, dep *models.StaticDeploy) {
	st, err := h.deploys.State(r.Context(), dep)
	if err != nil {
		respondError(w, r, err)
		return
	}
	httputil.RespondJSON(w, code, st)
}

// UploadArchive takes one slice of the archive, at most 16 MiB, named by
// its Content-Range, and sends it to the node. A slice the node holds
// already is accepted again; a slice past what the node holds is refused
// with archive_range_gap, and the state then says where to go on.
// @Summary Upload a slice of a static site archive
// @Tags StaticDeploys
// @Security DeployTicket
// @Param id path string true "Deploy ID"
// @Accept octet-stream
// @Produce json
// @Success 200 {object} httputil.JSONResponse
// @Router /static-deploys/{id}/archive [put]
func (h *Handler) UploadArchive(w http.ResponseWriter, r *http.Request) {
	dep, ok := h.authorize(w, r, true)
	if !ok {
		return
	}
	span, err := cpanel.ParseContentRange(r.Header.Get("Content-Range"))
	if err != nil || span.Validate() != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_content_range")
		return
	}
	length := span.End - span.Start
	if r.ContentLength >= 0 && r.ContentLength != length && length <= staticsite.SliceBytes {
		httputil.RespondError(w, http.StatusBadRequest, "archive_range_length_mismatch")
		return
	}
	// Header timeouts do not bound a body that stops mid-slice. Only the
	// read is bounded here: the node's write has its own limit, so a slow
	// client is not taken for a slow node.
	conn := http.NewResponseController(w)
	if err := conn.SetReadDeadline(time.Now().Add(sliceReadTime(length))); err != nil && !errors.Is(err, http.ErrNotSupported) {
		httputil.RespondError(w, http.StatusInternalServerError, "archive_upload_failed")
		return
	}
	received, err := h.deploys.Upload(r.Context(), dep.ID, span, &timedBody{Reader: r.Body, conn: conn})
	if err != nil {
		respondError(w, r, err)
		return
	}
	httputil.RespondJSON(w, http.StatusOK, map[string]int64{"received_bytes": received, "total_bytes": span.Total})
}

// timedBody is a body whose read deadline ends with it, so that the write
// to the node never runs under it. net/http clears the deadline at that
// point too, for its own read of the connection, but does not promise to.
// A body given up before its end keeps the deadline, which then bounds
// what the server still reads of it.
type timedBody struct {
	io.Reader
	conn *http.ResponseController
}

func (b *timedBody) Read(p []byte) (int, error) {
	n, err := b.Reader.Read(p)
	if errors.Is(err, io.EOF) {
		if cerr := b.conn.SetReadDeadline(time.Time{}); cerr != nil && !errors.Is(cerr, http.ErrNotSupported) {
			slog.Warn("static deploy: clear the read deadline", "error", cerr)
		}
	}
	return n, err
}

// Finish starts the deploy once its archive is uploaded whole. sha256 is
// the archive's SHA-256 in hex; the node checks the archive against it.
// Sending the same hash again is answered the same way.
// @Summary Finish the upload of a static site deploy
// @Tags StaticDeploys
// @Security DeployTicket
// @Param id path string true "Deploy ID"
// @Accept json
// @Produce json
// @Success 202 {object} httputil.JSONResponse
// @Router /static-deploys/{id}/finish [post]
func (h *Handler) Finish(w http.ResponseWriter, r *http.Request) {
	// Read access: a finish repeated after its answer was lost must
	// still be answered, and Finish checks the rest.
	dep, ok := h.authorize(w, r, false)
	if !ok {
		return
	}
	var req struct {
		SHA256 string `json:"sha256"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxFinishBody)).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	sum, err := hex.DecodeString(req.SHA256)
	if err != nil || len(sum) != 32 {
		httputil.RespondError(w, http.StatusUnprocessableEntity, "invalid_sha256")
		return
	}
	started, err := h.deploys.Finish(r.Context(), dep.ID, sum)
	if err != nil {
		respondError(w, r, err)
		return
	}
	if started {
		h.auditFinish(r, dep)
	}
	current, err := h.deploys.Get(r.Context(), dep.ID)
	if err != nil {
		respondError(w, r, err)
		return
	}
	h.respondState(w, r, http.StatusAccepted, current)
}

// auditFinish records the finish as the user who opened the deploy: the
// ticket stands in for them.
func (h *Handler) auditFinish(r *http.Request, dep *models.StaticDeploy) {
	user, err := h.deploys.ActingUser(r.Context(), dep)
	if err != nil {
		slog.ErrorContext(r.Context(), "static deploy: no user to audit the finish as", "deploy_id", dep.ID, "error", err)
		return
	}
	h.audit.LogAs(r, user, models.RoleAccount, models.AuditUpdate, "static_deploy", dep.ID.String(), map[string]string{
		"domain_id": dep.DomainID.String(), "state": models.StaticDeployApplying,
		"total_bytes": strconv.FormatInt(dep.TotalBytes, 10),
	})
}

// endedCodes are the codes a deploy ends with before finish; each is its
// own answer.
var endedCodes = map[string]bool{
	staticsite.UploadLostCode:  true,
	staticsite.SiteRemovedCode: true,
	staticsite.CancelledCode:   true,
}

func respondError(w http.ResponseWriter, r *http.Request, err error) {
	var ended *staticsite.EndedError
	switch {
	case errors.Is(err, staticsite.ErrInvalidTicket), errors.Is(err, staticsite.ErrDeployNotFound):
		httputil.RespondError(w, http.StatusUnauthorized, "invalid_ticket")
	case errors.Is(err, staticsite.ErrTicketExpired):
		httputil.RespondError(w, http.StatusUnauthorized, "ticket_expired")
	case errors.Is(err, staticsite.ErrAccountSuspended):
		httputil.RespondError(w, http.StatusForbidden, "account_suspended")
	case errors.As(err, &ended):
		if !endedCodes[ended.Code] {
			httputil.RespondError(w, http.StatusUnauthorized, "ticket_expired")
			return
		}
		httputil.RespondError(w, http.StatusConflict, ended.Code)
	case errors.Is(err, repo.ErrUploadBusy):
		httputil.RespondError(w, http.StatusConflict, "upload_busy")
	case errors.Is(err, staticsite.ErrInvalidRange):
		httputil.RespondError(w, http.StatusBadRequest, "invalid_content_range")
	case errors.Is(err, staticsite.ErrSliceTooLarge):
		httputil.RespondError(w, http.StatusRequestEntityTooLarge, "slice_too_large")
	case errors.Is(err, staticsite.ErrArchiveTooLarge):
		httputil.RespondError(w, http.StatusRequestEntityTooLarge, "archive_too_large")
	case errors.Is(err, staticsite.ErrSliceLength):
		httputil.RespondError(w, http.StatusBadRequest, "archive_range_length_mismatch")
	case errors.Is(err, staticsite.ErrSliceTooSlow):
		httputil.RespondError(w, http.StatusRequestTimeout, "slice_too_slow")
	case errors.Is(err, staticsite.ErrArchiveRangeGap), errors.Is(err, cpanel.ErrArchiveRangeGap):
		httputil.RespondError(w, http.StatusConflict, "archive_range_gap")
	case errors.Is(err, staticsite.ErrArchiveTotalMismatch), errors.Is(err, cpanel.ErrArchiveTotalMismatch):
		httputil.RespondError(w, http.StatusConflict, "archive_total_mismatch")
	case errors.Is(err, staticsite.ErrUploadCapacity):
		w.Header().Set("Retry-After", strconv.Itoa(int(staticsite.UploadCapacityRetry.Seconds())))
		httputil.RespondError(w, http.StatusTooManyRequests, "too_many_uploads")
	case errors.Is(err, staticsite.ErrNodeUnavailable):
		httputil.RespondError(w, http.StatusServiceUnavailable, "node_unavailable")
	case errors.Is(err, staticsite.ErrNodeUnsupported):
		httputil.RespondError(w, http.StatusConflict, "node_unsupported")
	case errors.Is(err, staticsite.ErrNodeRefused):
		slog.WarnContext(r.Context(), "static deploy: node refused a slice", "error", err)
		httputil.RespondError(w, http.StatusBadGateway, "archive_upload_failed")
	case errors.Is(err, staticsite.ErrUploadIncomplete):
		httputil.RespondError(w, http.StatusConflict, "upload_incomplete")
	case errors.Is(err, staticsite.ErrInvalidSHA256):
		httputil.RespondError(w, http.StatusUnprocessableEntity, "invalid_sha256")
	case errors.Is(err, staticsite.ErrAlreadyFinished):
		httputil.RespondError(w, http.StatusConflict, "already_finished")
	default:
		slog.ErrorContext(r.Context(), "static deploy request failed", "path", r.URL.Path, "error", err)
		httputil.RespondError(w, http.StatusInternalServerError, "internal_error")
	}
}
