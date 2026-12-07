package account_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func TestDeleteForwarderDoesNotPushFailedDeletion(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	a := setupMailTestAccount(t)
	id := requireCreatedID(t, doJSON(t, a.router, a.token, "POST", "/domains/"+a.domainID+"/email-forwarders",
		`{"source":"sales","destination":"Alice@example.com"}`), "forwarder")
	a.events.take()
	name := "fail_forwarder_delete_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	_, err := a.db.ExecContext(t.Context(), fmt.Sprintf(`
		CREATE FUNCTION %s() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'injected forwarder delete failure'; END $$;
		CREATE TRIGGER %s BEFORE DELETE ON email_forwarders FOR EACH ROW
		WHEN (OLD.id = '%s') EXECUTE FUNCTION %s()`, name, name, id, name))
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := a.db.ExecContext(context.Background(), fmt.Sprintf("DROP TRIGGER %s ON email_forwarders; DROP FUNCTION %s()", name, name))
		require.NoError(t, err)
	})
	rec := doJSON(t, a.router, a.token, "DELETE", "/email-forwarders/"+id, "")
	require.Equal(t, 500, rec.Code, rec.Body.String())
	require.Equal(t, "forwarder_delete_failed", errorCode(t, rec))
	row, err := repo.NewEmailForwarderRepo(a.db).FindByID(t.Context(), uuid.MustParse(id))
	require.NoError(t, err)
	require.NotNil(t, row)
	require.Equal(t, "Alice@example.com", row.Destination)
	require.Empty(t, a.events.take(), "a failed database delete must not remove any agent recipient")
	var audits int
	err = a.db.QueryRowContext(t.Context(), `SELECT count(*) FROM audit_logs
		WHERE user_id=(SELECT user_id FROM accounts WHERE id=$1) AND action='delete'`, a.accountID).Scan(&audits)
	require.NoError(t, err)
	require.Zero(t, audits, "failed deletion must not be recorded as successful")
}
