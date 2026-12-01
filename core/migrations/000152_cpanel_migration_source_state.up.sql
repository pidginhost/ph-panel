-- Source-side state for the attempt a job is currently making.
--
-- preparing_source mints an FTP credential, triggers a backup, and learns the
-- archive's name; staging then needs all three. Every phase is re-entrant, so
-- a job reclaimed after a panel restart has to find that state on the row
-- rather than mint a second credential and trigger a second backup.
ALTER TABLE cpanel_migrations
    ADD COLUMN IF NOT EXISTS source_ftp_user   TEXT   NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS backup_pid        TEXT   NOT NULL DEFAULT '',
    -- The archives present before this attempt started its backup. Polling
    -- excludes them, so a source that has been migrated before cannot hand
    -- back an earlier archive as if it were this attempt's.
    ADD COLUMN IF NOT EXISTS backup_baseline   TEXT[] NOT NULL DEFAULT '{}',
    ADD COLUMN IF NOT EXISTS archive_name      TEXT   NOT NULL DEFAULT '';
