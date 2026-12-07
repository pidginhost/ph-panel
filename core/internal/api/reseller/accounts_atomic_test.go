package reseller_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

type accountEditReader struct {
	*strings.Reader
	beforeRead func()
}

func (r *accountEditReader) Read(p []byte) (int, error) {
	if r.beforeRead != nil {
		r.beforeRead()
		r.beforeRead = nil
	}
	return r.Reader.Read(p)
}

func TestResellerAccountEditIsAtomic(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	for _, failure := range []string{"running restore", "user write"} {
		t.Run(failure, func(t *testing.T) {
			router, db, _, events := setupRouterWithEvents(t)
			t.Cleanup(func() { require.NoError(t, db.Close()) })
			resellerID := seedReseller(t, db)
			accountID := seedAccount(t, db, resellerID)
			oldPlan := seedResellerPlan(t, db, resellerID)
			newPlan := seedResellerPlan(t, db, resellerID)
			_, err := db.Exec(`UPDATE accounts SET plan_id=$2, override_max_domains=3,
				status='suspended', suspension_reason='reseller' WHERE id=$1`, accountID, oldPlan)
			require.NoError(t, err)
			before, err := repo.NewAccountRepo(db).FindByID(t.Context(), accountID)
			require.NoError(t, err)
			_, err = db.Exec(`UPDATE users SET plan_id=$2, status='suspended' WHERE id=$1`, before.UserID, oldPlan)
			require.NoError(t, err)
			if failure == "running restore" {
				_, err = db.Exec(`INSERT INTO backup_restores (tenant_id) VALUES ($1)`, accountID)
			} else {
				_, err = db.Exec(`ALTER TABLE users ADD CONSTRAINT test_reseller_activation_failure
					CHECK (id != '` + before.UserID.String() + `' OR status != 'active') NOT VALID`)
				t.Cleanup(func() {
					_, err := db.Exec(`ALTER TABLE users DROP CONSTRAINT test_reseller_activation_failure`)
					require.NoError(t, err)
				})
			}
			require.NoError(t, err)
			var emitted []service.Event
			for _, kind := range []service.EventType{service.EventAccountUpdated, service.EventTenantStatusChanged} {
				events.On(kind, func(_ context.Context, e service.Event) { emitted = append(emitted, e) })
			}
			rec := serve(t, router, "PUT", "/accounts/"+accountID.String(), makeToken(t, resellerID, models.RoleReseller), map[string]any{
				"main_domain": "changed.example.com", "override_max_domains": 2, "plan_id": newPlan, "status": models.StatusActive,
			})
			if failure == "running restore" {
				require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
				require.Equal(t, "account_busy", errorCode(rec.Body.Bytes()))
			} else {
				require.Equal(t, http.StatusInternalServerError, rec.Code, rec.Body.String())
			}
			after, err := repo.NewAccountRepo(db).FindByID(t.Context(), accountID)
			require.NoError(t, err)
			require.Equal(t, before, after, "a refused edit must not save any fields")
			user, err := repo.NewUserRepo(db).FindByID(t.Context(), before.UserID)
			require.NoError(t, err)
			require.Equal(t, &oldPlan, user.PlanID)
			require.Equal(t, models.StatusSuspended, user.Status)
			require.Empty(t, emitted, "rolled back edits must not reach agents or webhooks")
		})
	}
}

