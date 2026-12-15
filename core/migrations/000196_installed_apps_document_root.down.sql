-- The recorded folders are lost. Applying the up migration again derives
-- them from the audit trail, which leaves some of them unknown.
ALTER TABLE installed_apps DROP COLUMN document_root;
