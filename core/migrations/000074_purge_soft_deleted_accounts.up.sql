-- AccountService.TerminateAccount now hard-deletes the account row and
-- relies on the existing ON DELETE CASCADE FKs to remove every panel-
-- side child (domains, DNS zones/records, email accounts/forwarders,
-- subdomains, databases, cron jobs, etc.). Existing deployments still
-- carry soft-deleted accounts/users from the prior behavior; those
-- rows kept orphan emails and domains alive in the "all *" admin
-- listings. Purge them in one pass so the new code path sees a clean
-- slate.

-- Drop tenants that were soft-deleted under the old behavior. CASCADE
-- on all 20+ child tables fires here.
DELETE FROM accounts WHERE status = 'deleted';

-- Drop account-role users that have no remaining accounts after the
-- delete above. Owner / reseller users may legitimately have
-- status='deleted' from older flows but stay referenced from
-- accounts.reseller_id or plans.created_by; the predicate below skips
-- them rather than risking a FK violation that would abort the
-- migration.
DELETE FROM users u
 WHERE u.status = 'deleted'
   AND u.role = 'account'
   AND NOT EXISTS (SELECT 1 FROM accounts WHERE user_id = u.id OR reseller_id = u.id)
   AND NOT EXISTS (SELECT 1 FROM users WHERE parent_id = u.id)
   AND NOT EXISTS (SELECT 1 FROM plans WHERE created_by = u.id);
