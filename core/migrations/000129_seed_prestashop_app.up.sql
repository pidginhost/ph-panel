-- PrestaShop 8.2.0 manifest seed.
--
-- Redis: PrestaShop 8.2 has no CacheRedis class in core (only Memcache/Memcached/APC/XCache).
--        Redis integration is available only via third-party modules post-install.
--        Redis block omitted — cannot be configured non-interactively for 8.2.
--
-- Cron: PrestaShop has no token-less CLI task runner. Its ps_cronjobs module exposes
--       token-based HTTP URLs (not a clean CLI command). bin/console in 8.2 includes
--       no scheduled-task runner. cron is set to [] (empty). Per-store scheduled tasks
--       require manual cron setup with the ps_cronjobs token after install.
--
-- Table prefix: shared DB requires {{ db.table_prefix }} in files or env;
--               it is exposed as env var DB_TABLE_PREFIX and passed to --prefix.
INSERT INTO app_catalog (slug, name, version, category, icon, description, enabled, manifest)
VALUES (
  'prestashop',
  'PrestaShop',
  '8.2.0',
  'ecommerce',
  'prestashop',
  'A leading open-source e-commerce platform — installs PrestaShop with an auto-provisioned database.',
  TRUE,
  '{"slug":"prestashop","name":"PrestaShop","version":"8.2.0","category":"ecommerce","icon":"prestashop","description":"A leading open-source e-commerce platform — installs PrestaShop with an auto-provisioned database.","requirements":{"database":{"engine":"mariadb","required":true,"shared":true}},"fetch":{"url":"https://github.com/PrestaShop/PrestaShop/releases/download/8.2.0/prestashop_8.2.0.zip","sha256":"d512d05ffa30dcde9819b6a867694fa24b447ae32acaded6cce9d19472bc9cd1","strip_components":0},"inputs":[{"key":"shop_name","label":"Shop name","type":"text","required":true},{"key":"admin_firstname","label":"Admin first name","type":"text","required":true,"default":"Shop"},{"key":"admin_lastname","label":"Admin last name","type":"text","required":true,"default":"Admin"},{"key":"admin_email","label":"Admin email","type":"email","required":true},{"key":"admin_password","label":"Admin password","type":"password","required":true,"secret":true}],"env":{"PATH":"/usr/local/bin:/usr/bin:/bin","DB_TABLE_PREFIX":"{{db.table_prefix}}"},"setup":"set -e\ncommand -v php8.3 >/dev/null 2>&1 || { echo ''php8.3 not found on node''; exit 1; }\ncd \"$DOCROOT\"\nphp8.3 -r ''$z=new ZipArchive; if($z->open(\"prestashop.zip\")!==true){fwrite(STDERR,\"open prestashop.zip failed\\n\");exit(1);} $z->extractTo(\".\"); $z->close();''\nrm -f prestashop.zip index.php Install_PrestaShop.html\nphp8.3 install/index_cli.php \\\n  --domain=\"$SITE_DOMAIN\" --db_server=\"$DB_HOST\" --db_name=\"$DB_NAME\" \\\n  --db_user=\"$DB_USER\" --db_password=\"$DB_PASSWORD\" --prefix=\"$DB_TABLE_PREFIX\" \\\n  --name=\"$INPUT_SHOP_NAME\" --firstname=\"$INPUT_ADMIN_FIRSTNAME\" --lastname=\"$INPUT_ADMIN_LASTNAME\" \\\n  --email=\"$INPUT_ADMIN_EMAIL\" --password=\"$INPUT_ADMIN_PASSWORD\" \\\n  --language=en --country=us --ssl=1 --rewrite=1 --fixtures=0\nrm -rf install\nADMINDIR=\"admin_$(openssl rand -hex 4)\"\n[ -d admin ] && mv admin \"$ADMINDIR\"\ntouch \"$DOCROOT/.phpanel-prestashop-installed\"\n","cron":[],"success":{"installed_marker":".phpanel-prestashop-installed","url_template":"{{ site.url }}"}}'::jsonb
)
ON CONFLICT (slug) DO UPDATE
  SET name        = EXCLUDED.name,
      version     = EXCLUDED.version,
      category    = EXCLUDED.category,
      icon        = EXCLUDED.icon,
      description = EXCLUDED.description,
      manifest    = EXCLUDED.manifest,
      updated_at  = now();
