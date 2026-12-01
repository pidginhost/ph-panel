package account

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"

	"github.com/pidginhost/phpanel/core/internal/httputil"
	mw "github.com/pidginhost/phpanel/core/internal/middleware"
	"github.com/pidginhost/phpanel/core/internal/models"
)

// /api/account/agent-databases proxy. Mirrors files_proxy.go: the
// panel-side db-manager calls these, the panel resolves the
// tenant's node and forwards to the agent's DatabaseService gRPC.
// The agent reads credentials from its DesiredState, runs the SQL
// as the tenant, returns rows.

const accountDatabaseDumpLimitBytes = int64(64 * 1024 * 1024)

// AgentDatabasesList — GET /agent-databases/list
// Returns the databases the calling tenant owns + can browse.
func (h *Handler) AgentDatabasesList(w http.ResponseWriter, r *http.Request) {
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
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	resp, err := client.Databases().ListAccessibleDatabases(ctx, &agentv1.ListAccessibleDatabasesRequest{TenantId: tenantID})
	if err != nil {
		respondAgentProxyFailed(w, r, err)
		return
	}
	out := make([]map[string]interface{}, 0, len(resp.Databases))
	for _, d := range resp.Databases {
		out = append(out, map[string]interface{}{
			"name":     d.Name,
			"engine":   d.Engine,
			"username": d.Username,
		})
	}
	httputil.RespondJSON(w, http.StatusOK, out)
}

// AgentDatabasesExecute — POST /agent-databases/execute
type executeReq struct {
	Database string `json:"database"`
	SQL      string `json:"sql"`
}

func (h *Handler) AgentDatabasesExecute(w http.ResponseWriter, r *http.Request) {
	var req executeReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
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
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	resp, err := client.Databases().ExecuteSQL(ctx, &agentv1.ExecuteSQLRequest{
		TenantId: tenantID,
		Database: req.Database,
		Sql:      req.SQL,
	})
	if err != nil {
		respondAgentProxyFailed(w, r, err)
		return
	}
	rows := make([][]interface{}, 0, len(resp.Rows))
	for _, row := range resp.Rows {
		out := make([]interface{}, len(row.Values))
		for i, v := range row.Values {
			if v.IsNull {
				out[i] = nil
			} else {
				out[i] = v.Value
			}
		}
		rows = append(rows, out)
	}
	httputil.RespondJSON(w, http.StatusOK, map[string]interface{}{
		"columns":       resp.Columns,
		"rows":          rows,
		"affected_rows": resp.AffectedRows,
	})
}

type databaseReq struct {
	Database string `json:"database"`
}

func (h *Handler) AgentDatabasesTables(w http.ResponseWriter, r *http.Request) {
	var req databaseReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	h.withDatabaseClient(w, r, 30*time.Second, func(ctx context.Context, db agentv1.DatabaseServiceClient, tenantID string) error {
		resp, err := db.ListTables(ctx, &agentv1.ListTablesRequest{TenantId: tenantID, Database: req.Database})
		if err != nil {
			return err
		}
		out := make([]map[string]interface{}, 0, len(resp.Tables))
		for _, table := range resp.Tables {
			out = append(out, map[string]interface{}{
				"name":      table.Name,
				"row_count": table.RowCount,
				"data_size": table.DataSize,
				"comment":   table.Comment,
				"engine":    table.Engine,
			})
		}
		httputil.RespondJSON(w, http.StatusOK, map[string]interface{}{"tables": out})
		return nil
	})
}

type tableReq struct {
	Database string `json:"database"`
	Table    string `json:"table"`
}

func (h *Handler) AgentDatabasesColumns(w http.ResponseWriter, r *http.Request) {
	var req tableReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	h.withDatabaseClient(w, r, 30*time.Second, func(ctx context.Context, db agentv1.DatabaseServiceClient, tenantID string) error {
		resp, err := db.ListColumns(ctx, &agentv1.ListColumnsRequest{TenantId: tenantID, Database: req.Database, Table: req.Table})
		if err != nil {
			return err
		}
		out := make([]map[string]interface{}, 0, len(resp.Columns))
		for _, col := range resp.Columns {
			item := map[string]interface{}{
				"name":              col.Name,
				"data_type":         col.DataType,
				"nullable":          col.Nullable,
				"default_value":     nil,
				"is_primary_key":    col.IsPrimaryKey,
				"is_auto_increment": col.IsAutoIncrement,
				"max_length":        nil,
				"comment":           col.Comment,
				"ordinal_position":  col.OrdinalPosition,
			}
			if col.HasDefaultValue {
				item["default_value"] = col.DefaultValue
			}
			if col.HasMaxLength {
				item["max_length"] = col.MaxLength
			}
			out = append(out, item)
		}
		httputil.RespondJSON(w, http.StatusOK, map[string]interface{}{"columns": out})
		return nil
	})
}

