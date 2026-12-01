-- Fleet-level ACME registration settings. These keys are read by the
-- panel's fleet-config pusher and forwarded to every active agent via
-- SetFleetConfig (agent.v1.ProvisioningService). An empty value means
-- "agents fall back to their local agent.yaml's ssl.acme.email"; this
-- is the bootstrap state until an operator sets it from the admin UI.
--
-- Stored under the existing `ssl.acme.` namespace alongside future
-- fleet-level ACME knobs (provider override, default challenge type)
-- so admin UIs can render them as a single section.
INSERT INTO system_settings (key, value) VALUES
    ('ssl.acme.email', '')
ON CONFLICT (key) DO NOTHING;
