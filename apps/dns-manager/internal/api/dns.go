package api

import (
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/pidginhost/ph-panel/apps/dns-manager/internal/adapter"
	"github.com/pidginhost/ph-panel/pkg/appsdk"
)

func HandleListZones(w http.ResponseWriter, r *http.Request) {
	a := appsdk.AdapterFromCtx[adapter.DNSAdapter](r.Context())
	zones, err := a.ListZones(r.Context())
	if err != nil {
		writeAdapterError(w, err)
		return
	}
	appsdk.WriteJSON(w, http.StatusOK, zones)
}

func HandleGetZone(w http.ResponseWriter, r *http.Request) {
	a := appsdk.AdapterFromCtx[adapter.DNSAdapter](r.Context())
	zoneID := chi.URLParam(r, "zoneId")

	zone, err := a.GetZone(r.Context(), zoneID)
	if err != nil {
		writeAdapterError(w, err)
		return
	}
	appsdk.WriteJSON(w, http.StatusOK, zone)
}

func HandleListRecords(w http.ResponseWriter, r *http.Request) {
	a := appsdk.AdapterFromCtx[adapter.DNSAdapter](r.Context())
	zoneID := chi.URLParam(r, "zoneId")

	records, err := a.ListRecords(r.Context(), zoneID)
	if err != nil {
		writeAdapterError(w, err)
		return
	}
	appsdk.WriteJSON(w, http.StatusOK, records)
}

func HandleCreateRecord(w http.ResponseWriter, r *http.Request) {
	a := appsdk.AdapterFromCtx[adapter.DNSAdapter](r.Context())
	zoneID := chi.URLParam(r, "zoneId")

	var input adapter.RecordInput
	if !appsdk.DecodeJSON(w, r, &input, "invalid request body") {
		return
	}
	if err := adapter.ValidateRecordInput(input); err != nil {
		appsdk.WriteError(w, http.StatusBadRequest, err.Error())
		return
	}

	record, err := a.CreateRecord(r.Context(), zoneID, input)
	if err != nil {
		writeRecordError(w, err)
		return
	}
	appsdk.WriteJSON(w, http.StatusCreated, record)
}

func HandleUpdateRecord(w http.ResponseWriter, r *http.Request) {
	a := appsdk.AdapterFromCtx[adapter.DNSAdapter](r.Context())
	zoneID := chi.URLParam(r, "zoneId")
	recordID := chi.URLParam(r, "recordId")

	var input adapter.RecordInput
	if !appsdk.DecodeJSON(w, r, &input, "invalid request body") {
		return
	}
	if err := adapter.ValidateRecordInput(input); err != nil {
		appsdk.WriteError(w, http.StatusBadRequest, err.Error())
		return
	}

	record, err := a.UpdateRecord(r.Context(), zoneID, recordID, input)
	if err != nil {
		writeRecordError(w, err)
		return
	}
	appsdk.WriteJSON(w, http.StatusOK, record)
}

func HandleDeleteRecord(w http.ResponseWriter, r *http.Request) {
	a := appsdk.AdapterFromCtx[adapter.DNSAdapter](r.Context())
	zoneID := chi.URLParam(r, "zoneId")
	recordID := chi.URLParam(r, "recordId")

	if err := a.DeleteRecord(r.Context(), zoneID, recordID); err != nil {
		writeAdapterError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func HandleExportZone(w http.ResponseWriter, r *http.Request) {
	a := appsdk.AdapterFromCtx[adapter.DNSAdapter](r.Context())
	zoneID := chi.URLParam(r, "zoneId")

	data, err := a.ExportZone(r.Context(), zoneID)
	if err != nil {
		writeAdapterError(w, err)
		return
	}
	appsdk.WriteJSON(w, http.StatusOK, map[string]string{"bind_data": data})
}

// HandlePreviewImport tells what HandleImportZone would do with the same body.
func HandlePreviewImport(w http.ResponseWriter, r *http.Request) {
	a := appsdk.AdapterFromCtx[adapter.DNSAdapter](r.Context())
	body, ok := readBindData(w, r)
	if !ok {
		return
	}
	preview, err := adapter.PreviewImport(r.Context(), a, chi.URLParam(r, "zoneId"), body.BindData)
	if err != nil {
		writeAdapterError(w, err)
		return
	}
	appsdk.WriteJSON(w, http.StatusOK, preview)
}

type importRequest struct {
	BindData        string `json:"bind_data"`
	ExpectedReplace *int   `json:"expected_replace"`
}

func readBindData(w http.ResponseWriter, r *http.Request) (importRequest, bool) {
	var body importRequest
	if !appsdk.DecodeJSON(w, r, &body, "invalid request body") {
		return body, false
	}
	if body.BindData == "" {
		appsdk.WriteError(w, http.StatusBadRequest, "bind_data is required")
		return body, false
	}
	return body, true
}

func HandleImportZone(w http.ResponseWriter, r *http.Request) {
	a := appsdk.AdapterFromCtx[adapter.DNSAdapter](r.Context())
	zoneID := chi.URLParam(r, "zoneId")

	body, ok := readBindData(w, r)
	if !ok {
		return
	}

	records, err := adapter.ImportZone(r.Context(), a, zoneID, body.BindData, body.ExpectedReplace)
	if errors.Is(err, adapter.ErrImportChanged) {
		appsdk.WriteError(w, http.StatusConflict, adapter.ErrImportChanged.Error())
		return
	}
	if errors.Is(err, adapter.ErrNoImportableRecords) {
		appsdk.WriteError(w, http.StatusUnprocessableEntity, adapter.ErrNoImportableRecords.Error())
		return
	}
	if err != nil {
		writeRecordError(w, err)
		return
	}
	appsdk.WriteJSON(w, http.StatusOK, map[string]interface{}{
		"imported": len(records),
		"records":  records,
	})
}

func writeRecordError(w http.ResponseWriter, err error) {
	if errors.Is(err, adapter.ErrInvalidRecordPriority) {
		appsdk.WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeAdapterError(w, err)
}

// writeAdapterError maps a DNSAdapter error to an HTTP response. The panel
// access token in a DNS session expires long before the session does; the
// SPA relaunches through the panel only on 401, and the upstream text is not
// echoed.
func writeAdapterError(w http.ResponseWriter, err error) {
	if errors.Is(err, adapter.ErrPanelUnauthorized) {
		appsdk.WriteError(w, http.StatusUnauthorized, "session_expired")
		return
	}
	appsdk.WriteError(w, http.StatusInternalServerError, err.Error())
}
