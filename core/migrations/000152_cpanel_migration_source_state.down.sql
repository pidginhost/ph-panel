ALTER TABLE cpanel_migrations
    DROP COLUMN IF EXISTS archive_name,
    DROP COLUMN IF EXISTS backup_baseline,
    DROP COLUMN IF EXISTS backup_pid,
    DROP COLUMN IF EXISTS source_ftp_user;
