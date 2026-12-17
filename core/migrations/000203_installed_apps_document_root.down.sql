-- The recorded folders are lost. Applying the up migration again fills in
-- only some of them and leaves the others unknown.
ALTER TABLE installed_apps
    DROP COLUMN document_root,
    DROP COLUMN wrote_nothing;
