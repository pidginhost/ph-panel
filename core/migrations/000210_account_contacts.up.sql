-- Operator contact details never participate in authentication or billing ownership.
ALTER TABLE accounts
    ADD COLUMN contact_first_name VARCHAR(100) NOT NULL DEFAULT '',
    ADD COLUMN contact_last_name VARCHAR(100) NOT NULL DEFAULT '',
    ADD COLUMN contact_email VARCHAR(254) NOT NULL DEFAULT '';
