ALTER TABLE domains
    ADD COLUMN mail_routing VARCHAR(20) NOT NULL DEFAULT 'local',
    ADD CONSTRAINT domains_mail_routing_check CHECK (mail_routing IN ('local', 'remote'));
