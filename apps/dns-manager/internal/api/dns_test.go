package api

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/pidginhost/ph-panel/apps/dns-manager/internal/adapter"
)

func TestWriteRecordErrorClassifiesWrappedInvalidPriorityAsClientError(t *testing.T) {
	recorder := httptest.NewRecorder()
	err := fmt.Errorf("parse imported record: %w", adapter.ErrInvalidRecordPriority)

	writeRecordError(recorder, err)

	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusBadRequest)
	}
}

func TestWriteRecordErrorKeepsProviderFailuresInternal(t *testing.T) {
	recorder := httptest.NewRecorder()

	writeRecordError(recorder, errors.New("provider unavailable"))

	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusInternalServerError)
	}
}
