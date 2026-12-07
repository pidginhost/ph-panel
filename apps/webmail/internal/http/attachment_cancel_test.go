package http

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/mailclient"
)

type attachmentFetcherFunc func(context.Context, func(mailclient.AttachmentMeta, io.Reader) error) error

func (f attachmentFetcherFunc) StreamAttachment(ctx context.Context, _ uuid.UUID, _ string, _, _ uint32, _ int, fn func(mailclient.AttachmentMeta, io.Reader) error) error {
	return f(ctx, fn)
}

type attachmentErrorReader struct{ err error }

func (r attachmentErrorReader) Read([]byte) (int, error) { return 0, r.err }

func TestHandleAttachmentCancelsFetchBeforeDrainingFailedDownload(t *testing.T) {
	decodeErr := errors.New("invalid transfer encoding")
	for _, tt := range []struct {
		name string
		body io.Reader
		err  error
	}{
		{"over limit", bytes.NewReader(bytes.Repeat([]byte("x"), 8192)), errAttachmentTooLarge},
		{"decode failure", attachmentErrorReader{decodeErr}, decodeErr},
	} {
		t.Run(tt.name, func(t *testing.T) {
			called := false
			fetcher := attachmentFetcherFunc(func(ctx context.Context, fn func(mailclient.AttachmentMeta, io.Reader) error) error {
				called = true
				err := fn(mailclient.AttachmentMeta{Filename: "file.bin"}, tt.body)
				require.ErrorIs(t, err, tt.err)
				// The real fetcher now drains the FETCH literal while holding
				// the session lock. Cancellation must precede that drain.
				require.ErrorIs(t, ctx.Err(), context.Canceled)
				return err
			})
			router := NewRouter(RouterDeps{
				SessionMW: injectSession(newTestSession()),
				Attachment: HandleAttachment(AttachmentHandlerConfig{
					Fetcher: fetcher, MaxBytes: 4096, WriteIdleTimeout: time.Second,
				}),
			})
			req := httptest.NewRequest(http.MethodGet, "/api/attachment/"+testAttachmentMailbox+"/42/7/3", nil)
			rec := httptest.NewRecorder()
			if errors.Is(tt.err, errAttachmentTooLarge) {
				require.PanicsWithValue(t, http.ErrAbortHandler, func() { router.ServeHTTP(rec, req) })
			} else {
				router.ServeHTTP(rec, req)
				require.Equal(t, http.StatusBadGateway, rec.Code)
			}
			require.True(t, called)
		})
	}
}
