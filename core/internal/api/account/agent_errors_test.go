package account

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

type closedDownload struct{ http.ResponseWriter }

func (closedDownload) Write([]byte) (int, error) { return 0, io.EOF }

func TestDownloadWriterEOFIsNotStreamCompletion(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	require.PanicsWithValue(t, http.ErrAbortHandler, func() {
		sendDownload(closedDownload{httptest.NewRecorder()}, r, []byte("file"), nil,
			func() ([]byte, error) { return nil, io.EOF })
	})
}
