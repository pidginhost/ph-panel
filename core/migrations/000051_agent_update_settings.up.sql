-- Fleet-level agent update settings. The panel-side
-- service.FleetConfigService reads these on every push and
-- includes them in the SetFleetConfig RPC; agents persist them
-- in fleetcfg and the update reconciler on each agent acts on
-- the version pin.
--
-- agent.update.target_version: the version string agents converge
--   on (e.g. "0.8.2"). Empty means "no pin, leave installed
--   version alone." Set via admin SPA "Promote" action.
--
-- agent.update.channel: "stable" or "beta". Today the agent's
--   apt/yum source list determines what's installable; this
--   field is recorded so panel and agent stay in sync about
--   which versions.json the panel queries from
--   mirrors.pidginhost.com.
INSERT INTO system_settings (key, value) VALUES
    ('agent.update.target_version', ''),
    ('agent.update.channel', 'stable')
ON CONFLICT (key) DO NOTHING;