func TestResellerAccountEditEmitsCommittedState(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, _, events := setupRouterWithEvents(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	resellerID := seedReseller(t, db)
	accountID := seedAccount(t, db, resellerID)
	planID := seedResellerPlan(t, db, resellerID)
	var emitted []service.Event
	for _, kind := range []service.EventType{service.EventAccountUpdated, service.EventTenantStatusChanged} {
		events.On(kind, func(ctx context.Context, e service.Event) {
			emitted = append(emitted, e)
			account, err := repo.NewAccountRepo(db).FindByID(ctx, accountID)
			require.NoError(t, err)
			require.Equal(t, &planID, account.PlanID)
			require.Equal(t, models.StatusSuspended, account.Status)
			require.Equal(t, &planID, e.Account.PlanID)
			require.Equal(t, models.StatusSuspended, e.Account.Status)
			require.Equal(t, models.SuspensionReasonReseller, e.Account.SuspensionReason)
			require.NotNil(t, e.User)
			require.Equal(t, &planID, e.User.PlanID)
			require.Equal(t, models.StatusSuspended, e.User.Status)
		})
	}
	rec := serve(t, router, "PUT", "/accounts/"+accountID.String(), makeToken(t, resellerID, models.RoleReseller), map[string]any{
		"plan_id": planID, "status": models.StatusSuspended, "override_max_domains": 2,
	})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Len(t, emitted, 2)
	require.Equal(t, service.EventAccountUpdated, emitted[0].Type)
	require.Equal(t, service.EventTenantStatusChanged, emitted[1].Type)
}

func TestResellerAccountEditRechecksLockedState(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	for _, concurrent := range []string{"suspension", "settings", "plan", "foreign plan", "unchanged foreign plan"} {
		t.Run(concurrent, func(t *testing.T) {
			router, db, _ := setupRouter(t)
			t.Cleanup(func() { require.NoError(t, db.Close()) })
			resellerID := seedReseller(t, db)
			accountID := seedAccount(t, db, resellerID)
			planID := seedResellerPlan(t, db, resellerID)
			otherPlan := seedResellerPlan(t, db, resellerID)
			if concurrent == "foreign plan" || concurrent == "unchanged foreign plan" {
				_, err := db.Exec(`UPDATE plans SET created_by=NULL WHERE id=$1`, planID)
				require.NoError(t, err)
			}
			_, _, _, err := service.NewAccountService(db, nil, nil).ChangeAccountPlan(t.Context(), accountID, planID)
			require.NoError(t, err)
			before, err := repo.NewAccountRepo(db).FindByID(t.Context(), accountID)
			require.NoError(t, err)
			status := models.StatusActive
			if concurrent == "settings" {
				status = ""
			}
			body, err := json.Marshal(map[string]any{
				"main_domain": "changed.example.com", "plan_id": planID, "status": status,
			})
			require.NoError(t, err)
			reader := &accountEditReader{Reader: strings.NewReader(string(body)), beforeRead: func() {
				if concurrent == "suspension" || concurrent == "settings" {
					require.NoError(t, service.NewAccountService(db, nil, nil).SuspendAccount(t.Context(), accountID))
				} else if concurrent != "unchanged foreign plan" {
					_, _, _, err := service.NewAccountService(db, nil, nil).ChangeAccountPlan(t.Context(), accountID, otherPlan)
					require.NoError(t, err)
				}
			}}
			req := httptest.NewRequest("PUT", "/accounts/"+accountID.String(), reader)
			req.Header.Set("Authorization", "Bearer "+makeToken(t, resellerID, models.RoleReseller))
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			after, err := repo.NewAccountRepo(db).FindByID(t.Context(), accountID)
			require.NoError(t, err)
			switch concurrent {
			case "suspension":
				require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
				require.Equal(t, "suspension_not_owned", errorCode(rec.Body.Bytes()))
				require.Equal(t, before.MainDomain, after.MainDomain)
				require.Equal(t, models.StatusSuspended, after.Status)
				require.Empty(t, after.SuspensionReason)
			case "settings":
				require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
				require.Equal(t, "changed.example.com", after.MainDomain)
				require.Equal(t, models.StatusSuspended, after.Status)
				require.Empty(t, after.SuspensionReason)
			case "foreign plan":
				require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
				require.Equal(t, "plan_not_assignable", errorCode(rec.Body.Bytes()))
				require.Equal(t, &otherPlan, after.PlanID)
				require.Equal(t, before.MainDomain, after.MainDomain)
			default:
				require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
				require.Equal(t, &planID, after.PlanID, "the requested plan must not be lost to the authorization snapshot")
				user, err := repo.NewUserRepo(db).FindByID(t.Context(), after.UserID)
				require.NoError(t, err)
				require.Equal(t, &planID, user.PlanID)
			}
		})
	}
}

// Neither a reseller nor an owner on the reseller routes may change an
// account that a running restore or migration holds.
func TestResellerAccountChangesWaitForRunningJobs(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID, events := setupRouterWithEvents(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	resellerID := seedReseller(t, db)
	planID := seedResellerPlan(t, db, resellerID)
	sourceNode, destNode := seedAllocNode(t, db, "203.0.113.40"), seedAllocNode(t, db, "203.0.113.41")
	var emitted []service.EventType
	for _, kind := range []service.EventType{service.EventAccountUpdated, service.EventTenantStatusChanged} {
		events.On(kind, func(_ context.Context, e service.Event) { emitted = append(emitted, e.Type) })
	}
	for _, job := range []string{"restore", "migration"} {
		t.Run(job, func(t *testing.T) {
			accountID := seedAccount(t, db, resellerID)
			_, err := db.Exec(`UPDATE accounts SET node_id=$2, status='suspended', suspension_reason='reseller'
				WHERE id=$1`, accountID, sourceNode)
			require.NoError(t, err)
			if job == "restore" {
				_, err = db.Exec(`INSERT INTO backup_restores (tenant_id, snapshot_id, status, phase)
					VALUES ($1, 'snap-busy', 'running', 'restoring')`, accountID)
			} else {
				_, err = db.Exec(`INSERT INTO account_migrations (account_id, source_node_id, dest_node_id, status, phase)
					VALUES ($1, $2, $3, 'running', 'backing_up')`, accountID, sourceNode, destNode)
			}
			require.NoError(t, err)
			before, err := repo.NewAccountRepo(db).FindByID(t.Context(), accountID)
			require.NoError(t, err)
			reseller, owner := makeToken(t, resellerID, models.RoleReseller), makeToken(t, ownerID, models.RoleOwner)
			path := "/accounts/" + accountID.String()
			for _, call := range []struct {
				method, path, token string
				body                any
			}{
				{"PUT", path, reseller, map[string]any{"main_domain": "changed.example.com", "override_max_domains": 1}},
				{"PUT", path, owner, map[string]any{"status": models.StatusActive}},
				{"PUT", path + "/plan", reseller, map[string]any{"plan_id": planID}},
				{"POST", path + "/activate", reseller, nil},
				{"POST", path + "/activate", owner, nil},
				{"POST", path + "/suspend", owner, nil},
			} {
				rec := serve(t, router, call.method, call.path, call.token, call.body)
				require.Equalf(t, http.StatusConflict, rec.Code, "%s %s: %s", call.method, call.path, rec.Body.String())
				require.Equal(t, "account_busy", errorCode(rec.Body.Bytes()))
			}
			after, err := repo.NewAccountRepo(db).FindByID(t.Context(), accountID)
			require.NoError(t, err)
			require.Equal(t, before, after, "a refused change must not write the account")
			require.Empty(t, emitted, "a refused change must not reach agents or webhooks")
		})
	}
}
