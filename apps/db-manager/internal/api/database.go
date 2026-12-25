package api

import (
	"errors"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"github.com/pidginhost/ph-panel/apps/db-manager/internal/adapter"
	"github.com/pidginhost/ph-panel/pkg/appsdk"
)

// writeAdapterError maps a DatabaseAdapter error to an HTTP status.
// Operations the agent backend does not implement (database lifecycle is
// owned by panel core) become 501 Not Implemented rather than 500, so the
// client can tell "this backend can't do that" from "this backend broke".
// A rejected panel token becomes 401 with a generic body: the token in an
// agent session expires long before the session, and the SPA relaunches
// through the panel only on 401.
func writeAdapterError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, adapter.ErrPanelUnauthorized):
		appsdk.WriteError(w, http.StatusUnauthorized, "session_expired")
	case errors.Is(err, adapter.ErrAgentNotImplemented):
		appsdk.WriteError(w, http.StatusNotImplemented, err.Error())
	case errors.Is(err, adapter.ErrResultTooLarge):
		appsdk.WriteError(w, http.StatusUnprocessableEntity, err.Error())
	default:
		appsdk.WriteError(w, http.StatusInternalServerError, err.Error())
	}
}

func HandleListDatabases(w http.ResponseWriter, r *http.Request) {
	a := appsdk.AdapterFromCtx[adapter.DatabaseAdapter](r.Context())
	dbs, err := a.ListDatabases(r.Context())
	if err != nil {
		writeAdapterError(w, err)
		return
	}
	appsdk.WriteJSON(w, http.StatusOK, dbs)
}

func HandleListTables(w http.ResponseWriter, r *http.Request) {
	a := appsdk.AdapterFromCtx[adapter.DatabaseAdapter](r.Context())
	db := chi.URLParam(r, "db")
	tables, err := a.ListTables(r.Context(), db)
	if err != nil {
		writeAdapterError(w, err)
		return
	}
	appsdk.WriteJSON(w, http.StatusOK, tables)
}

func HandleListViews(w http.ResponseWriter, r *http.Request) {
	a := appsdk.AdapterFromCtx[adapter.DatabaseAdapter](r.Context())
	db := chi.URLParam(r, "db")
	views, err := a.ListViews(r.Context(), db)
	if err != nil {
		writeAdapterError(w, err)
		return
	}
	appsdk.WriteJSON(w, http.StatusOK, views)
}

func HandleListColumns(w http.ResponseWriter, r *http.Request) {
	a := appsdk.AdapterFromCtx[adapter.DatabaseAdapter](r.Context())
	db := chi.URLParam(r, "db")
	table := chi.URLParam(r, "table")
	cols, err := a.ListColumns(r.Context(), db, table)
	if err != nil {
		writeAdapterError(w, err)
		return
	}
	appsdk.WriteJSON(w, http.StatusOK, cols)
}

func HandleListIndexes(w http.ResponseWriter, r *http.Request) {
	a := appsdk.AdapterFromCtx[adapter.DatabaseAdapter](r.Context())
	db := chi.URLParam(r, "db")
	table := chi.URLParam(r, "table")
	idxs, err := a.ListIndexes(r.Context(), db, table)
	if err != nil {
		writeAdapterError(w, err)
		return
	}
	appsdk.WriteJSON(w, http.StatusOK, idxs)
}

func HandleListForeignKeys(w http.ResponseWriter, r *http.Request) {
	a := appsdk.AdapterFromCtx[adapter.DatabaseAdapter](r.Context())
	db := chi.URLParam(r, "db")
	table := chi.URLParam(r, "table")
	fks, err := a.ListForeignKeys(r.Context(), db, table)
	if err != nil {
		writeAdapterError(w, err)
		return
	}
	appsdk.WriteJSON(w, http.StatusOK, fks)
}

func HandleListRoutines(w http.ResponseWriter, r *http.Request) {
	a := appsdk.AdapterFromCtx[adapter.DatabaseAdapter](r.Context())
	db := chi.URLParam(r, "db")
	routines, err := a.ListRoutines(r.Context(), db)
	if err != nil {
		writeAdapterError(w, err)
		return
	}
	appsdk.WriteJSON(w, http.StatusOK, routines)
}

