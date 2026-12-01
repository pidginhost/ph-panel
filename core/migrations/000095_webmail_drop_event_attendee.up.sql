-- Phase 7 Stage 7-A0. Shared preflight + first drop of the legacy
-- panel-local webmail projection tables. The preflight asserts that
-- every non-deleted email account with remaining legacy webmail rows
-- is assigned to a node and has its webmail_migration_ledger rows at
-- status='complete' and completed_at set for every allowed kind before
-- any DROP runs. A mailbox missing a complete ledger row, or carrying
-- a failed or running row, raises an exception so the migration refuses
-- to run.
--
-- 7-A0 carries the preflight inline in this first migration; every
-- later 7-A drop migration repeats the same shared block so a partial
-- 7-A run cannot pass the preflight without re-validating ledger
-- state. The shared block lives in `core/migrations/webmail_drop_preflight.sql`
-- and is copied verbatim into each drop migration; keep the two in sync.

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

DROP TABLE IF EXISTS webmail_event_attendee;
