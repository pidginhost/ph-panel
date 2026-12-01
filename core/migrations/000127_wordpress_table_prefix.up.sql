UPDATE app_catalog
   SET manifest = jsonb_set(
           manifest,
           '{files,0,template}',
           to_jsonb(replace(manifest->'files'->0->>'template', '$table_prefix = ''wp_'';', '$table_prefix = ''{{ db.table_prefix }}'';')),
           false
       ),
       updated_at = now()
 WHERE slug = 'wordpress';
