package staticsite

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// Installation settings that lower the upload limits. Each is a positive
// whole number no larger than its default.
const (
	SettingMaxArchiveBytes   = "static_sites.max_archive_bytes"
	SettingMaxExtractedBytes = "static_sites.max_extracted_bytes"
	SettingMaxEntries        = "static_sites.max_entries"
)

var (
	// ErrUnknownSetting: a key under static_sites. that is not a limit.
	ErrUnknownSetting = errors.New("unknown static site setting")
	// ErrInvalidSettingValue: a limit that is not a positive whole number
	// no larger than its default.
	ErrInvalidSettingValue = errors.New("a static site limit must be a positive whole number no larger than its default")
)

// settingMaxima are the defaults, which are also the upper bounds.
var settingMaxima = map[string]int64{
	SettingMaxArchiveBytes:   MaxArchiveBytes,
	SettingMaxExtractedBytes: MaxExtractedBytes,
	SettingMaxEntries:        MaxEntries,
}

// ValidateSetting checks a value for one of the limit settings.
func ValidateSetting(key, value string) error {
	_, err := parseSetting(key, value)
	return err
}

func parseSetting(key, value string) (int64, error) {
	max, ok := settingMaxima[key]
	if !ok {
		return 0, fmt.Errorf("%w: %s", ErrUnknownSetting, key)
	}
	n, err := strconv.ParseInt(value, 10, 64)
	if err != nil || n <= 0 || n > max {
		return 0, fmt.Errorf("%w: %s", ErrInvalidSettingValue, key)
	}
	return n, nil
}

// LoadLimits returns the limits a deploy gets now: the settings in force,
// and the default for each one not set. The node holds the same defaults
// as upper bounds.
func LoadLimits(ctx context.Context, settings *repo.SystemSettingsRepo) (Limits, error) {
	stored, err := settings.GetByPrefix(ctx, "static_sites.")
	if err != nil {
		return Limits{}, fmt.Errorf("load static site limits: %w", err)
	}
	limits := DefaultLimits()
	for key, target := range map[string]*int64{
		SettingMaxArchiveBytes:   &limits.ArchiveBytes,
		SettingMaxExtractedBytes: &limits.ExtractedBytes,
	} {
		if value, ok := stored[key]; ok {
			if *target, err = parseSetting(key, value); err != nil {
				return Limits{}, err
			}
		}
	}
	if value, ok := stored[SettingMaxEntries]; ok {
		n, err := parseSetting(SettingMaxEntries, value)
		if err != nil {
			return Limits{}, err
		}
		limits.Entries = int(n)
	}
	return limits, nil
}
