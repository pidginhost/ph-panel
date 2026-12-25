# DNS Manager

DNS zone and record editor used by PH Panel tenants and standalone DNS-provider
workflows.

## Backends

- `provider=panel`: production PH Panel mode. The app calls the panel account
  DNS API using a panel-issued app token.
- Provider adapters: Cloudflare, PowerDNS, Route53, DigitalOcean, and Hetzner.

Supported operations include zone listing, record create/update/delete, BIND
zone export, and BIND import.

With the panel backend, the zone's own NS records and its SOA belong to the
panel. Creating, editing or deleting an NS record at the zone apex (`@`, an
empty name, or the zone name) or any SOA record is refused with
`422 apex_managed`. NS records for a subdomain, and other record types at the
apex, stay editable. A BIND import replaces every other record, keeps the
existing apex NS and SOA records, and lists the apex NS and SOA lines it
dropped under `skipped`. The import dialog shows a preview and asks before it
replaces the records.

Cloudflare record lists include every page. Provider failures show API messages
or an HTTP status when no message is supplied.

## Development

```bash
make dev-web
make dev-desktop
make test
```

The web frontend stores only session state in the browser. Provider secrets are
supplied through launch credentials or the desktop encrypted connection store.
