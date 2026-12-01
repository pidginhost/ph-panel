-- Per-domain WAF mode (nginx ModSecurity). '' and 'off' mean no WAF,
-- 'on' blocks, 'detect' runs DetectionOnly (log without blocking). The
-- enum is closed, so unlike php_version a CHECK is appropriate here.
ALTER TABLE domains ADD COLUMN waf_mode TEXT NOT NULL DEFAULT '';
ALTER TABLE domains ADD CONSTRAINT domains_waf_mode_check
    CHECK (waf_mode IN ('', 'off', 'on', 'detect'));
