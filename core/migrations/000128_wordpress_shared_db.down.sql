UPDATE app_catalog SET manifest = jsonb_set(manifest, '{requirements,database,shared}', 'false'::jsonb, true), updated_at = now() WHERE slug = 'wordpress';
