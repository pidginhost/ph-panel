-- Remove the wp-cli placement anchor inserted by the up migration.
UPDATE app_catalog
SET manifest = jsonb_set(
        manifest,
        '{files,0,template}',
        to_jsonb(
            replace(
                manifest->'files'->0->>'template',
                '/* That''s all, stop editing! Happy publishing. */' || chr(10) || 'require_once ABSPATH',
                'require_once ABSPATH'
            )
        )
    ),
    updated_at = now()
WHERE slug = 'wordpress';
