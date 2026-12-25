# DB Manager

Tenant database browser and SQL workbench for PH Panel.

## Backends

- `protocol=agent`: production web mode. SQL is sent to the panel's
  `/api/account/agent-databases/*` proxy; the panel forwards it to the tenant's
  agent over mTLS.
- Direct engine adapters remain available for desktop or external connection
  workflows.

The agent backend supports database listing, native typed table listing,
native typed column metadata, native paginated table data browsing, arbitrary
SQL execution, guarded row insert/update/delete, guarded table create/alter/drop,
index list/create/drop, table DDL lookup, slow-query statement summaries, and
CSV/SQL export. During rolling upgrades it falls back to the SQL tunnel for
schema/data reads if the panel proxy has not exposed the typed endpoints yet.

Statements are written for the engine that the agent reports for the database:
MySQL and MariaDB share one form, PostgreSQL has its own. Table DDL lookup is
available for MySQL and MariaDB only.

PostgreSQL exports through the panel preserve tabs, quotes and line breaks.
SQL exports distinguish empty strings from nulls. SQLite SQL exports also
preserve text after embedded null characters.

When a batch save fails, retrying saves only the pending edits. Switching
tables interrupts any rows still waiting to be saved and leaves drafts in the
new table alone.

## Development

```bash
make dev-web
make dev-desktop
make test
```

Focused agent-backend coverage:

```bash
go test ./internal/adapter -run TestAgentAdapter -count=1
```

Direct database integration tests use the local compose stack. CI runs the
same suite against the same engines in the `integration-backend` job:

```bash
make test-integration
```

Both runs wait for database readiness before starting the suite and set
`PHPANEL_INTEGRATION=1`, so connection failures fail tests instead of skipping
them. Short runs skip live database checks even when this variable is set.

## Production Notes

For tenant-launched sessions, prefer the agent backend so database credentials
stay on the hosting node. The app receives only the panel session token and the
selected database name.

Slow-query visibility reads engine statement summaries (`performance_schema`
for MySQL/MariaDB and `pg_stat_statements` for PostgreSQL) when those sources
are available on the database node.
