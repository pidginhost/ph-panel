-- Seed the Nextcloud app into the catalog. Nextcloud 32.0.12, dedicated DB.
-- Uses the .zip archive (the engine's extractor supports gzip + zip, not bzip2).
INSERT INTO app_catalog (slug, name, version, category, icon, description, enabled, manifest)
VALUES (
  'nextcloud',
  'Nextcloud',
  '32.0.12',
  'productivity',
  'nextcloud',
  'Self-hosted content-collaboration platform (files, calendar, contacts). Installs Nextcloud with a dedicated database.',
  TRUE,
  '{"slug":"nextcloud","name":"Nextcloud","version":"32.0.12","category":"productivity","icon":"nextcloud","description":"Self-hosted content-collaboration platform (files, calendar, contacts). Installs Nextcloud with a dedicated database.","requirements":{"database":{"engine":"mariadb","required":true},"php_extensions":["gd","curl","mbstring","intl","bcmath","zip","pdo_mysql"]},"fetch":{"url":"https://download.nextcloud.com/server/releases/nextcloud-32.0.12.zip","sha256":"92ef2e856aadeecf5f9bb2dfd118f628b454e489c1c21d8e735e3c5568217876","strip_components":1},"inputs":[{"key":"admin_user","label":"Admin username","type":"text","required":true,"default":"admin"},{"key":"admin_password","label":"Admin password","type":"password","required":true,"secret":true}],"env":{"PATH":"/usr/local/bin:/usr/bin:/bin"},"setup":"set -e\ncommand -v php8.4 >/dev/null 2>&1 || { echo ''php8.4 not found on node''; exit 1; }\ncd \"$DOCROOT\"\nmkdir -p \"$DOCROOT/data\"\nchmod 750 \"$DOCROOT/data\"\nphp8.4 \"$DOCROOT/occ\" maintenance:install --database mysql --database-name \"$DB_NAME\" --database-user \"$DB_USER\" --database-pass \"$DB_PASSWORD\" --database-host \"$DB_HOST\" --admin-user \"$INPUT_ADMIN_USER\" --admin-pass \"$INPUT_ADMIN_PASSWORD\" --data-dir \"$DOCROOT/data\"\nphp8.4 \"$DOCROOT/occ\" config:system:set trusted_domains 1 --value=\"$SITE_DOMAIN\"\nphp8.4 \"$DOCROOT/occ\" config:system:set overwrite.cli.url --value=\"$SITE_URL\"\nphp8.4 \"$DOCROOT/occ\" config:system:set overwriteprotocol --value=\"https\"\nWEBROOT=$(printf ''%s'' \"$SITE_URL\" | sed -E ''s#^https?://[^/]+##'')\n[ -n \"$WEBROOT\" ] && php8.4 \"$DOCROOT/occ\" config:system:set overwritewebroot --value=\"$WEBROOT\" || true\nphp8.4 \"$DOCROOT/occ\" background:cron\ntouch \"$DOCROOT/.phpanel-nextcloud-installed\"\n","cron":[{"schedule":"*/5 * * * *","command":"/usr/bin/php8.4 -f {{ docroot }}/cron.php","comment":"Nextcloud background jobs (auto-created)"}],"success":{"installed_marker":".phpanel-nextcloud-installed","url_template":"{{ site.url }}"}}'::jsonb
)
ON CONFLICT (slug) DO UPDATE
  SET name        = EXCLUDED.name,
      version     = EXCLUDED.version,
      category    = EXCLUDED.category,
      icon        = EXCLUDED.icon,
      description = EXCLUDED.description,
      manifest    = EXCLUDED.manifest,
      updated_at  = now();
