-- Phase 7-A1. Inlined ledger-gated preflight (kept in sync with
-- core/migrations/webmail_drop_preflight.sql) followed by the drop
-- of webmail_calendar. The preflight refuses to run while any active
-- mailbox still has legacy webmail rows but its
-- webmail_migration_ledger is missing or non-complete.

-- Shared ledger-gated preflight inlined verbatim into every Phase 7-A
-- DROP migration (000095..000104). Splitting it into a separate file
-- here lets reviewers diff one canonical block; golang-migrate ignores
-- non-numbered .sql files so this file does not run on its own.
--
-- WHY inline (rather than CREATE FUNCTION + CALL): each drop must
-- re-validate from scratch even after another drop in the same
-- pg_upgrade plan, so a function that lives only until the next
-- migration commit cannot be relied on. Inline copies trade duplication
-- for tamper resistance.
--
-- If you change this block, update every 000095..000104 .up.sql that
-- carries a copy.

DO $$
DECLARE
    expected_kinds CONSTANT text[] := ARRAY[
        'addressbook',
        'contact',
        'recipient',
        'calendar',
        'event',
        'upload',
        'draft'
    ];
    legacy_tables CONSTANT text[] := ARRAY[
        'webmail_addressbook',
        'webmail_contact',
        'webmail_contact_email',
        'webmail_recipient_history',
        'webmail_calendar',
        'webmail_event',
        'webmail_event_instance',
        'webmail_upload',
        'webmail_draft'
    ];
    legacy_table text;
    bad record;
BEGIN
    -- Email accounts whose parent account is not soft-deleted and
    -- which still have legacy rows are the drop gate. Mailboxes with
    -- no legacy rows do not need ledger rows. Already-dropped legacy
    -- tables count as empty so this block can be reused across every
    -- 7-A drop migration.
    CREATE TEMP TABLE IF NOT EXISTS webmail_drop_preflight_legacy_accounts (
        email_account_id uuid PRIMARY KEY
    ) ON COMMIT DROP;
    TRUNCATE pg_temp.webmail_drop_preflight_legacy_accounts;

    FOREACH legacy_table IN ARRAY legacy_tables LOOP
        IF to_regclass(legacy_table) IS NOT NULL THEN
            EXECUTE format(
                'INSERT INTO pg_temp.webmail_drop_preflight_legacy_accounts (email_account_id)
                 SELECT DISTINCT email_account_id FROM %I
                 ON CONFLICT DO NOTHING',
                legacy_table
            );
        END IF;
    END LOOP;

    FOR bad IN
        SELECT ea.id AS email_account_id,
               a.id  AS account_id
          FROM email_accounts ea
          JOIN accounts a ON a.id = ea.account_id
          JOIN pg_temp.webmail_drop_preflight_legacy_accounts legacy
            ON legacy.email_account_id = ea.id
         WHERE ea.status <> 'deleted'
           AND a.status  <> 'deleted'
           AND a.node_id IS NULL
         ORDER BY ea.id
         LIMIT 1
    LOOP
        RAISE EXCEPTION
            'webmail drop preflight: email_account_id % has legacy webmail rows but account % has no node_id; assign the account to a node or delete the legacy rows before 7-A drops',
            bad.email_account_id,
            bad.account_id;
    END LOOP;

    FOR bad IN
        SELECT ea.id AS email_account_id,
               expected.kind  AS expected_kind,
               wml.status AS observed_status,
               wml.completed_at AS observed_completed_at
          FROM email_accounts ea
          JOIN accounts a ON a.id = ea.account_id
          JOIN pg_temp.webmail_drop_preflight_legacy_accounts legacy
            ON legacy.email_account_id = ea.id
          CROSS JOIN LATERAL unnest(expected_kinds) AS expected(kind)
          LEFT JOIN webmail_migration_ledger wml
            ON wml.email_account_id = ea.id
           AND wml.kind             = expected.kind
         WHERE ea.status <> 'deleted'
           AND a.status  <> 'deleted'
           AND a.node_id IS NOT NULL
           AND (wml.status IS DISTINCT FROM 'complete' OR wml.completed_at IS NULL)
         ORDER BY ea.id, expected.kind
         LIMIT 1
    LOOP
        RAISE EXCEPTION
            'webmail drop preflight: email_account_id % has legacy webmail rows but kind % is not complete (status=%, completed_at=%); run phpanelctl migrate-webmail-tenant --apply before 7-A drops',
            bad.email_account_id,
            bad.expected_kind,
            COALESCE(bad.observed_status, '<missing>'),
            COALESCE(bad.observed_completed_at::text, '<missing>');
    END LOOP;

    DROP TABLE pg_temp.webmail_drop_preflight_legacy_accounts;
END;
$$;

DROP TABLE IF EXISTS webmail_calendar;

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
