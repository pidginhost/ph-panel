-- Remove the historical owner only when the entire seeded identity is
-- untouched and no owned row would block or cascade with it. The demo
-- users from 000014 originally referenced this owner, so an unconditional
-- DELETE here prevented later cleanup migrations from running on legacy
-- installs.
DELETE FROM users u
 WHERE u.email = 'admin@phpanel.local'
   AND u.username = 'admin'
   AND u.password_hash = '$2a$10$lTC0f.gUdVl7hoJdVDBxJexDdv7EMj8zcxjikgOH59qYRoMMiDPRe'
   AND u.role = 'owner'
   AND u.display_name = 'Server Admin'
   AND u.status = 'active'
   AND u.last_login_at IS NULL
   AND u.plan_id IS NULL
   AND u.totp_secret IS NULL
   AND u.totp_enabled = FALSE
   AND u.backup_codes IS NULL
   AND u.allowed_node_ids IS NULL
   AND u.created_at = u.updated_at
   AND NOT EXISTS (SELECT 1 FROM accounts a WHERE a.user_id = u.id OR a.reseller_id = u.id)
   AND NOT EXISTS (SELECT 1 FROM users child WHERE child.parent_id = u.id)
   AND NOT EXISTS (SELECT 1 FROM plans p WHERE p.created_by = u.id)
   AND NOT EXISTS (SELECT 1 FROM api_tokens t WHERE t.user_id = u.id)
   AND NOT EXISTS (SELECT 1 FROM preferences p WHERE p.user_id = u.id)
   AND NOT EXISTS (SELECT 1 FROM whitelabel_settings w WHERE w.user_id = u.id);

-- If the row was repurposed or still owns data, keep it but revoke the
-- published password. Status checks also invalidate existing JWTs.
UPDATE users
   SET password_hash = '!disabled-published-owner-credential',
       status = 'suspended',
       updated_at = NOW()
 WHERE password_hash = '$2a$10$lTC0f.gUdVl7hoJdVDBxJexDdv7EMj8zcxjikgOH59qYRoMMiDPRe';
