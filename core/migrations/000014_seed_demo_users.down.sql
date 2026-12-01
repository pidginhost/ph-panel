-- The current up migration is inert, but an older binary may have applied
-- the historical seed before this down file was updated. Do not make that
-- published credential usable again when such a database is rolled back.
UPDATE users
   SET password_hash = '!disabled-published-demo-credential',
       status = 'suspended',
       updated_at = NOW()
 WHERE password_hash = '$2a$10$L5XhtFMyZgfBzcO1eJgO6.KBC5EOs/ZKfDlitqKYF5jWLR5LwYkFK';
