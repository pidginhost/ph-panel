-- Only replace the unmodified seed. Operator manifests and newer releases
-- are not owned by this migration; enabled and installed sites stay unchanged.
-- Nextcloud 33 supports PHP 8.5 while retaining existing PHP 8.3/8.4 nodes.
WITH seed AS (
    SELECT '{
  "slug": "nextcloud",
  "name": "Nextcloud",
  "version": "32.0.12",
  "category": "productivity",
  "icon": "nextcloud",
  "description": "Self-hosted content-collaboration platform (files, calendar, contacts). Installs Nextcloud with a dedicated database.",
  "requirements": {
    "database": {
      "engine": "mariadb",
      "required": true
    },
    "php_extensions": [
      "gd",
      "curl",
      "mbstring",
      "intl",
      "bcmath",
      "zip",
      "pdo_mysql"
    ]
  },
  "fetch": {
    "url": "https://download.nextcloud.com/server/releases/nextcloud-32.0.12.zip",
    "sha256": "92ef2e856aadeecf5f9bb2dfd118f628b454e489c1c21d8e735e3c5568217876",
    "strip_components": 1
  },
  "inputs": [
    {
      "key": "admin_user",
      "label": "Admin username",
      "type": "text",
      "required": true,
      "default": "admin"
    },
    {
      "key": "admin_password",
      "label": "Admin password",
      "type": "password",
      "required": true,
      "secret": true
    }
  ],
  "env": {
    "PATH": "/usr/local/bin:/usr/bin:/bin"
  },
  "setup": "set -e\ncommand -v php8.4 >/dev/null 2>&1 || { echo ''php8.4 not found on node''; exit 1; }\ncd \"$DOCROOT\"\nmkdir -p \"$DOCROOT/data\"\nchmod 750 \"$DOCROOT/data\"\nphp8.4 \"$DOCROOT/occ\" maintenance:install --database mysql --database-name \"$DB_NAME\" --database-user \"$DB_USER\" --database-pass \"$DB_PASSWORD\" --database-host \"$DB_HOST\" --admin-user \"$INPUT_ADMIN_USER\" --admin-pass \"$INPUT_ADMIN_PASSWORD\" --data-dir \"$DOCROOT/data\"\nphp8.4 \"$DOCROOT/occ\" config:system:set trusted_domains 1 --value=\"$SITE_DOMAIN\"\nphp8.4 \"$DOCROOT/occ\" config:system:set overwrite.cli.url --value=\"$SITE_URL\"\nphp8.4 \"$DOCROOT/occ\" config:system:set overwriteprotocol --value=\"https\"\nWEBROOT=$(printf ''%s'' \"$SITE_URL\" | sed -E ''s#^https?://[^/]+##'')\n[ -n \"$WEBROOT\" ] && php8.4 \"$DOCROOT/occ\" config:system:set overwritewebroot --value=\"$WEBROOT\" || true\nphp8.4 \"$DOCROOT/occ\" background:cron\ntouch \"$DOCROOT/.phpanel-nextcloud-installed\"\n",
  "cron": [
    {
      "schedule": "*/5 * * * *",
      "command": "/usr/bin/php8.4 -f {{ docroot }}/cron.php",
      "comment": "Nextcloud background jobs (auto-created)"
    }
  ],
  "success": {
    "installed_marker": ".phpanel-nextcloud-installed",
    "url_template": "{{ site.url }}"
  }
}'::jsonb AS previous,
           '{
  "slug": "nextcloud",
  "name": "Nextcloud",
  "version": "33.0.9",
  "category": "productivity",
  "icon": "nextcloud",
  "description": "Self-hosted content-collaboration platform (files, calendar, contacts). Installs Nextcloud with a dedicated database.",
  "requirements": {
    "database": {
      "engine": "mariadb",
      "required": true
    },
    "php_extensions": [
      "gd",
      "curl",
      "mbstring",
      "intl",
      "bcmath",
      "zip",
      "pdo_mysql"
    ]
  },
  "fetch": {
    "url": "https://download.nextcloud.com/server/releases/nextcloud-33.0.9.zip",
    "sha256": "fa8ec03b2ccd3261c127b36fbf85d13b13b474051f7787b90239f0fcf2bf9e70",
    "strip_components": 1
  },
  "inputs": [
    {
      "key": "admin_user",
      "label": "Admin username",
      "type": "text",
      "required": true,
      "default": "admin"
    },
    {
      "key": "admin_password",
      "label": "Admin password",
      "type": "password",
      "required": true,
      "secret": true
    }
  ],
  "env": {
    "PATH": "/usr/local/bin:/usr/bin:/bin"
  },
  "setup": "set -e\ncd \"$DOCROOT\"\nmkdir -p \"$DOCROOT/data\"\nchmod 750 \"$DOCROOT/data\"\n/bin/sh \"$DOCROOT/.phpanel-nextcloud-php\" \"$DOCROOT/occ\" maintenance:install --database mysql --database-name \"$DB_NAME\" --database-user \"$DB_USER\" --database-pass \"$DB_PASSWORD\" --database-host \"$DB_HOST\" --admin-user \"$INPUT_ADMIN_USER\" --admin-pass \"$INPUT_ADMIN_PASSWORD\" --data-dir \"$DOCROOT/data\"\n/bin/sh \"$DOCROOT/.phpanel-nextcloud-php\" \"$DOCROOT/occ\" config:system:set trusted_domains 1 --value=\"$SITE_DOMAIN\"\n/bin/sh \"$DOCROOT/.phpanel-nextcloud-php\" \"$DOCROOT/occ\" config:system:set overwrite.cli.url --value=\"$SITE_URL\"\n/bin/sh \"$DOCROOT/.phpanel-nextcloud-php\" \"$DOCROOT/occ\" config:system:set overwriteprotocol --value=\"https\"\nWEBROOT=$(printf ''%s'' \"$SITE_URL\" | sed -E ''s#^https?://[^/]+##'')\nif [ -n \"$WEBROOT\" ]; then\n    /bin/sh \"$DOCROOT/.phpanel-nextcloud-php\" \"$DOCROOT/occ\" config:system:set overwritewebroot --value=\"$WEBROOT\"\nfi\n/bin/sh \"$DOCROOT/.phpanel-nextcloud-php\" \"$DOCROOT/occ\" background:cron\ntouch \"$DOCROOT/.phpanel-nextcloud-installed\"\n",
  "cron": [
    {
      "schedule": "*/5 * * * *",
      "command": "/bin/sh {{ docroot }}/.phpanel-nextcloud-php -f {{ docroot }}/cron.php",
      "comment": "Nextcloud background jobs (auto-created)"
    }
  ],
  "success": {
    "installed_marker": ".phpanel-nextcloud-installed",
    "url_template": "{{ site.url }}"
  },
  "files": [
    {
      "path": ".phpanel-nextcloud-php",
      "template": "#!/bin/sh\n# Setup and cron must also work on nodes serving existing PHP 8.3/8.4 tenants.\nfor php in /usr/bin/php8.5 /opt/remi/php85/root/usr/bin/php /usr/bin/php8.4 /opt/remi/php84/root/usr/bin/php /usr/bin/php8.3 /opt/remi/php83/root/usr/bin/php; do\n    if [ -x \"$php\" ]; then\n        exec \"$php\" \"$@\"\n    fi\ndone\necho ''No supported PHP CLI found (requires PHP 8.3, 8.4 or 8.5)'' >&2\nexit 1\n"
    }
  ]
}'::jsonb AS replacement
)
UPDATE app_catalog AS app
   SET version = seed.replacement->>'version',
       manifest = seed.replacement,
       updated_at = now()
  FROM seed
 WHERE app.slug = 'nextcloud'
   AND app.version = seed.previous->>'version'
   AND app.manifest = seed.previous;
