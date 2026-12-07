package cpanel

import (
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/service"
)

// The importer names the new tenant after the cPanel account. A zero
// Importer has no repositories, so the error proves the name is refused
// before the import looks anything up or creates a login, on the dry run as
// well as on apply.
func TestImporterRejectsInvalidTenantUsername(t *testing.T) {
	for _, apply := range []bool{false, true} {
		for _, name := range []string{"root", "mysql", "systemd-journal", "_apt", "Bad"} {
			_, err := (&Importer{}).Import(t.Context(),
				&MigrationPlan{Username: name, MainDomain: "example.test"},
				ImportOptions{ResellerID: uuid.New(), Apply: apply})
			if !errors.Is(err, service.ErrInvalidTenantUsername) {
				t.Errorf("import %q (apply=%v): got %v, want ErrInvalidTenantUsername", name, apply, err)
			}
		}
	}
}

// A remote job imports the source account under its own name, so a name the
// agent would refuse fails when the job is created rather than hours later.
func TestCreateRejectsInvalidSourceUsername(t *testing.T) {
	for _, name := range []string{"root", "www-data", "Bad Name"} {
		store := &recordingStore{}
		svc := NewMigrationService(MigrationDeps{Store: store, Keyring: testKeyring(t)})
		in := validCreateInput()
		in.SourceUsername = name

		_, err := svc.Create(t.Context(), in)
		if !errors.Is(err, service.ErrInvalidTenantUsername) {
			t.Errorf("create %q: got %v, want ErrInvalidTenantUsername", name, err)
		}
		if store.inserted != nil {
			t.Errorf("create %q: the job was stored", name)
		}
	}
}
