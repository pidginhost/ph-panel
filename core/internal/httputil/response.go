package httputil

import (
	"encoding/json"
	"net/http"
)

type jsonResponse struct {
	Data   interface{} `json:"data,omitempty"`
	Error  string      `json:"error,omitempty"`
	Detail string      `json:"detail,omitempty"`
	Meta   interface{} `json:"meta,omitempty"`
}

type paginationMeta struct {
	Page    int `json:"page"`
	PerPage int `json:"per_page"`
	Total   int `json:"total"`
}

func RespondJSON(w http.ResponseWriter, status int, data interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(jsonResponse{Data: data}) //nolint:errcheck
}

func RespondList(w http.ResponseWriter, data interface{}, page, perPage, total int) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(jsonResponse{ //nolint:errcheck
		Data: data,
		Meta: paginationMeta{Page: page, PerPage: perPage, Total: total},
	})
}

func RespondError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(jsonResponse{Error: message}) //nolint:errcheck
}

// RespondErrorData is RespondError plus a data payload, for a refusal whose
// particulars the client lists, such as the accounts that blocked it.
func RespondErrorData(w http.ResponseWriter, status int, code string, data interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(jsonResponse{Error: code, Data: data}) //nolint:errcheck
}

// RespondErrorDetail is RespondError plus a human-readable detail, such as a
// node's reason for refusing an operation. The code stays the stable,
// translatable identifier; clients show the detail next to it.
func RespondErrorDetail(w http.ResponseWriter, status int, code, detail string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(jsonResponse{Error: code, Detail: detail}) //nolint:errcheck
}
