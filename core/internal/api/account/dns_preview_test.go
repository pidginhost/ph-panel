package account_test

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPreviewDNSImportRejectsChangedCount(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newCAAFixture(t)
	const body = `{"bind_data":"www 3600 IN A 192.0.2.1","expected_replace":0}`
	f.createRecord(t, "A", "other", "192.0.2.2")
	before, err := f.records.ListByZone(t.Context(), f.zone.ID)
	require.NoError(t, err)
	rec := f.do(t, http.MethodPost, "/dns/import", body)
	requireStatus(t, rec, http.StatusConflict)
	requireErrorCode(t, rec.Body.Bytes(), "dns_import_changed")
	after, err := f.records.ListByZone(t.Context(), f.zone.ID)
	require.NoError(t, err)
	require.ElementsMatch(t, before, after)

	// A manager without previews can still import the same data.
	requireStatus(t, f.do(t, http.MethodPost, "/dns/import", `{"bind_data":"www 3600 IN A 192.0.2.1"}`), http.StatusOK)
}