type tableDataReq struct {
	Database string         `json:"database"`
	Table    string         `json:"table"`
	Offset   int32          `json:"offset"`
	Limit    int32          `json:"limit"`
	SortBy   string         `json:"sort_by"`
	SortDir  string         `json:"sort_dir"`
	Filters  []columnFilter `json:"filters"`
}

type columnFilter struct {
	Column   string `json:"column"`
	Operator string `json:"operator"`
	Value    string `json:"value"`
}

func (h *Handler) AgentDatabasesTableData(w http.ResponseWriter, r *http.Request) {
	var req tableDataReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	filters := make([]*agentv1.DatabaseColumnFilter, 0, len(req.Filters))
	for _, filter := range req.Filters {
		filters = append(filters, &agentv1.DatabaseColumnFilter{
			Column:   filter.Column,
			Operator: filter.Operator,
			Value:    filter.Value,
		})
	}
	h.withDatabaseClient(w, r, 60*time.Second, func(ctx context.Context, db agentv1.DatabaseServiceClient, tenantID string) error {
		resp, err := db.GetTableData(ctx, &agentv1.GetTableDataRequest{
			TenantId: tenantID,
			Database: req.Database,
			Table:    req.Table,
			Offset:   req.Offset,
			Limit:    req.Limit,
			SortBy:   req.SortBy,
			SortDir:  req.SortDir,
			Filters:  filters,
		})
		if err != nil {
			return err
		}
		rows := sqlRowsToJSON(resp.Rows)
		httputil.RespondJSON(w, http.StatusOK, map[string]interface{}{
			"columns":             resp.Columns,
			"rows":                rows,
			"total_rows":          resp.TotalRows,
			"primary_key_columns": resp.PrimaryKeyColumns,
		})
		return nil
	})
}

type slowQueriesReq struct {
	Database string `json:"database"`
	Limit    int32  `json:"limit"`
}

func (h *Handler) AgentDatabasesSlowQueries(w http.ResponseWriter, r *http.Request) {
	var req slowQueriesReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	h.withDatabaseClient(w, r, 30*time.Second, func(ctx context.Context, db agentv1.DatabaseServiceClient, tenantID string) error {
		resp, err := db.ListSlowQueries(ctx, &agentv1.ListSlowQueriesRequest{
			TenantId: tenantID,
			Database: req.Database,
			Limit:    req.Limit,
		})
		if err != nil {
			return err
		}
		httputil.RespondJSON(w, http.StatusOK, map[string]interface{}{"slow_queries": slowQueriesToJSON(resp.Queries)})
		return nil
	})
}

func (h *Handler) ExportDatabaseDump(w http.ResponseWriter, r *http.Request) {
	dbRow, ok := h.accountDatabaseFromParam(w, r)
	if !ok {
		return
	}
	h.withDatabaseClient(w, r, 5*time.Minute, func(ctx context.Context, db agentv1.DatabaseServiceClient, tenantID string) error {
		resp, err := db.ExportDatabase(ctx, &agentv1.ExportDatabaseRequest{
			TenantId: tenantID,
			Database: dbRow.Name,
		})
		if err != nil {
			return err
		}
		contentType := strings.TrimSpace(resp.ContentType)
		if contentType == "" {
			contentType = "application/sql"
		}
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{
			"filename": databaseDumpFilename(resp.Filename, dbRow.Name),
		}))
		w.WriteHeader(http.StatusOK)
		_, err = w.Write(resp.Data)
		return err
	})
}

