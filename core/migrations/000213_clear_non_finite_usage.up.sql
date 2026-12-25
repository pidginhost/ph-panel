-- JSON cannot encode NaN or infinities, so one stored value emptied every
-- page that lists the node or account. A node or account that never reports
-- again would keep it, so clear them once. New reports are checked on arrival.
UPDATE node_health
   SET cpu_pct = CASE WHEN cpu_pct IN ('NaN', 'Infinity', '-Infinity') THEN NULL ELSE cpu_pct END,
       mem_pct = CASE WHEN mem_pct IN ('NaN', 'Infinity', '-Infinity') THEN NULL ELSE mem_pct END,
       disk_pct = CASE WHEN disk_pct IN ('NaN', 'Infinity', '-Infinity') THEN NULL ELSE disk_pct END
 WHERE cpu_pct IN ('NaN', 'Infinity', '-Infinity')
    OR mem_pct IN ('NaN', 'Infinity', '-Infinity')
    OR disk_pct IN ('NaN', 'Infinity', '-Infinity');

UPDATE accounts
   SET cpu_pct_5min = 0
 WHERE cpu_pct_5min IN ('NaN', 'Infinity', '-Infinity');
