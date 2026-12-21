package staticsite_test

import (
	"database/sql"
	"os"
	"strconv"
	"testing"

	_ "github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/staticsite"
)

// The three limits must be positive integers within the supported bounds.
func TestValidateSetting(t *testing.T) {
	maxima := map[string]int64{
		staticsite.SettingMaxArchiveBytes:   staticsite.MaxArchiveBytes,
		staticsite.SettingMaxExtractedBytes: staticsite.MaxExtractedBytes,
		staticsite.SettingMaxEntries:        staticsite.MaxEntries,
	}
	for key, max := range maxima {
		t.Run(key, func(t *testing.T) {
			for _, ok := range []string{"1", strconv.FormatInt(max, 10), strconv.FormatInt(max/2, 10)} {
				assert.NoError(t, staticsite.ValidateSetting(key, ok), ok)
			}
			for _, bad := range []string{"0", "-1", strconv.FormatInt(max+1, 10), "", "ten", "1.5", " 5", "1e3", "99999999999999999999"} {
				assert.ErrorIs(t, staticsite.ValidateSetting(key, bad), staticsite.ErrInvalidSettingValue, "%q", bad)
			}
		})
	}
	assert.ErrorIs(t, staticsite.ValidateSetting("static_sites.max_slice_bytes", "1"), staticsite.ErrUnknownSetting)
}

func openTestDB(t *testing.T) *sql.DB {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		t.Skip("DATABASE_URL not set")
	}
	db, err := sql.Open("postgres", url)
	require.NoError(t, err)
	if err := db.Ping(); err != nil {
		t.Skipf("database unavailable: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// The settings in force are the limits of the next deploy; an unset one
// is its default, and the slice is always 16 MiB.
func TestLoadLimits(t *testing.T) {
	db := openTestDB(t)
	settings := repo.NewSystemSettingsRepo(db)
	clear := func() {
		_, err := db.Exec(`DELETE FROM system_settings WHERE key IN ($1, $2, $3)`,
			staticsite.SettingMaxArchiveBytes, staticsite.SettingMaxExtractedBytes, staticsite.SettingMaxEntries)
		require.NoError(t, err)
	}
	clear()
	t.Cleanup(clear)

	got, err := staticsite.LoadLimits(t.Context(), settings)
	require.NoError(t, err)
	assert.Equal(t, staticsite.DefaultLimits(), got)

	require.NoError(t, settings.SetMany(t.Context(), map[string]string{
		staticsite.SettingMaxArchiveBytes: "1048576",
		staticsite.SettingMaxEntries:      "100",
	}))
	got, err = staticsite.LoadLimits(t.Context(), settings)
	require.NoError(t, err)
	assert.Equal(t, staticsite.Limits{
		ArchiveBytes: 1 << 20, ExtractedBytes: staticsite.MaxExtractedBytes, Entries: 100, SliceBytes: staticsite.SliceBytes,
	}, got)

	// A stored value the settings call would have refused is not used.
	require.NoError(t, settings.Set(t.Context(), staticsite.SettingMaxEntries, "60000"))
	_, err = staticsite.LoadLimits(t.Context(), settings)
	require.ErrorIs(t, err, staticsite.ErrInvalidSettingValue)
}

func TestLargeArchiveRequiresOperatorSetting(t *testing.T) {
	require.EqualValues(t, 512<<20, staticsite.DefaultLimits().ArchiveBytes)
	require.NoError(t, staticsite.ValidateSetting(staticsite.SettingMaxArchiveBytes, "1153433600"))
	require.Error(t, staticsite.ValidateSetting(staticsite.SettingMaxArchiveBytes, "1153433601"))
}