func (h *Handler) ImportDatabaseDump(w http.ResponseWriter, r *http.Request) {
	dbRow, ok := h.accountDatabaseFromParam(w, r)
	if !ok {
		return
	}
	data, ok := readDatabaseImportPayload(w, r)
	if !ok {
		return
	}
	h.withDatabaseClient(w, r, 5*time.Minute, func(ctx context.Context, db agentv1.DatabaseServiceClient, tenantID string) error {
		resp, err := db.ImportDatabase(ctx, &agentv1.ImportDatabaseRequest{
			TenantId: tenantID,
			Database: dbRow.Name,
			Data:     data,
		})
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

func (h *Handler) withDatabaseClient(w http.ResponseWriter, r *http.Request, timeout time.Duration, fn func(ctx context.Context, db agentv1.DatabaseServiceClient, tenantID string) error) {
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
	if err := fn(ctx, client.Databases(), tenantID); err != nil {
		respondAgentProxyFailed(w, r, err)
		return
	}
}

func (h *Handler) accountDatabaseFromParam(w http.ResponseWriter, r *http.Request) (*models.Database, bool) {
	accountID := mw.AccountIDFromCtx(r.Context())
	dbID, err := uuid.Parse(chi.URLParam(r, "databaseID"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_database_id")
		return nil, false
	}
	dbRow, err := h.databases.FindByID(r.Context(), dbID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "database_lookup_failed")
		return nil, false
	}
	if dbRow == nil || dbRow.AccountID != accountID {
		httputil.RespondError(w, http.StatusNotFound, "database_not_found")
		return nil, false
	}
	return dbRow, true
}

func readDatabaseImportPayload(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, accountDatabaseDumpLimitBytes+1)
	contentType := strings.ToLower(r.Header.Get("Content-Type"))
	var (
		data []byte
		err  error
	)
	if strings.HasPrefix(contentType, "multipart/form-data") {
		data, err = readMultipartDatabaseDump(r)
	} else {
		data, err = io.ReadAll(r.Body)
	}
	if err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) || strings.Contains(err.Error(), "request body too large") {
			httputil.RespondError(w, http.StatusRequestEntityTooLarge, "database_import_too_large")
			return nil, false
		}
		httputil.RespondError(w, http.StatusBadRequest, "database_import_read_failed")
		return nil, false
	}
	if int64(len(data)) > accountDatabaseDumpLimitBytes {
		httputil.RespondError(w, http.StatusRequestEntityTooLarge, "database_import_too_large")
		return nil, false
	}
	if len(bytes.TrimSpace(data)) == 0 {
		httputil.RespondError(w, http.StatusBadRequest, "database_import_empty")
		return nil, false
	}
	return data, true
}

func readMultipartDatabaseDump(r *http.Request) ([]byte, error) {
	if err := r.ParseMultipartForm(accountDatabaseDumpLimitBytes); err != nil { // #nosec G120 -- request body is wrapped in http.MaxBytesReader at the caller
		return nil, err
	}
	defer func() {
		if r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll()
		}
	}()
	file, _, err := r.FormFile("file")
	if err != nil {
		return nil, err
	}
	defer file.Close() //nolint:errcheck
	return io.ReadAll(io.LimitReader(file, accountDatabaseDumpLimitBytes+1))
}

func databaseDumpFilename(filename, fallback string) string {
	filename = strings.TrimSpace(filename)
	if filename == "" {
		filename = fallback + ".sql"
	}
	filename = strings.NewReplacer("/", "_", "\\", "_", "\x00", "_").Replace(filename)
	if !strings.HasSuffix(strings.ToLower(filename), ".sql") {
		filename += ".sql"
	}
	return filename
}

func sqlRowsToJSON(rows []*agentv1.SQLRow) [][]interface{} {
	out := make([][]interface{}, 0, len(rows))
	for _, row := range rows {
		values := make([]interface{}, len(row.Values))
		for i, v := range row.Values {
			if v.IsNull {
				values[i] = nil
			} else {
				values[i] = v.Value
			}
		}
		out = append(out, values)
	}
	return out
}

func slowQueriesToJSON(queries []*agentv1.SlowQuerySample) []map[string]interface{} {
	out := make([]map[string]interface{}, 0, len(queries))
	for _, query := range queries {
		out = append(out, map[string]interface{}{
			"digest":        query.Digest,
			"sample":        query.Sample,
			"count":         query.Count,
			"total_time_ms": query.TotalTimeMs,
			"avg_time_ms":   query.AvgTimeMs,
			"max_time_ms":   query.MaxTimeMs,
			"rows_examined": query.RowsExamined,
			"rows_sent":     query.RowsSent,
			"first_seen":    query.FirstSeen,
			"last_seen":     query.LastSeen,
		})
	}
	return out
}
