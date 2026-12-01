-- Phase 6 Stage C0. Sent-recipient hit-count index. The agent writes
-- recipient-history.ndjson under /home/<tenant>/.dav/ as outbound
-- mail goes out; the panel mirrors that ledger here so the composer's
-- Recipient/lookup can rank candidates by hit_count + recency without
-- a DAV round-trip.
--
-- Event consumer (Stage C1) folds webmail.recipient.changed rows in:
-- on conflict the existing hit_count and last_seen_at advance to the
-- event's payload values (NDJSON is append-only; the agent never
-- decrements). display_name takes the most-recent observation so a
-- "Display <addr>" capitalisation update propagates.
CREATE TABLE webmail_recipient_index (
  account_id     UUID NOT NULL REFERENCES email_accounts(id) ON DELETE CASCADE,
  email_lower    TEXT NOT NULL,
  display_name   TEXT NOT NULL DEFAULT '',
  hit_count      BIGINT NOT NULL DEFAULT 1,
  last_seen_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (account_id, email_lower),
  CONSTRAINT webmail_recipient_index_email_nonempty
    CHECK (octet_length(email_lower) BETWEEN 3 AND 320),
  CONSTRAINT webmail_recipient_index_email_lower_form
    CHECK (email_lower = lower(email_lower)),
  CONSTRAINT webmail_recipient_index_hit_count_positive
    CHECK (hit_count >= 1)
);

-- pg_trgm GIN drives the composer's substring match (typing "ann"
-- matches "annita@example.org" and "joann@example.org"). pg_trgm is
-- created by 000089 if it was not already there; the IF NOT EXISTS
-- on the extension keeps the down-then-up cycle idempotent.
CREATE EXTENSION IF NOT EXISTS pg_trgm;

CREATE INDEX webmail_recipient_index_email_lower_trgm
  ON webmail_recipient_index USING GIN (email_lower gin_trgm_ops);

CREATE INDEX webmail_recipient_index_display_name_trgm
  ON webmail_recipient_index USING GIN (lower(display_name) gin_trgm_ops);

-- One- and two-character searches have no trigrams, matching the
-- panel-local recipient-history lookup indexes from 000088.
CREATE INDEX webmail_recipient_index_email_lower_prefix
  ON webmail_recipient_index (account_id, email_lower text_pattern_ops);

CREATE INDEX webmail_recipient_index_display_name_prefix
  ON webmail_recipient_index (account_id, (lower(display_name)) text_pattern_ops);

-- Sort-by-frequency queries hit (account_id, hit_count DESC,
-- last_seen_at DESC). Materialising both columns in the index keeps
-- the Recipient/lookup limit-N read off-heap.
CREATE INDEX webmail_recipient_index_account_rank
  ON webmail_recipient_index (account_id, hit_count DESC, last_seen_at DESC);
