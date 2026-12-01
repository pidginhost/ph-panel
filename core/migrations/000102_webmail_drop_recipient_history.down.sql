-- Recreate webmail_recipient_history from the original migration so a 7-A1
-- rollback restores the legacy table fidelity. Schema mirrors
-- 000088_webmail_recipient_history.up.sql; the soft-delete trigger extension (if any) lives in
-- 000080 and is unaffected by this rollback. CREATE TABLE uses
-- IF NOT EXISTS so a partial rollback that already restored the
-- table is a no-op.

CREATE TABLE IF NOT EXISTS webmail_recipient_history (
  email_account_id  UUID NOT NULL REFERENCES email_accounts(id) ON DELETE CASCADE,
  -- We store the lowercased canonical form in `email` so the PK
  -- enforces case-insensitive uniqueness without a functional
  -- expression (Postgres versions before 17 reject lower(text) as a
  -- PK column even via the expression form).
  email             TEXT NOT NULL,
  display_name      TEXT NOT NULL DEFAULT '',
  hit_count         BIGINT NOT NULL DEFAULT 1,
  last_seen_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (email_account_id, email),
  CONSTRAINT webmail_recipient_history_email_shape
    CHECK (email = lower(email) AND octet_length(email) BETWEEN 3 AND 320),
  CONSTRAINT webmail_recipient_history_hit_count_positive
    CHECK (hit_count >= 1)
);

CREATE INDEX IF NOT EXISTS webmail_recipient_history_email_trgm_idx
  ON webmail_recipient_history USING gin (email gin_trgm_ops);
CREATE INDEX IF NOT EXISTS webmail_recipient_history_name_trgm_idx
  ON webmail_recipient_history USING gin (lower(display_name) gin_trgm_ops);
CREATE INDEX IF NOT EXISTS webmail_recipient_history_email_prefix_idx
  ON webmail_recipient_history (email_account_id, email text_pattern_ops);
CREATE INDEX IF NOT EXISTS webmail_recipient_history_name_prefix_idx
  ON webmail_recipient_history (email_account_id, (lower(display_name)) text_pattern_ops);
CREATE INDEX IF NOT EXISTS webmail_recipient_history_account_last_seen_idx
  ON webmail_recipient_history (email_account_id, last_seen_at DESC);

CREATE OR REPLACE FUNCTION webmail_email_account_soft_delete_cleanup()
RETURNS TRIGGER AS $$
BEGIN
  IF NEW.status = 'deleted' AND (OLD.status IS DISTINCT FROM 'deleted') THEN
    DELETE FROM webmail_session           WHERE email_account_id = NEW.id;
    DELETE FROM webmail_draft             WHERE email_account_id = NEW.id;
    DELETE FROM webmail_identity          WHERE email_account_id = NEW.id;
    DELETE FROM webmail_pref              WHERE email_account_id = NEW.id;
    DELETE FROM webmail_upload            WHERE email_account_id = NEW.id;
    DELETE FROM webmail_push_subscription WHERE email_account_id = NEW.id;
    DELETE FROM webmail_recipient_history WHERE email_account_id = NEW.id;
    DELETE FROM webmail_contact_index     WHERE account_id = NEW.id;
    DELETE FROM webmail_recipient_index   WHERE account_id = NEW.id;
    DELETE FROM webmail_index_seq         WHERE account_id = NEW.id;
    DELETE FROM webmail_draft_index       WHERE account_id = NEW.id;
    DELETE FROM webmail_migration_ledger WHERE email_account_id = NEW.id;
  END IF;
  RETURN NEW;
END;
$$ LANGUAGE plpgsql;
