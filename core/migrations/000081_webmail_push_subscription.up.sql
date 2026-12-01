-- WebPush subscriptions registered by the webmail SPA's service worker.
-- One row per (email_account, endpoint). The push-service URL is opaque
-- to us; the SPA hands it over after the browser's PushManager.subscribe
-- and we replay it during fan-out from the IDLE broker.
CREATE TABLE webmail_push_subscription (
  id                UUID PRIMARY KEY,
  email_account_id  UUID NOT NULL REFERENCES email_accounts(id) ON DELETE CASCADE,
  endpoint          TEXT NOT NULL,
  -- p256dh is the 65-byte uncompressed client public key the WebPush
  -- ECIES encryption (RFC 8291) targets. auth is the 16-byte secret
  -- mixed into the HKDF info string.
  p256dh            BYTEA NOT NULL,
  auth              BYTEA NOT NULL,
  -- key_id records which VAPID key was active at subscribe time so a
  -- rotation can be detected (mismatch => fan-out re-encrypts under the
  -- new key without re-prompting the user).
  key_id            TEXT NOT NULL,
  user_agent        TEXT NOT NULL DEFAULT '',
  created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
  last_seen_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
  -- failed_at is set when the push service returns 404/410 (subscription
  -- expired/unsubscribed). The fan-out skips failed rows; a separate
  -- janitor deletes them after a grace window.
  failed_at         TIMESTAMPTZ
);

-- Endpoint uniqueness is per-account: the same browser may register
-- under two mailboxes in the same UA, so we never want a cross-account
-- collision to delete a peer subscription. Within one account, a repeat
-- subscribe replaces the prior row (UPSERT on (account, endpoint)).
CREATE UNIQUE INDEX webmail_push_subscription_endpoint_idx
  ON webmail_push_subscription (email_account_id, endpoint);

-- Fan-out reads every live subscription for an account in one query.
CREATE INDEX webmail_push_subscription_account_live_idx
  ON webmail_push_subscription (email_account_id)
  WHERE failed_at IS NULL;

-- EmailAccountRepo.Delete soft-deletes mailboxes by flipping
-- email_accounts.status to deleted. Extend the existing webmail cleanup
-- trigger so push endpoints are removed on that path too; the FK above still
-- covers hard deletes.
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
  END IF;
  RETURN NEW;
END;
$$ LANGUAGE plpgsql;
