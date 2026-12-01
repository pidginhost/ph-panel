-- WordPress's wp-config.php must contain the standard wp-cli placement anchor
-- ("/* That's all, stop editing! Happy publishing. */") for `wp config set` to
-- work. Our seeded template omitted it, so the Redis block's `wp config set
-- WP_REDIS_HOST/PORT/PREFIX` calls failed with "Unable to locate placement
-- anchor" (silently, via `|| true`) — leaving Redis connected on defaults with
-- NO per-install key prefix (no tenant isolation). Insert the anchor immediately
-- before the wp-settings require so `wp config set` lands new constants there.
UPDATE app_catalog
SET manifest = jsonb_set(
        manifest,
        '{files,0,template}',
        to_jsonb(
            replace(
                manifest->'files'->0->>'template',
                'require_once ABSPATH',
                '/* That''s all, stop editing! Happy publishing. */' || chr(10) || 'require_once ABSPATH'
            )
        )
    ),
    updated_at = now()
WHERE slug = 'wordpress'
  AND manifest->'files'->0->>'template' NOT LIKE '%stop editing%';
