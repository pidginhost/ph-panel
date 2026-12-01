UPDATE app_catalog
   SET manifest = jsonb_set(
           manifest,
           '{files,0,template}',
           to_jsonb(replace(manifest->'files'->0->>'template', '$table_prefix = ''{{ db.table_prefix }}'';', '$table_prefix = ''wp_'';')),
           false
       ),
       updated_at = now()
 WHERE slug = 'wordpress';
