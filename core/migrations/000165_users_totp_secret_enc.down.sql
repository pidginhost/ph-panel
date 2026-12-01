-- Dropping sealed secrets would leave every user who enrolled after the
-- upgrade with 2FA enabled and no secret, locked out of login. Refuse while
-- any remain; disable 2FA for those users first.
DO $$
BEGIN
    -- Wait for in-flight enrolments before checking, and keep new writes
    -- out until the column is dropped in this same statement.
    LOCK TABLE users IN ACCESS EXCLUSIVE MODE;
    IF EXISTS (SELECT 1 FROM users WHERE totp_secret_enc IS NOT NULL) THEN
        RAISE EXCEPTION 'users.totp_secret_enc holds sealed TOTP secrets; disable 2FA for those users before rolling back';
    END IF;
    ALTER TABLE users DROP COLUMN IF EXISTS totp_secret_enc;
END $$;
