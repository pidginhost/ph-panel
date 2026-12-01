-- Phase 7 Stage 7-B0. Per-(email_account, kind) progress ledger for
-- the panel-to-agent webmail data migrator
-- (`phpanelctl migrate-webmail-tenant`). The ledger lets the
-- migrator resume after a crash, refuses to re-run while a row is
-- in `running`, and gates the 7-A drop migrations via the 000095
-- preflight assertion.
--
-- One row per (email_account_id, kind). The seven kinds are
-- enumerated in the CHECK constraint. A complete migration leaves
-- every (email_account_id, kind) row at status='complete' with
-- completed_at NOT NULL.
--
-- tenant_id has a direct account FK for ordinary account cleanup. The
-- composite FK (email_account_id, tenant_id) -> email_accounts
-- (id, account_id) prevents an inconsistent migrator state where a
-- ledger row claims an email account belongs to a different tenant.
-- Adding UNIQUE (id, account_id) on email_accounts is the prerequisite
-- for that FK; email_accounts.id is already the primary key so the
-- unique constraint is a no-op for cardinality.

ALTER TABLE email_accounts
    ADD CONSTRAINT email_accounts_id_account_unique
    UNIQUE (id, account_id);

CREATE TABLE webmail_migration_ledger (
    tenant_id        uuid        NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    email_account_id uuid        NOT NULL,
    kind             text        NOT NULL,
    cursor           text        NOT NULL DEFAULT '',
    status           text        NOT NULL,
    row_count        bigint      NOT NULL DEFAULT 0,
    started_at       timestamptz,
    completed_at     timestamptz,
    last_error_code  text,
    updated_at       timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (email_account_id, kind),
    CONSTRAINT webmail_migration_ledger_kind_check
        CHECK (kind IN (
            'addressbook',
            'contact',
            'recipient',
            'calendar',
            'event',
            'draft',
            'upload'
        )),
    CONSTRAINT webmail_migration_ledger_status_check
        CHECK (status IN (
            'pending',
            'running',
            'complete',
            'failed'
        )),
    CONSTRAINT webmail_migration_ledger_row_count_nonneg
        CHECK (row_count >= 0),
    CONSTRAINT webmail_migration_ledger_complete_has_completed_at
        CHECK (status <> 'complete' OR completed_at IS NOT NULL),
    CONSTRAINT webmail_migration_ledger_email_account_fk
        FOREIGN KEY (email_account_id, tenant_id)
        REFERENCES email_accounts (id, account_id)
        ON DELETE CASCADE
);

CREATE INDEX idx_webmail_migration_ledger_tenant
    ON webmail_migration_ledger (tenant_id);

CREATE INDEX idx_webmail_migration_ledger_status
    ON webmail_migration_ledger (status);

-- Keep the mailbox-scoped ledger aligned with the existing soft-delete
-- cleanup. Hard deletes are covered by the FKs above; status='deleted'
-- keeps the email_accounts row.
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
    DELETE FROM webmail_migration_ledger WHERE email_account_id = NEW.id;
  END IF;
  RETURN NEW;
END;
$$ LANGUAGE plpgsql;
