-- Composer auto-complete bank. Every successful Email/send upserts
-- one row per To+Cc recipient (Bcc is intentionally excluded per
-- the Phase 5 privacy decision). hit_count + last_seen_at drive the
-- combobox ranking.
CREATE TABLE webmail_recipient_history (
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

-- Auto-complete substring match against the email + display_name.
CREATE INDEX webmail_recipient_history_email_trgm_idx
  ON webmail_recipient_history USING gin (email gin_trgm_ops);
CREATE INDEX webmail_recipient_history_name_trgm_idx
  ON webmail_recipient_history USING gin (lower(display_name) gin_trgm_ops);
-- One- and two-character searches have no trigrams. Prefix indexes
-- keep those autocomplete probes from scanning every row for an
-- account.
CREATE INDEX webmail_recipient_history_email_prefix_idx
  ON webmail_recipient_history (email_account_id, email text_pattern_ops);
CREATE INDEX webmail_recipient_history_name_prefix_idx
  ON webmail_recipient_history (email_account_id, (lower(display_name)) text_pattern_ops);
CREATE INDEX webmail_recipient_history_account_last_seen_idx
  ON webmail_recipient_history (email_account_id, last_seen_at DESC);

-- Extend the soft-delete cleanup trigger to drop address books +
-- recipient history when an email_account is marked deleted. The
-- new tables cascade through their own FKs but the trigger fires
-- per row on a UPDATE OF status, so we DELETE explicitly so the
-- order is deterministic.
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
    DELETE FROM webmail_calendar          WHERE email_account_id = NEW.id;
    DELETE FROM webmail_addressbook       WHERE email_account_id = NEW.id;
    DELETE FROM webmail_recipient_history WHERE email_account_id = NEW.id;
  END IF;
  RETURN NEW;
END;
$$ LANGUAGE plpgsql;
