-- Tenant php.ini overrides are written into the tenant's php-fpm pool file.
-- Values stored before the panel checked their syntax can carry a line break
-- or other ini syntax that injects a pool directive. Keep every override the
-- agent accepts and drop the rest: a directive outside its allowlist, or a
-- value that is not plain data of the directive's kind. The patterns match
-- the panel's validation in internal/api/account/runtime.go.
WITH cleaned AS (
    SELECT a.id,
           COALESCE((
               SELECT jsonb_object_agg(e.key, e.value)
                 FROM jsonb_each_text(a.php_ini_overrides) AS e(key, value)
                WHERE length(e.value) BETWEEN 1 AND 128
                  AND CASE
                        WHEN e.key IN ('memory_limit', 'post_max_size', 'upload_max_filesize')
                            THEN e.value ~ '^[0-9]+[KMGkmg]?$'
                        WHEN e.key IN ('max_execution_time', 'max_input_time', 'max_file_uploads',
                                       'max_input_vars', 'error_reporting', 'default_socket_timeout',
                                       'session.gc_maxlifetime')
                            THEN e.value ~ '^[+-]?[0-9]+$'
                        WHEN e.key = 'display_errors'
                            THEN lower(e.value) IN ('on', 'off', 'true', 'false', '1', '0')
                        WHEN e.key = 'date.timezone'
                            THEN e.value ~ '^[A-Za-z][A-Za-z0-9_+/-]*$'
                        ELSE false
                      END
           ), '{}'::jsonb) AS overrides
      FROM accounts a
     WHERE a.php_ini_overrides <> '{}'::jsonb
)
UPDATE accounts a
   SET php_ini_overrides = c.overrides,
       updated_at = NOW()
  FROM cleaned c
 WHERE a.id = c.id
   AND a.php_ini_overrides <> c.overrides;
