-- The agent places every tenant runtime socket itself and refuses a runtime
-- definition whose socket_path renders anywhere else. The panel pushes the
-- one accepted template for unix-socket runtimes, so a per-runtime path is
-- no longer stored.
ALTER TABLE runtimes DROP COLUMN IF EXISTS socket_path;
