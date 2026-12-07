package cpanel

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

func seedForwarderImport(t *testing.T, limit int) (*sql.DB, *models.Domain) {
	t.Helper()
	db := openImportTestDB(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	owner := &models.User{Username: "forwarder-" + uuid.NewString(), Email: uuid.NewString() + "@example.com", PasswordHash: "x", Role: models.RoleOwner, Status: models.StatusActive}
	require.NoError(t, repo.NewUserRepo(db).Create(t.Context(), owner))
	t.Cleanup(func() {
		_, err := db.Exec(`DELETE FROM users WHERE id=$1`, owner.ID)
		require.NoError(t, err)
	})
	plan := &models.Plan{Name: "forwarder-" + uuid.NewString(), MaxEmailForwarders: limit}
	require.NoError(t, repo.NewPlanRepo(db).Create(t.Context(), plan))
	t.Cleanup(func() {
		_, err := db.Exec(`DELETE FROM plans WHERE id=$1`, plan.ID)
		require.NoError(t, err)
	})
	account := &models.Account{UserID: owner.ID, ResellerID: owner.ID, PlanID: &plan.ID, Status: models.StatusActive}
	require.NoError(t, repo.NewAccountRepo(db).Create(t.Context(), account))
	t.Cleanup(func() {
		_, err := db.Exec(`DELETE FROM accounts WHERE id=$1`, account.ID)
		require.NoError(t, err)
	})
	domain := &models.Domain{AccountID: account.ID, Name: "forwarder-" + uuid.NewString() + ".example.com", Type: models.DomainTypeAddon, Status: models.DomainStatusActive}
	require.NoError(t, repo.NewDomainRepo(db).Create(t.Context(), domain))
	return db, domain
}

func TestImportForwarderListPreservesRecipientsOnRetry(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db, domain := seedForwarderImport(t, 2)
	source := "sales@" + domain.Name
	require.NoError(t, repo.NewEmailForwarderRepo(db).Create(t.Context(), &models.EmailForwarder{
		AccountID: domain.AccountID, DomainID: domain.ID, Source: source, Destination: "Alice@EXAMPLE.COM",
	}))
	var pushed []string
	events := service.NewEventDispatcher()
	events.On(service.EventEmailForwarderCreated, func(_ context.Context, e service.Event) {
		pushed = append(pushed, e.Forwarder.Destination)
	})
	im := NewImporter(db, events, nil)
	im.credentials = []Credential{} // Migration retries repush existing recipients.
	plan := &MigrationPlan{Forwarders: []ForwarderEntry{{Source: source, Destination: "Alice@example.com, alice@example.com"}}}
	for attempt := range 2 {
		pushed = nil
		res := &ImportResult{Summary: map[string]int{}}
		im.importForwarders(t.Context(), plan, domain.AccountID, res, map[string]uuid.UUID{domain.Name: domain.ID})
		require.Zero(t, res.Summary["error"], "%+v", res.Actions)
		require.Len(t, actionsFor(res, "forwarder", "create"), 1-attempt)
		require.ElementsMatch(t, []string{"Alice@EXAMPLE.COM", "alice@example.com"}, pushed)
		rows, err := repo.NewEmailForwarderRepo(db).ListByDomain(t.Context(), domain.ID)
		require.NoError(t, err)
		require.Len(t, rows, 2, "retry must retain both case-sensitive recipients without duplicating the domain case variant")
	}
}

func TestImportForwarderListRollsBackBeforePublishing(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	for _, failure := range []string{"limit", "insert", "commit"} {
		t.Run(failure, func(t *testing.T) {
			limit := 0
			if failure == "limit" {
				limit = 2
			}
			db, domain := seedForwarderImport(t, limit)
			source := "sales@" + domain.Name
			existing := &models.EmailForwarder{AccountID: domain.AccountID, DomainID: domain.ID, Source: source, Destination: "existing@example.com"}
			require.NoError(t, repo.NewEmailForwarderRepo(db).Create(t.Context(), existing))
			if failure != "limit" {
				name := "fail_forwarder_" + strings.ReplaceAll(uuid.NewString(), "-", "")
				trigger, timing, deferral := "TRIGGER", "BEFORE", ""
				if failure == "commit" {
					trigger, timing, deferral = "CONSTRAINT TRIGGER", "AFTER", "DEFERRABLE INITIALLY DEFERRED"
				}
				_, err := db.ExecContext(t.Context(), fmt.Sprintf(`
					CREATE FUNCTION %s() RETURNS trigger LANGUAGE plpgsql AS $$
					BEGIN RAISE EXCEPTION 'injected forwarder failure'; END $$;
					CREATE %s %s %s INSERT ON email_forwarders %s FOR EACH ROW
					WHEN (NEW.domain_id = '%s' AND NEW.destination = 'second@example.com') EXECUTE FUNCTION %s()`,
					name, trigger, name, timing, deferral, domain.ID, name))
				require.NoError(t, err)
				t.Cleanup(func() {
					_, err := db.ExecContext(context.Background(), fmt.Sprintf("DROP TRIGGER %s ON email_forwarders; DROP FUNCTION %s()", name, name))
					require.NoError(t, err)
				})
			}
			var pushed []string
			events := service.NewEventDispatcher()
			events.On(service.EventEmailForwarderCreated, func(_ context.Context, e service.Event) {
				pushed = append(pushed, e.Forwarder.Destination)
			})
			im := NewImporter(db, events, nil)
			im.credentials = []Credential{}
			res := &ImportResult{Summary: map[string]int{}}
			im.importForwarders(t.Context(), &MigrationPlan{Forwarders: []ForwarderEntry{{
				Source: source, Destination: "existing@example.com, first@example.com, second@example.com",
			}}}, domain.AccountID, res, map[string]uuid.UUID{domain.Name: domain.ID})
			require.Equal(t, 1, res.Summary["error"], "%+v", res.Actions)
			require.Empty(t, actionsFor(res, "forwarder", "create"))
			require.Empty(t, pushed, "no recipient may be pushed before the complete list commits")
			rows, err := repo.NewEmailForwarderRepo(db).ListByDomain(t.Context(), domain.ID)
			require.NoError(t, err)
			require.Equal(t, []models.EmailForwarder{*existing}, rows, "a failed list must leave existing recipients untouched")
		})
	}
}
