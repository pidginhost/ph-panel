-- Older service clients apply their default ceiling to all managed accounts.
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM service_client_plans) OR EXISTS (
        SELECT 1 FROM service_accounts s JOIN service_clients c ON s.client_id=c.id
        JOIN accounts a ON a.id=s.account_id
        WHERE c.owner_id IS NOT NULL AND a.plan_id IS DISTINCT FROM c.plan_id
    ) THEN
        RAISE EXCEPTION 'additional service plans still in use';
    END IF;
END $$;
DROP TABLE service_client_plans;
