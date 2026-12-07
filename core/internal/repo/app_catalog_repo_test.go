package repo_test

import (
	"database/sql"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/appmanifest"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// validTestManifest returns a minimal valid manifest (passes Validate).
func validTestManifest(slug string) appmanifest.Manifest {
	return appmanifest.Manifest{
		Slug:    slug,
		Name:    "Test App",
		Version: "1.0.0",
		Fetch: appmanifest.Fetch{
			URL:    "https://example.com/app.tar.gz",
			SHA256: "a3b4c5d6e7f8a3b4c5d6e7f8a3b4c5d6e7f8a3b4c5d6e7f8a3b4c5d6e7f8a3b4",
		},
		Setup:   "echo done",
		Success: appmanifest.Success{InstalledMarker: "wp-includes/version.php"},
	}
}

func TestAppCatalogCreateAndFindBySlug(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	slug := "test-app-" + uuid.NewString()[:8]
	r := repo.NewAppCatalogRepo(db)

	entry := &models.AppCatalog{
		Slug:        slug,
		Name:        "Test App",
		Version:     "1.0.0",
		Category:    "cms",
		Icon:        "https://example.com/icon.png",
		Description: "A test application",
		Enabled:     true,
		Manifest:    validTestManifest(slug),
	}

	t.Cleanup(func() {
		if entry.ID != uuid.Nil {
			_ = r.Delete(t.Context(), entry.ID)
		}
	})

	require.NoError(t, r.Create(t.Context(), entry))
	assert.NotEqual(t, uuid.Nil, entry.ID, "Create must populate ID via RETURNING")
	assert.False(t, entry.CreatedAt.IsZero(), "Create must populate CreatedAt")
	assert.False(t, entry.UpdatedAt.IsZero(), "Create must populate UpdatedAt")

	got, err := r.FindBySlug(t.Context(), slug)
	require.NoError(t, err)
	require.NotNil(t, got)

	assert.Equal(t, entry.ID, got.ID)
	assert.Equal(t, slug, got.Slug)
	assert.Equal(t, "Test App", got.Name)
	assert.Equal(t, "1.0.0", got.Version)
	assert.Equal(t, "cms", got.Category)
	assert.Equal(t, true, got.Enabled)

	// manifest must round-trip
	assert.Equal(t, slug, got.Manifest.Slug)
	assert.Equal(t, "https://example.com/app.tar.gz", got.Manifest.Fetch.URL)
	assert.Equal(t, "a3b4c5d6e7f8a3b4c5d6e7f8a3b4c5d6e7f8a3b4c5d6e7f8a3b4c5d6e7f8a3b4", got.Manifest.Fetch.SHA256)
}

func TestAppCatalogUpdate(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	slug := "upd-app-" + uuid.NewString()[:8]
	r := repo.NewAppCatalogRepo(db)

	entry := &models.AppCatalog{
		Slug:     slug,
		Name:     "Before Update",
		Version:  "1.0.0",
		Enabled:  true,
		Manifest: validTestManifest(slug),
	}

	t.Cleanup(func() {
		if entry.ID != uuid.Nil {
			_ = r.Delete(t.Context(), entry.ID)
		}
	})

	require.NoError(t, r.Create(t.Context(), entry))

	entry.Name = "After Update"
	entry.Version = "2.0.0"
	entry.Enabled = false
	entry.Manifest.Version = "2.0.0"

	require.NoError(t, r.Update(t.Context(), entry))

	got, err := r.FindByID(t.Context(), entry.ID)
	require.NoError(t, err)
	require.NotNil(t, got)

	assert.Equal(t, "After Update", got.Name)
	assert.Equal(t, "2.0.0", got.Version)
	assert.Equal(t, false, got.Enabled)
	assert.Equal(t, "2.0.0", got.Manifest.Version)
}

func TestAppCatalogDeleteReturnsErrNoRowsWhenMissing(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	r := repo.NewAppCatalogRepo(db)

	err := r.Delete(t.Context(), uuid.New())
	require.Error(t, err)
	assert.True(t, errors.Is(err, sql.ErrNoRows), "Delete of missing row must return sql.ErrNoRows, got: %v", err)
}

func TestAppCatalogUniqueSlug(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	slug := "dup-app-" + uuid.NewString()[:8]
	r := repo.NewAppCatalogRepo(db)

	first := &models.AppCatalog{
		Slug:     slug,
		Name:     "First",
		Version:  "1.0.0",
		Enabled:  true,
		Manifest: validTestManifest(slug),
	}

	t.Cleanup(func() {
		if first.ID != uuid.Nil {
			_ = r.Delete(t.Context(), first.ID)
		}
	})

	require.NoError(t, r.Create(t.Context(), first))

	second := &models.AppCatalog{
		Slug:     slug, // same slug — must fail
		Name:     "Second",
		Version:  "1.0.0",
		Enabled:  true,
		Manifest: validTestManifest(slug),
	}

	err := r.Create(t.Context(), second)
	require.Error(t, err, "second Create with duplicate slug must fail")
}

func TestListEnabledFiltersDisabled(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	r := repo.NewAppCatalogRepo(db)

	slugEnabled := "en-app-" + uuid.NewString()[:8]
	slugDisabled := "dis-app-" + uuid.NewString()[:8]

	enabled := &models.AppCatalog{
		Slug:     slugEnabled,
		Name:     "Enabled App",
		Version:  "1.0.0",
		Enabled:  true,
		Manifest: validTestManifest(slugEnabled),
	}
	disabled := &models.AppCatalog{
		Slug:     slugDisabled,
		Name:     "Disabled App",
		Version:  "1.0.0",
		Enabled:  false,
		Manifest: validTestManifest(slugDisabled),
	}

	t.Cleanup(func() {
		if enabled.ID != uuid.Nil {
			_ = r.Delete(t.Context(), enabled.ID)
		}
		if disabled.ID != uuid.Nil {
			_ = r.Delete(t.Context(), disabled.ID)
		}
	})

	require.NoError(t, r.Create(t.Context(), enabled))
	require.NoError(t, r.Create(t.Context(), disabled))

	list, err := r.ListEnabled(t.Context())
	require.NoError(t, err)

	var foundEnabled, foundDisabled bool
	for _, a := range list {
		if a.ID == enabled.ID {
			foundEnabled = true
		}
		if a.ID == disabled.ID {
			foundDisabled = true
		}
	}

	assert.True(t, foundEnabled, "ListEnabled must include the enabled entry")
	assert.False(t, foundDisabled, "ListEnabled must not include the disabled entry")
}
