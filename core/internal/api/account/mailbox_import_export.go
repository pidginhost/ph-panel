package account

import (
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"

	"github.com/pidginhost/phpanel/core/internal/httputil"
	mw "github.com/pidginhost/phpanel/core/internal/middleware"
	"github.com/pidginhost/phpanel/core/internal/models"
)

const (
	accountMailboxArchiveLimitBytes = int64(512 * 1024 * 1024)
	accountMailboxArchiveChunkBytes = 64 * 1024
)

var errMailboxImportFileMissing = errors.New("mailbox import file missing")

func (h *Handler) ExportMailbox(w http.ResponseWriter, r *http.Request) {
	email, ok := h.accountEmailFromParam(w, r)
	if !ok {
		return
	}
	address, ok := h.mailboxAddress(w, r, email)
	if !ok {
		return
	}

	h.withMailClient(w, r, 5*time.Minute, func(ctx context.Context, mail agentv1.MailServiceClient, _ string) error {
		stream, err := mail.ExportMailbox(ctx, &agentv1.ExportMailboxRequest{Address: address})
		if err != nil {
			return err
		}
		first, err := stream.Recv()
		if err != nil {
			return err
		}

		w.Header().Set("Content-Type", "application/gzip")
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{
			"filename": mailboxArchiveFilename(address),
		}))
		w.WriteHeader(http.StatusOK)
		if len(first.GetData()) > 0 {
			if _, err := w.Write(first.GetData()); err != nil {
				return err
			}
		}
		for {
			chunk, err := stream.Recv()
			if errors.Is(err, io.EOF) {
				return nil
			}
			if err != nil {
				return err
			}
			if len(chunk.GetData()) == 0 {
				continue
			}
			if _, err := w.Write(chunk.GetData()); err != nil {
				return err
			}
		}
	})
}

func (h *Handler) ImportMailbox(w http.ResponseWriter, r *http.Request) {
	email, ok := h.accountEmailFromParam(w, r)
	if !ok {
		return
	}
	address, ok := h.mailboxAddress(w, r, email)
	if !ok {
		return
	}
	archive, ok := readMailboxImportArchive(w, r)
	if !ok {
		return
	}
	defer archive.Close() //nolint:errcheck

	h.withMailClient(w, r, 5*time.Minute, func(ctx context.Context, mail agentv1.MailServiceClient, _ string) error {
		stream, err := mail.ImportMailbox(ctx)
		if err != nil {
			return err
		}
		if err := stream.Send(&agentv1.ImportMailboxRequest{
			Payload: &agentv1.ImportMailboxRequest_Metadata{
				Metadata: &agentv1.ImportMailboxMetadata{
					Address:  address,
					Filename: archive.filename,
				},
			},
		}); err != nil {
			return err
		}

		buf := make([]byte, accountMailboxArchiveChunkBytes)
		for {
			n, readErr := archive.file.Read(buf)
			if n > 0 {
				data := make([]byte, n)
				copy(data, buf[:n])
				if err := stream.Send(&agentv1.ImportMailboxRequest{
					Payload: &agentv1.ImportMailboxRequest_Data{Data: data},
				}); err != nil {
					return err
				}
			}
			if errors.Is(readErr, io.EOF) {
				break
			}
			if readErr != nil {
				return readErr
			}
		}

		resp, err := stream.CloseAndRecv()
		if err != nil {
			return err
		}
		httputil.RespondJSON(w, http.StatusOK, map[string]interface{}{
			"success":        resp.Success,
			"message":        resp.Message,
			"bytes_imported": resp.BytesImported,
		})
		return nil
	})
}

func (h *Handler) withMailClient(w http.ResponseWriter, r *http.Request, timeout time.Duration, fn func(ctx context.Context, mail agentv1.MailServiceClient, tenantID string) error) {
	if h.applyPusher == nil {
		httputil.RespondError(w, http.StatusServiceUnavailable, "agent_dialer_not_configured")
		return
	}
	nodeIDStr, tenantID, _, ok := h.resolveTenantNode(w, r)
	if !ok {
		return
	}
	nodeID, err := uuid.Parse(nodeIDStr)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "invalid_node_id")
		return
	}
	client, err := h.applyPusher.FilesClient(r.Context(), nodeID)
	if err != nil {
		httputil.RespondError(w, http.StatusBadGateway, "agent_dial_failed")
		return
	}
	defer func() { _ = client.Close() }()

	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	if err := fn(ctx, client.Mail(), tenantID); err != nil {
		respondAgentCallFailed(w, r, err)
		return
	}
}

func (h *Handler) accountEmailFromParam(w http.ResponseWriter, r *http.Request) (*models.EmailAccount, bool) {
	accountID := mw.AccountIDFromCtx(r.Context())
	emailID, err := uuid.Parse(chi.URLParam(r, "emailID"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_email_id")
		return nil, false
	}
	email, err := h.emails.FindByID(r.Context(), emailID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "email_lookup_failed")
		return nil, false
	}
	if email == nil || email.AccountID != accountID || email.Status == models.EmailStatusDeleted {
		httputil.RespondError(w, http.StatusNotFound, "email_account_not_found")
		return nil, false
	}
	if _, ok := h.accountDomainByID(w, r, email.DomainID); !ok {
		return nil, false
	}
	return email, true
}

