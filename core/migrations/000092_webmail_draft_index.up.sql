-- Phase 6 Stage D0. Panel-side draft summary index that mirrors the
-- canonical draft headers the agent stores in IMAP under the Drafts
-- folder (Stage D2). The agent owns the MIME body bytes + the
-- attachment blobs (/home/<tenant>/.draft-blobs/<sha256>); the panel
-- keeps only the search-friendly summary so the SPA can render the
-- Drafts list without a full IMAP scan.
--
-- (account_id, draft_id) is the natural key. draft_id is a UUID the
-- composer mints at first save and stamps onto the IMAP message as
-- X-PHPanel-Draft-ID. revision is the agent's current
-- <uidvalidity>:<uid> for the message so the SPA's If-Match
-- precondition can ride the same column.
CREATE OR REPLACE FUNCTION webmail_draft_index_valid_attachment_hashes(hashes JSONB, expected_count INTEGER)
RETURNS BOOLEAN
LANGUAGE sql
IMMUTABLE
STRICT
AS $$
  SELECT CASE
    WHEN jsonb_typeof(hashes) <> 'array' THEN false
    WHEN expected_count <> jsonb_array_length(hashes) THEN false
    ELSE NOT EXISTS (
      SELECT 1
      FROM jsonb_array_elements_text(hashes) AS elem(hash)
      WHERE elem.hash IS NULL OR elem.hash !~ '^[0-9a-f]{64}$'
    )
  END
$$;

CREATE TABLE webmail_draft_index (
  account_id          UUID NOT NULL REFERENCES email_accounts(id) ON DELETE CASCADE,
  draft_id            UUID NOT NULL,
  revision            TEXT NOT NULL,
  subject             TEXT NOT NULL DEFAULT '',
  to_preview          TEXT NOT NULL DEFAULT '',
  cc_preview          TEXT NOT NULL DEFAULT '',
  updated_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
  attachment_count    INTEGER NOT NULL DEFAULT 0,
  attachment_hashes   JSONB NOT NULL DEFAULT '[]'::jsonb,
  PRIMARY KEY (account_id, draft_id),
  CONSTRAINT webmail_draft_index_revision_shape
    CHECK (revision ~ '^[0-9]+:[0-9]+$'),
  CONSTRAINT webmail_draft_index_attachment_count_nonneg
    CHECK (attachment_count >= 0),
  CONSTRAINT webmail_draft_index_attachment_hashes_array
    CHECK (jsonb_typeof(attachment_hashes) = 'array'),
  CONSTRAINT webmail_draft_index_attachment_hashes_valid
    CHECK (webmail_draft_index_valid_attachment_hashes(attachment_hashes, attachment_count))
);

-- Composer queries by (account_id, updated_at DESC) for the recents
-- list; partial index on the trgm scan for subject substring search.
CREATE INDEX webmail_draft_index_account_updated_at
  ON webmail_draft_index (account_id, updated_at DESC);

CREATE EXTENSION IF NOT EXISTS pg_trgm;

CREATE INDEX webmail_draft_index_subject_trgm
  ON webmail_draft_index USING GIN (lower(subject) gin_trgm_ops);

-- Draft events share the C0 index cursor table. The consumer lands in
-- D3, but D0 must make the schema accept the draft stream first.
ALTER TABLE webmail_index_seq
  DROP CONSTRAINT webmail_index_seq_kind_known,
  ADD CONSTRAINT webmail_index_seq_kind_known
    CHECK (kind IN ('contact', 'addressbook', 'recipient', 'draft'));

-- Extend the soft-delete trigger so the draft summary disappears
-- with the mailbox account.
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
    DELETE FROM webmail_contact_index     WHERE account_id = NEW.id;
    DELETE FROM webmail_recipient_index   WHERE account_id = NEW.id;
    DELETE FROM webmail_index_seq         WHERE account_id = NEW.id;
    DELETE FROM webmail_draft_index       WHERE account_id = NEW.id;
  END IF;
  RETURN NEW;
END;
$$ LANGUAGE plpgsql;