func HandleListSlowQueries(w http.ResponseWriter, r *http.Request) {
	a := appsdk.AdapterFromCtx[adapter.DatabaseAdapter](r.Context())
	db := chi.URLParam(r, "db")
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	queries, err := a.ListSlowQueries(r.Context(), db, limit)
	if err != nil {
		writeAdapterError(w, err)
		return
	}
	appsdk.WriteJSON(w, http.StatusOK, queries)
}

func HandleGetTableData(w http.ResponseWriter, r *http.Request) {
	a := appsdk.AdapterFromCtx[adapter.DatabaseAdapter](r.Context())
	db := chi.URLParam(r, "db")
	table := chi.URLParam(r, "table")

	var opts adapter.TableDataOptions
	if !appsdk.DecodeJSON(w, r, &opts, "invalid request body") {
		return
	}
	if opts.Limit <= 0 {
		opts.Limit = 100
	}

	result, err := a.GetTableData(r.Context(), db, table, opts)
	if err != nil {
		writeAdapterError(w, err)
		return
	}
	appsdk.WriteJSON(w, http.StatusOK, result)
}

func HandleUpdateRow(w http.ResponseWriter, r *http.Request) {
	a := appsdk.AdapterFromCtx[adapter.DatabaseAdapter](r.Context())
	db := chi.URLParam(r, "db")
	table := chi.URLParam(r, "table")

	var req struct {
		PrimaryKey map[string]any `json:"primary_key"`
		Changes    map[string]any `json:"changes"`
	}
	if !appsdk.DecodeJSON(w, r, &req, "invalid request body") {
		return
	}

	if err := a.UpdateRow(r.Context(), db, table, req.PrimaryKey, req.Changes); err != nil {
		writeAdapterError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func HandleInsertRow(w http.ResponseWriter, r *http.Request) {
	a := appsdk.AdapterFromCtx[adapter.DatabaseAdapter](r.Context())
	db := chi.URLParam(r, "db")
	table := chi.URLParam(r, "table")

	var values map[string]any
	if !appsdk.DecodeJSON(w, r, &values, "invalid request body") {
		return
	}

	if err := a.InsertRow(r.Context(), db, table, values); err != nil {
		writeAdapterError(w, err)
		return
	}
	w.WriteHeader(http.StatusCreated)
}

func HandleDeleteRows(w http.ResponseWriter, r *http.Request) {
	a := appsdk.AdapterFromCtx[adapter.DatabaseAdapter](r.Context())
	db := chi.URLParam(r, "db")
	table := chi.URLParam(r, "table")

	var req struct {
		PrimaryKeys []map[string]any `json:"primary_keys"`
	}
	if !appsdk.DecodeJSON(w, r, &req, "invalid request body") {
		return
	}

	if err := a.DeleteRows(r.Context(), db, table, req.PrimaryKeys); err != nil {
		writeAdapterError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func HandleExecuteQuery(w http.ResponseWriter, r *http.Request) {
	a := appsdk.AdapterFromCtx[adapter.DatabaseAdapter](r.Context())
	db := chi.URLParam(r, "db")

	var req struct {
		SQL string `json:"sql"`
	}
	if !appsdk.DecodeJSON(w, r, &req, "invalid request body") {
		return
	}
	if req.SQL == "" {
		appsdk.WriteError(w, http.StatusBadRequest, "sql is required")
		return
	}

	result, err := a.ExecuteQuery(r.Context(), db, req.SQL)
	if err != nil {
		writeAdapterError(w, err)
		return
	}
	appsdk.WriteJSON(w, http.StatusOK, result)
}

func HandleCreateDatabase(w http.ResponseWriter, r *http.Request) {
	a := appsdk.AdapterFromCtx[adapter.DatabaseAdapter](r.Context())

	var req struct {
		Name      string `json:"name"`
		Charset   string `json:"charset"`
		Collation string `json:"collation"`
	}
	if !appsdk.DecodeJSON(w, r, &req, "invalid request body") {
		return
	}
	if req.Name == "" {
		appsdk.WriteError(w, http.StatusBadRequest, "name is required")
		return
	}

	if err := a.CreateDatabase(r.Context(), req.Name, req.Charset, req.Collation); err != nil {
		writeAdapterError(w, err)
		return
	}
	w.WriteHeader(http.StatusCreated)
}

func HandleDropDatabase(w http.ResponseWriter, r *http.Request) {
	a := appsdk.AdapterFromCtx[adapter.DatabaseAdapter](r.Context())
	db := chi.URLParam(r, "db")

	if err := a.DropDatabase(r.Context(), db); err != nil {
		writeAdapterError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func HandleCreateTable(w http.ResponseWriter, r *http.Request) {
	a := appsdk.AdapterFromCtx[adapter.DatabaseAdapter](r.Context())
	db := chi.URLParam(r, "db")

	var def adapter.TableDefinition
	if !appsdk.DecodeJSON(w, r, &def, "invalid request body") {
		return
	}

	if err := a.CreateTable(r.Context(), db, def); err != nil {
		writeAdapterError(w, err)
		return
	}
	w.WriteHeader(http.StatusCreated)
}

func HandleAlterTable(w http.ResponseWriter, r *http.Request) {
	a := appsdk.AdapterFromCtx[adapter.DatabaseAdapter](r.Context())
	db := chi.URLParam(r, "db")
	table := chi.URLParam(r, "table")

	var req struct {
		Changes []adapter.AlterChange `json:"changes"`
	}
	if !appsdk.DecodeJSON(w, r, &req, "invalid request body") {
		return
	}

	if err := a.AlterTable(r.Context(), db, table, req.Changes); err != nil {
		writeAdapterError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func HandleDropTable(w http.ResponseWriter, r *http.Request) {
	a := appsdk.AdapterFromCtx[adapter.DatabaseAdapter](r.Context())
	db := chi.URLParam(r, "db")
	table := chi.URLParam(r, "table")

	if err := a.DropTable(r.Context(), db, table); err != nil {
		writeAdapterError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func HandleGetTableDDL(w http.ResponseWriter, r *http.Request) {
	a := appsdk.AdapterFromCtx[adapter.DatabaseAdapter](r.Context())
	db := chi.URLParam(r, "db")
	table := chi.URLParam(r, "table")

	ddl, err := a.GetTableDDL(r.Context(), db, table)
	if err != nil {
		writeAdapterError(w, err)
		return
	}
	appsdk.WriteJSON(w, http.StatusOK, ddl)
}

// failExport reports an export error. After the first byte the 200 status is
// sent, so it breaks the transfer instead: a normal end would pass off a
// partial export as a whole one.
func failExport(w middleware.WrapResponseWriter, table string, err error) {
	if w.BytesWritten() == 0 {
		w.Header().Del("Content-Disposition")
		writeAdapterError(w, err)
		return
	}
	slog.Error("table export stopped", "table", table, "error", err)
	panic(http.ErrAbortHandler)
}

func HandleExportCSV(w http.ResponseWriter, r *http.Request) {
	a := appsdk.AdapterFromCtx[adapter.DatabaseAdapter](r.Context())
	db := chi.URLParam(r, "db")
	table := chi.URLParam(r, "table")

	w.Header().Set("Content-Type", "text/csv")
	w.Header().Set("Content-Disposition", "attachment; filename="+table+".csv")
	ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
	if err := a.ExportTableCSV(r.Context(), db, table, ww); err != nil {
		failExport(ww, table, err)
	}
}

func HandleExportSQL(w http.ResponseWriter, r *http.Request) {
	a := appsdk.AdapterFromCtx[adapter.DatabaseAdapter](r.Context())
	db := chi.URLParam(r, "db")
	table := chi.URLParam(r, "table")

	w.Header().Set("Content-Type", "text/sql")
	w.Header().Set("Content-Disposition", "attachment; filename="+table+".sql")
	ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
	if err := a.ExportTableSQL(r.Context(), db, table, ww); err != nil {
		failExport(ww, table, err)
	}
}

func HandleGetServerInfo(w http.ResponseWriter, r *http.Request) {
	a := appsdk.AdapterFromCtx[adapter.DatabaseAdapter](r.Context())
	info, err := a.GetServerInfo(r.Context())
	if err != nil {
		writeAdapterError(w, err)
		return
	}
	appsdk.WriteJSON(w, http.StatusOK, info)
}
