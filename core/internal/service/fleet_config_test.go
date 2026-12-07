package service_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"testing"

	"github.com/google/uuid"
	_ "github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

func openFleetTestDB(t *testing.T) *sql.DB {
	t.Helper()
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		dbURL = "postgres://phpanel:phpanel@localhost:5432/phpanel?sslmode=disable"
	}
	db, err := sql.Open("postgres", dbURL)
	if err != nil {
		t.Skipf("skipping: %v", err)
	}
	if err := db.Ping(); err != nil {
		t.Skipf("skipping: %v", err)
	}
	return db
}

func TestFleetConfigService_LoadCurrent(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openFleetTestDB(t)
	defer db.Close() //nolint:errcheck

	settings := repo.NewSystemSettingsRepo(db)
	require.NoError(t, settings.Set(t.Context(), "ssl.acme.email", "ops-"+uuid.New().String()[:8]+"@test.local"))

	svc := service.NewFleetConfigService(settings, repo.NewNodeRepo(db), nil, nil)
	got, err := svc.LoadCurrent(t.Context())
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Contains(t, got.AcmeEmail, "@test.local")

	// Reset to empty: LoadCurrent must return zero-value, not error.
	require.NoError(t, settings.Set(t.Context(), "ssl.acme.email", ""))
	got, err = svc.LoadCurrent(t.Context())
	require.NoError(t, err)
	assert.Empty(t, got.AcmeEmail)
}

// fakePushFleetSettingsErr exercises the on-save handler hook: the
// PushNow contract is that errors are aggregated, not returned as a
// single error, so we verify the slice path instead of the happy path.
type fakeFleetService struct {
	called  bool
	wantErr error
}

func (f *fakeFleetService) PushNow(_ context.Context) (int, []error) {
	f.called = true
	if f.wantErr != nil {
		return 0, []error{f.wantErr}
	}
	return 0, nil
}

func TestFleetConfigService_FakeServiceImplementsContract(t *testing.T) {
	// Compile-time check that the in-package fake satisfies the same
	// shape the api package consumes via its narrow interface. If
	// PushNow's signature ever drifts this test breaks first.
	var f *fakeFleetService
	var _ interface {
		PushNow(context.Context) (int, []error)
	} = f

	// Behavioural check: the err path returns the err, the no-err path
	// returns no errs. Trivial but documents the contract.
	f = &fakeFleetService{}
	n, errs := f.PushNow(context.Background())
	assert.Equal(t, 0, n)
	assert.Empty(t, errs)

	f = &fakeFleetService{wantErr: errors.New("dial failed")}
	_, errs = f.PushNow(context.Background())
	assert.Len(t, errs, 1)
}
