-- New accounts default to PHP 8.5. Ubuntu 26.04 ships only 8.5, and 8.5
-- installs on every other supported distro, so it is the one version a
-- new tenant can always run. Existing accounts keep the version stored on
-- their row.
ALTER TABLE accounts ALTER COLUMN runtime_version SET DEFAULT '8.5';
