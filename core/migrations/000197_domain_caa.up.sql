-- caa_enabled turns the panel's CAA records on for a domain. The records
-- themselves are written by the panel at startup and on domain creation:
-- the issuer list is an admin setting, and a domain whose tenant already
-- publishes an apex CAA must be skipped, which the panel decides.
ALTER TABLE domains ADD COLUMN caa_enabled BOOLEAN NOT NULL DEFAULT true;
