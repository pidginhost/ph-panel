DELETE FROM system_settings WHERE key IN (
    'agent.update.target_version',
    'agent.update.channel'
);
