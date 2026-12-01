ALTER TABLE runtimes ADD COLUMN IF NOT EXISTS socket_path VARCHAR(255) NOT NULL DEFAULT '';

-- Older panels forward the stored path to agents without supplying a default.
-- Restore the fixed layout for every Unix runtime, including rows created
-- while this column was absent, so a rollback does not break their listeners.
UPDATE runtimes
SET socket_path = '{{.SocketDir}}/{{.Username}}.sock'
WHERE socket_type = 'unix' AND socket_path = '';
