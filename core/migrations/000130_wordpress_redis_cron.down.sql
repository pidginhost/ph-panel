-- Migration 000130 DOWN: Restore pre-130 WordPress manifest files/setup and remove cron key

UPDATE app_catalog
SET manifest = jsonb_set(
    jsonb_set(
        (manifest #- '{cron}'),
        '{files}',
        '[{"path":"wp-config.php","template":"<?php\ndefine( ''DB_NAME'', ''{{ db.name }}'' );\ndefine( ''DB_USER'', ''{{ db.user }}'' );\ndefine( ''DB_PASSWORD'', ''{{ db.password }}'' );\ndefine( ''DB_HOST'', ''{{ db.host }}'' );\ndefine( ''DB_CHARSET'', ''utf8mb4'' );\ndefine( ''DB_COLLATE'', '''' );\n$table_prefix = ''{{ db.table_prefix }}'';\ndefine( ''AUTH_KEY'',         ''%%AUTH_KEY%%'' );\ndefine( ''SECURE_AUTH_KEY'',  ''%%SECURE_AUTH_KEY%%'' );\ndefine( ''LOGGED_IN_KEY'',    ''%%LOGGED_IN_KEY%%'' );\ndefine( ''NONCE_KEY'',        ''%%NONCE_KEY%%'' );\ndefine( ''AUTH_SALT'',        ''%%AUTH_SALT%%'' );\ndefine( ''SECURE_AUTH_SALT'', ''%%SECURE_AUTH_SALT%%'' );\ndefine( ''LOGGED_IN_SALT'',   ''%%LOGGED_IN_SALT%%'' );\ndefine( ''NONCE_SALT'',       ''%%NONCE_SALT%%'' );\ndefine( ''WP_DEBUG'', false );\ndefine( ''WPLANG'', ''en_US'' );\nif ( ! defined( ''ABSPATH'' ) ) { define( ''ABSPATH'', __DIR__ . ''/'' ); }\nrequire_once ABSPATH . ''wp-settings.php'';\n"}]'::jsonb
    ),
    '{setup}',
    '"set -e\ncommand -v wp >/dev/null 2>&1 || { echo ''wp-cli not found on node''; exit 1; }\nfor name in AUTH_KEY SECURE_AUTH_KEY LOGGED_IN_KEY NONCE_KEY AUTH_SALT SECURE_AUTH_SALT LOGGED_IN_SALT NONCE_SALT; do\n  val=$(openssl rand -hex 32)\n  sed -i \"s|%%${name}%%|${val}|\" \"$DOCROOT/wp-config.php\"\ndone\nchmod 640 \"$DOCROOT/wp-config.php\"\nwp core install --path=\"$DOCROOT\" --url=\"$SITE_URL\" --title=\"$INPUT_TITLE\" --admin_user=\"$INPUT_ADMIN_USER\" --admin_email=\"$INPUT_ADMIN_EMAIL\" --admin_password=\"$INPUT_ADMIN_PASSWORD\" --skip-email\ntouch \"$DOCROOT/.phpanel-wp-installed\"\n"'::jsonb
),
updated_at = now()
WHERE slug = 'wordpress';
