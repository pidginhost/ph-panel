package account_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

// Only a duplicate may be reported as one. A name that is reported as taken
// while the database has a problem sends the customer looking for it.
func TestFailedCreateIsNotReportedAsDuplicate(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	a := setupMailTestAccount(t)
	for _, tt := range []struct{ table, path, body, duplicate, failed string }{
		{"subdomains", "/subdomains", `{"prefix":"%s","document_root":"public_html/sub"}`, "subdomain_already_exists", "subdomain_create_failed"},
		{"email_accounts", "/email-accounts", `{"local_part":"%s","password":"a-long-password-1"}`, "email first already exists", "email_create_failed"},
		{"email_forwarders", "/email-forwarders", `{"source":"%s","destination":"someone@example.net"}`, "forwarder_already_exists", "forwarder_create_failed"},
	} {
		t.Run(tt.table, func(t *testing.T) {
			create := func(name string) (int, []byte) {
				rec := doJSON(t, a.router, a.token, http.MethodPost, "/domains/"+a.domainID+tt.path, fmt.Sprintf(tt.body, name))
				return rec.Code, rec.Body.Bytes()
			}
			code, body := create("first")
			require.Equal(t, http.StatusCreated, code, string(body))
			code, body = create("first")
			require.Equal(t, http.StatusConflict, code, string(body))
			requireErrorCode(t, body, tt.duplicate)

			name := "refuse_" + strings.ReplaceAll(uuid.NewString(), "-", "")
			_, err := a.db.Exec(fmt.Sprintf(`CREATE FUNCTION %[1]s() RETURNS trigger LANGUAGE plpgsql AS
				$$ BEGIN RAISE EXCEPTION 'disk full'; END $$;
				CREATE TRIGGER %[1]s BEFORE INSERT ON %[2]s FOR EACH ROW
				WHEN (NEW.account_id = '%[3]s') EXECUTE FUNCTION %[1]s()`, name, tt.table, a.accountID))
			require.NoError(t, err)
			defer func() {
				_, err := a.db.Exec("DROP FUNCTION " + name + " CASCADE")
				require.NoError(t, err)
			}()
			code, body = create("second")
			require.Equal(t, http.StatusInternalServerError, code, string(body))
			requireErrorCode(t, body, tt.failed)
		})
	}

	t.Run("subdomain longer than the panel can store", func(t *testing.T) {
		rec := doJSON(t, a.router, a.token, http.MethodPost, "/domains/"+a.domainID+"/subdomains",
			`{"prefix":"`+strings.Repeat("a", 60)+"."+strings.Repeat("b", 60)+`","document_root":"public_html/sub"}`)
		require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
		requireErrorCode(t, rec.Body.Bytes(), "invalid_subdomain_prefix")
	})
}

func TestUpdateDNSRecordKeepsPriorityAndNamesDuplicates(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newApexDNSFixture(t)
	add := func(body string) uuid.UUID {
		rec := f.do(t, http.MethodPost, "/dns/records", body)
		requireStatus(t, rec, http.StatusCreated)
		var stored models.DnsRecord
		decodeData(t, rec.Body.Bytes(), &stored)
		return stored.ID
	}
	first := add(`{"type":"MX","name":"lists","content":"mx1.example.net","priority":20}`)
	add(`{"type":"MX","name":"lists","content":"mx2.example.net","priority":20}`)
	update := func(body string) *httptest.ResponseRecorder {
		return f.do(t, http.MethodPut, "/dns/records/"+first.String(), body)
	}
	priority := func() int {
		rec, err := f.records.FindByID(t.Context(), first)
		require.NoError(t, err)
		return rec.Priority
	}

	requireStatus(t, update(`{"ttl":600}`), http.StatusOK)
	require.Equal(t, 20, priority())

	rec := update(`{"content":"mx2.example.net"}`)
	requireStatus(t, rec, http.StatusConflict)
	requireErrorCode(t, rec.Body.Bytes(), "record_already_exists")

	requireStatus(t, update(`{"priority":0}`), http.StatusOK)
	require.Equal(t, 0, priority())

	requireStatus(t, update(`{"priority":30}`), http.StatusOK)
	requireStatus(t, update(`{"type":"A","content":"192.0.2.4"}`), http.StatusOK)
	require.Equal(t, 0, priority(), "an address has no priority")
}
