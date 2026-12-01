ALTER TABLE domains
    DROP CONSTRAINT domains_mail_routing_check,
    DROP COLUMN mail_routing;
