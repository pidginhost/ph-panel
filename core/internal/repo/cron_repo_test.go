package repo_test

import (
	"testing"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func TestCronListByInstalledApp(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	accountID, domainID, cleanup := seedInstalledAppAccount(t, db)
	defer cleanup()

	// Create an installed_app row to link crons to.
	appRepo := repo.NewInstalledAppRepo(db)
	app := &models.InstalledApp{
		AccountID:   accountID,
		DomainID:    domainID,
		AppSlug:     "wordpress",
		AppVersion:  "6.5.0",
		InstallPath: "/cron-test",
		Status:      "ready",
	}
	if err := appRepo.Create(t.Context(), app); err != nil {
		t.Fatalf("create installed_app: %v", err)
	}

	cronRepo := repo.NewCronJobRepo(db)

	// Cron linked to the installed app.
	linked := &models.CronJob{
		AccountID:      accountID,
		Schedule:       "*/5 * * * *",
		Command:        "/usr/bin/php /var/www/wp-cron.php",
		Comment:        "wp-cron",
		Enabled:        true,
		InstalledAppID: &app.ID,
	}
	if err := cronRepo.Create(t.Context(), linked); err != nil {
		t.Fatalf("create linked cron: %v", err)
	}
	if linked.ID == uuid.Nil {
		t.Fatal("Create did not populate ID")
	}

	// Cron NOT linked to any installed app (standalone).
	standalone := &models.CronJob{
		AccountID: accountID,
		Schedule:  "0 * * * *",
		Command:   "/usr/bin/backup.sh",
		Comment:   "backup",
		Enabled:   true,
	}
	if err := cronRepo.Create(t.Context(), standalone); err != nil {
		t.Fatalf("create standalone cron: %v", err)
	}

	// ListByInstalledApp should return only the linked cron.
	list, err := cronRepo.ListByInstalledApp(t.Context(), app.ID)
	if err != nil {
		t.Fatalf("ListByInstalledApp: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("expected 1 cron for installed app, got %d", len(list))
	}
	if list[0].ID != linked.ID {
		t.Errorf("got wrong cron id: %s, want %s", list[0].ID, linked.ID)
	}
	if list[0].InstalledAppID == nil || *list[0].InstalledAppID != app.ID {
		t.Errorf("InstalledAppID mismatch: got %v, want %s", list[0].InstalledAppID, app.ID)
	}

	// ListByInstalledApp for an unknown ID should return empty, not error.
	empty, err := cronRepo.ListByInstalledApp(t.Context(), uuid.New())
	if err != nil {
		t.Fatalf("ListByInstalledApp unknown id: %v", err)
	}
	if len(empty) != 0 {
		t.Errorf("expected 0 results for unknown installed_app_id, got %d", len(empty))
	}
}
