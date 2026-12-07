package account

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/lib/pq"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/service"
)

// Only a real duplicate answers domain_already_exists. In the lab every
// AddDomain failure did, which hid a column overflow as a name conflict.
func TestRespondAddDomainError(t *testing.T) {
	for _, tc := range []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{"duplicate", fmt.Errorf("%w: example.com", service.ErrDomainNameTaken), http.StatusConflict, "domain_already_exists"},
		{"unique index", &pq.Error{Code: "23505", Table: "domains", Constraint: "idx_domains_name_lower_active"}, http.StatusConflict, "domain_already_exists"},
		{"unrelated unique index", &pq.Error{Code: "23505", Table: "dns_zones", Constraint: "dns_zones_pkey"}, http.StatusInternalServerError, "create_domain_failed"},
		{"unspecified unique index", &pq.Error{Code: "23505"}, http.StatusInternalServerError, "create_domain_failed"},
		{"foreign parent", fmt.Errorf("%w: x", service.ErrDomainNameForeignParent), http.StatusConflict, "domain_owned_by_another_account"},
		{"too long", fmt.Errorf("%w: x", service.ErrDomainNameTooLong), http.StatusUnprocessableEntity, "domain_name_too_long"},
		{"capacity", service.ErrDNSClusterCapacity, http.StatusConflict, "dns_cluster_capacity"},
		{"column overflow", &pq.Error{Code: "22001", Message: "value too long for type character varying(255)"},
			http.StatusInternalServerError, "create_domain_failed"},
		{"other", errors.New("connection reset"), http.StatusInternalServerError, "create_domain_failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			respondAddDomainError(rec, tc.err)
			require.Equal(t, tc.status, rec.Code, rec.Body.String())
			var body struct {
				Error string `json:"error"`
			}
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
			require.Equal(t, tc.code, body.Error)
		})
	}
}
