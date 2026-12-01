-- Optional host features the agent reports it can currently serve, as
-- stable lowercase tokens ('waf'). Agent-reported host state rather than
-- panel configuration, so it belongs on node_health next to the other
-- per-heartbeat facts and is refreshed on every beat.
--
-- Empty is the safe default: it means "no optional features", which is
-- also what an agent too old to send the field reports. The panel gates
-- tenant-facing controls on this list, so a missing token must never be
-- read as "unknown, assume available".
ALTER TABLE node_health ADD COLUMN capabilities TEXT[] NOT NULL DEFAULT '{}';
