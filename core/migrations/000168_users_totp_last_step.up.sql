-- The last TOTP time step accepted for the user's current secret. A code is
-- accepted only when its step is newer (RFC 6238 section 5.2), so a code
-- cannot be used twice inside its validity window. NULL means no code has
-- been accepted for the current secret yet.
ALTER TABLE users ADD COLUMN totp_last_step BIGINT;
