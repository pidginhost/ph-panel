-- The recorded folders and the results of installs and uninstalls are lost.
-- Applying the up migration again derives the folders again, which leaves
-- some of them unknown.
ALTER TABLE databases
    DROP COLUMN files_state,
    DROP COLUMN document_root;