func (h *Handler) mailboxAddress(w http.ResponseWriter, r *http.Request, email *models.EmailAccount) (string, bool) {
	local := strings.TrimSpace(email.LocalPart)
	domain := strings.TrimSpace(email.DomainName)
	if domain == "" {
		d, err := h.domains.FindByID(r.Context(), email.DomainID)
		if err != nil {
			httputil.RespondError(w, http.StatusInternalServerError, "domain_lookup_failed")
			return "", false
		}
		if d == nil || d.Status == models.DomainStatusDeleted {
			httputil.RespondError(w, http.StatusNotFound, "email_account_not_found")
			return "", false
		}
		domain = strings.TrimSpace(d.Name)
	}
	if local == "" || domain == "" {
		httputil.RespondError(w, http.StatusInternalServerError, "email_address_incomplete")
		return "", false
	}
	return local + "@" + domain, true
}

type mailboxImportArchive struct {
	file     *os.File
	filename string
	size     int64
}

func (a *mailboxImportArchive) Close() error {
	name := a.file.Name()
	err := a.file.Close()
	_ = os.Remove(name) // #nosec G703 -- name is a path returned by os.CreateTemp, not user input
	return err
}

func readMailboxImportArchive(w http.ResponseWriter, r *http.Request) (*mailboxImportArchive, bool) {
	if r.ContentLength > accountMailboxArchiveLimitBytes {
		httputil.RespondError(w, http.StatusRequestEntityTooLarge, "mailbox_import_too_large")
		return nil, false
	}
	r.Body = http.MaxBytesReader(w, r.Body, accountMailboxArchiveLimitBytes+1)
	reader, filename, cleanup, err := mailboxImportReader(r)
	if err != nil {
		if errors.Is(err, errMailboxImportFileMissing) {
			httputil.RespondError(w, http.StatusBadRequest, "mailbox_import_file_missing")
			return nil, false
		}
		httputil.RespondError(w, http.StatusBadRequest, "mailbox_import_read_failed")
		return nil, false
	}
	defer cleanup()

	tmp, err := os.CreateTemp("", "phpanel-mailbox-import-*.tar.gz")
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "mailbox_import_temp_failed")
		return nil, false
	}
	archive := &mailboxImportArchive{file: tmp, filename: filename}
	if archive.filename == "" {
		archive.filename = "mailbox.maildir.tar.gz"
	}

	buf := make([]byte, accountMailboxArchiveChunkBytes)
	for {
		n, readErr := reader.Read(buf)
		if n > 0 {
			archive.size += int64(n)
			if archive.size > accountMailboxArchiveLimitBytes {
				archive.Close() //nolint:errcheck
				httputil.RespondError(w, http.StatusRequestEntityTooLarge, "mailbox_import_too_large")
				return nil, false
			}
			if _, err := archive.file.Write(buf[:n]); err != nil {
				archive.Close() //nolint:errcheck
				httputil.RespondError(w, http.StatusInternalServerError, "mailbox_import_temp_failed")
				return nil, false
			}
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			archive.Close() //nolint:errcheck
			if isMailboxImportTooLarge(readErr) {
				httputil.RespondError(w, http.StatusRequestEntityTooLarge, "mailbox_import_too_large")
				return nil, false
			}
			httputil.RespondError(w, http.StatusBadRequest, "mailbox_import_read_failed")
			return nil, false
		}
	}
	if archive.size == 0 {
		archive.Close() //nolint:errcheck
		httputil.RespondError(w, http.StatusBadRequest, "mailbox_import_empty")
		return nil, false
	}
	if _, err := archive.file.Seek(0, io.SeekStart); err != nil {
		archive.Close() //nolint:errcheck
		httputil.RespondError(w, http.StatusInternalServerError, "mailbox_import_temp_failed")
		return nil, false
	}
	return archive, true
}

func mailboxImportReader(r *http.Request) (io.Reader, string, func(), error) {
	contentType := strings.ToLower(r.Header.Get("Content-Type"))
	if !strings.HasPrefix(contentType, "multipart/form-data") {
		return r.Body, "", func() {}, nil
	}
	reader, err := r.MultipartReader()
	if err != nil {
		return nil, "", nil, err
	}
	for {
		part, err := reader.NextPart()
		if errors.Is(err, io.EOF) {
			return nil, "", nil, errMailboxImportFileMissing
		}
		if err != nil {
			return nil, "", nil, err
		}
		if part.FormName() != "file" {
			_ = part.Close()
			continue
		}
		return part, part.FileName(), func() { _ = part.Close() }, nil
	}
}

func isMailboxImportTooLarge(err error) bool {
	var maxBytesErr *http.MaxBytesError
	return errors.As(err, &maxBytesErr) || strings.Contains(err.Error(), "request body too large")
}

func mailboxArchiveFilename(address string) string {
	name := strings.TrimSpace(address)
	if name == "" {
		name = "mailbox"
	}
	name = strings.NewReplacer("/", "_", "\\", "_", "\x00", "_").Replace(name)
	if !strings.HasSuffix(strings.ToLower(name), ".maildir.tar.gz") {
		name += ".maildir.tar.gz"
	}
	return name
}
