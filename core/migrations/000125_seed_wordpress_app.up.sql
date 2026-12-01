INSERT INTO app_catalog (slug, name, version, category, icon, description, enabled, manifest)
VALUES (
  'wordpress',
  'WordPress',
  '6.8.2',
  'cms',
  'wordpress',
  'The world''s most popular CMS — installs WordPress with an auto-provisioned database.',
  TRUE,
  '{"slug":"wordpress","name":"WordPress","version":"6.8.2","category":"cms","icon":"wordpress","description":"The world''s most popular CMS — installs WordPress with an auto-provisioned database.","requirements":{"database":{"engine":"mariadb","required":true}},"fetch":{"url":"https://wordpress.org/wordpress-6.8.2.tar.gz","sha256":"d85a72e392bfe866816b3c2ebc6a44699072aa50cc3a620f1c4ed2f13b645e2b","strip_components":1},"inputs":[{"key":"title","label":"Site title","type":"text","required":true},{"key":"admin_user","label":"Admin username","type":"text","required":true,"default":"admin"},{"key":"admin_email","label":"Admin email","type":"email","required":true},{"key":"admin_password","label":"Admin password","type":"password","required":true,"secret":true}],"sizing":{"default":"small","presets":[{"level":"small","note":"Up to ~10k visits/mo.","apply":{}},{"level":"medium","note":"~10-100k visits/mo.","apply":{}},{"level":"high","note":"100k+ visits/mo.","apply":{}}]},"env":{"PATH":"/usr/local/bin:/usr/bin:/bin"},"files":[{"path":"wp-config.php","template":"<?php\ndefine( ''DB_NAME'', ''{{ db.name }}'' );\ndefine( ''DB_USER'', ''{{ db.user }}'' );\ndefine( ''DB_PASSWORD'', ''{{ db.password }}'' );\ndefine( ''DB_HOST'', ''{{ db.host }}'' );\ndefine( ''DB_CHARSET'', ''utf8mb4'' );\ndefine( ''DB_COLLATE'', '''' );\n$table_prefix = ''wp_'';\ndefine( ''AUTH_KEY'',         ''%%AUTH_KEY%%'' );\ndefine( ''SECURE_AUTH_KEY'',  ''%%SECURE_AUTH_KEY%%'' );\ndefine( ''LOGGED_IN_KEY'',    ''%%LOGGED_IN_KEY%%'' );\ndefine( ''NONCE_KEY'',        ''%%NONCE_KEY%%'' );\ndefine( ''AUTH_SALT'',        ''%%AUTH_SALT%%'' );\ndefine( ''SECURE_AUTH_SALT'', ''%%SECURE_AUTH_SALT%%'' );\ndefine( ''LOGGED_IN_SALT'',   ''%%LOGGED_IN_SALT%%'' );\ndefine( ''NONCE_SALT'',       ''%%NONCE_SALT%%'' );\ndefine( ''WP_DEBUG'', false );\ndefine( ''WPLANG'', ''en_US'' );\nif ( ! defined( ''ABSPATH'' ) ) { define( ''ABSPATH'', __DIR__ . ''/'' ); }\nrequire_once ABSPATH . ''wp-settings.php'';\n"}],"setup":"set -e\ncommand -v wp >/dev/null 2>&1 || { echo ''wp-cli not found on node''; exit 1; }\nfor name in AUTH_KEY SECURE_AUTH_KEY LOGGED_IN_KEY NONCE_KEY AUTH_SALT SECURE_AUTH_SALT LOGGED_IN_SALT NONCE_SALT; do\n  val=$(openssl rand -hex 32)\n  sed -i \"s|%%${name}%%|${val}|\" \"$DOCROOT/wp-config.php\"\ndone\nchmod 640 \"$DOCROOT/wp-config.php\"\nwp core install --path=\"$DOCROOT\" --url=\"$SITE_URL\" --title=\"$INPUT_TITLE\" --admin_user=\"$INPUT_ADMIN_USER\" --admin_email=\"$INPUT_ADMIN_EMAIL\" --admin_password=\"$INPUT_ADMIN_PASSWORD\" --skip-email\ntouch \"$DOCROOT/.phpanel-wp-installed\"\n","success":{"installed_marker":".phpanel-wp-installed","url_template":"{{ site.url }}/wp-admin/"}}'::jsonb
)
ON CONFLICT (slug) DO UPDATE
  SET name        = EXCLUDED.name,
      version     = EXCLUDED.version,
      category    = EXCLUDED.category,
      icon        = EXCLUDED.icon,
      description = EXCLUDED.description,
      manifest    = EXCLUDED.manifest,
      updated_at  = now();
