-- Migration 000132: WordPress manifest — inject WP_REDIS_USERNAME / WP_REDIS_PASSWORD
-- Inside the Redis block, after WP_REDIS_PREFIX and before wp redis enable, add two
-- conditional wp-config-set calls that wire per-tenant ACL credentials when provided
-- by the agent (REDIS_USER / REDIS_PASSWORD env vars). Guard: idempotent.

UPDATE app_catalog
SET manifest = jsonb_set(
        manifest,
        '{setup}',
        to_jsonb(('set -e
command -v wp >/dev/null 2>&1 || { echo ''wp-cli not found on node''; exit 1; }
for name in AUTH_KEY SECURE_AUTH_KEY LOGGED_IN_KEY NONCE_KEY AUTH_SALT SECURE_AUTH_SALT LOGGED_IN_SALT NONCE_SALT; do
  val=$(openssl rand -hex 32)
  sed -i "s|%%${name}%%|${val}|" "$DOCROOT/wp-config.php"
done
chmod 640 "$DOCROOT/wp-config.php"
wp core install --path="$DOCROOT" --url="$SITE_URL" --title="$INPUT_TITLE" --admin_user="$INPUT_ADMIN_USER" --admin_email="$INPUT_ADMIN_EMAIL" --admin_password="$INPUT_ADMIN_PASSWORD" --skip-email
if [ "$REDIS_AVAILABLE" = "true" ]; then
  wp plugin install redis-cache --activate --path="$DOCROOT" || true
  if [ -n "$REDIS_SOCKET" ]; then
    wp config set WP_REDIS_PATH "$REDIS_SOCKET" --path="$DOCROOT" || true
  else
    wp config set WP_REDIS_HOST "$REDIS_HOST" --path="$DOCROOT" || true
    wp config set WP_REDIS_PORT "$REDIS_PORT" --raw --path="$DOCROOT" || true
  fi
  wp config set WP_REDIS_PREFIX "$REDIS_PREFIX" --path="$DOCROOT" || true
  [ -n "$REDIS_USER" ] && wp config set WP_REDIS_USERNAME "$REDIS_USER" --path="$DOCROOT" || true
  [ -n "$REDIS_PASSWORD" ] && wp config set WP_REDIS_PASSWORD "$REDIS_PASSWORD" --path="$DOCROOT" || true
  wp redis enable --path="$DOCROOT" || true
fi
touch "$DOCROOT/.phpanel-wp-installed"
')::text)
    ),
    updated_at = now()
WHERE slug = 'wordpress'
  AND manifest->>'setup' NOT LIKE '%WP_REDIS_USERNAME%';
