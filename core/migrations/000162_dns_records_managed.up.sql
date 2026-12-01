-- managed marks DNS rows the mail DNS automation created and still owns.
-- The automation only updates or removes managed rows. A row the tenant
-- published, or edited through the DNS API (which clears the flag), keeps
-- its slot: the panel neither rewrites it nor adds a competing record.
ALTER TABLE dns_records ADD COLUMN managed BOOLEAN NOT NULL DEFAULT false;

-- Rows written before ownership was tracked are classified by content. A
-- row counts as panel-managed only when it is exactly what the automation
-- writes for its own domain (same owner name, type, content, priority and
-- the automation's 3600 TTL). Everything else stays with the tenant.
UPDATE dns_records r
SET managed = true
FROM dns_zones z
JOIN domains d ON d.id = z.domain_id
WHERE r.zone_id = z.id
  AND r.ttl = 3600
  AND (
        (r.type = 'MX' AND r.name = '@' AND r.priority = 10
            AND r.content = 'mail.' || d.name || '.')
     OR (r.type = 'TXT' AND r.name = '@' AND r.priority = 0
            AND r.content ~ '^"v=spf1 a mx( ip4:[0-9.]+)?( ip6:[0-9A-Fa-f:.]+)? ~all"$')
     OR (r.type = 'TXT' AND r.name = '_dmarc' AND r.priority = 0
            AND r.content = '"v=DMARC1; p=none; rua=mailto:dmarc-reports@' || d.name || '; aspf=r; adkim=r; fo=1"')
     -- The agent's DKIM selector is fixed; the key itself is only known to
     -- the agent, so any DKIM key published under it is the panel's.
     OR (r.type = 'TXT' AND r.name = 'phpanel._domainkey' AND r.priority = 0
            AND r.content LIKE '"v=DKIM1;%')
     OR (r.type = 'TXT' AND r.name = '_smtp._tls' AND r.priority = 0
            AND r.content = '"v=TLSRPTv1; rua=mailto:postmaster@' || d.name || '"')
     OR (r.type = 'SRV' AND r.priority = 0 AND (r.name, r.content) IN (
            ('_imaps._tcp', '1 993 mail.' || d.name || '.'),
            ('_submission._tcp', '1 587 mail.' || d.name || '.'),
            ('_caldavs._tcp', '1 8843 mail.' || d.name || '.'),
            ('_carddavs._tcp', '1 8843 mail.' || d.name || '.'),
            ('_imap._tcp', '0 0 .'),
            ('_submissions._tcp', '0 0 .'),
            ('_pop3s._tcp', '0 0 .'),
            ('_pop3._tcp', '0 0 .')))
     OR (r.type = 'TXT' AND r.priority = 0 AND (r.name, r.content) IN (
            ('_caldavs._tcp', '"path=/.well-known/caldav"'),
            ('_carddavs._tcp', '"path=/.well-known/carddav"')))
     -- The MTA-STS policy id is a hash of the policy the panel serves for
     -- the domain (see mtaSTSPolicyID), so the panel's TXT is recomputable.
     OR (r.type = 'TXT' AND r.name = '_mta-sts' AND r.priority = 0 AND r.content IN (
            '"v=STSv1; id=' || left(encode(sha256(convert_to(
                'STSv1' || chr(10) || 'mode:testing' || chr(10) || 'mx:mail.' || d.name || chr(10) || 'max_age:604800',
                'UTF8')), 'hex'), 20) || '"',
            '"v=STSv1; id=' || left(encode(sha256(convert_to(
                'STSv1' || chr(10) || 'mode:enforce' || chr(10) || 'mx:mail.' || d.name || chr(10) || 'max_age:604800',
                'UTF8')), 'hex'), 20) || '"'))
  );

-- mail.<domain> and mta-sts.<domain> address rows carry no domain text, so
-- they count as panel-managed only when they hold an address the
-- automation published: the ip4:/ip6: value of the zone's managed SPF row
-- (which records the agent-reported mail IPs), or, for an A row, the
-- address of the node the account is placed on.
UPDATE dns_records r
SET managed = true
FROM dns_zones z
JOIN domains d ON d.id = z.domain_id
LEFT JOIN accounts a ON a.id = d.account_id
LEFT JOIN nodes n ON n.id = a.node_id
WHERE r.zone_id = z.id
  AND r.ttl = 3600
  AND r.priority = 0
  AND r.name IN ('mail', 'mta-sts')
  AND r.type IN ('A', 'AAAA')
  AND (
        (r.type = 'A' AND r.content = n.ip_address)
     OR EXISTS (
            SELECT 1
            FROM dns_records spf
            WHERE spf.zone_id = r.zone_id
              AND spf.managed
              AND spf.type = 'TXT'
              AND spf.name = '@'
              AND strpos(spf.content,
                         CASE r.type WHEN 'A' THEN ' ip4:' ELSE ' ip6:' END || r.content || ' ') > 0)
  );
