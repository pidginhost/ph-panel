# Live mail integration tests

The `internal/mailclient` package ships build-tagged integration tests
that exercise the real network path — IMAPS dial + login, SMTP submit
over SMTPS, and the fetch + MIME parse round-trip — against a running
mail server. They are tagged `integration` and skip unless
`TEST_MAIL_HOST` is set, so the ordinary unit suite and the
`integration-be` CI job (which has no mail service) stay green.

## Fixture

`docker-compose.test.yml` runs [greenmail](https://greenmail-mail-test.github.io/greenmail/),
a single-container test mail server. `greenmail.auth.disabled` lets any
login succeed and auto-provisions the mailbox, so no user seeding is
needed. It serves a self-signed certificate, which is why the tests set
`InsecureTLS: true`.

## Run locally

```sh
cd apps/webmail
docker compose -f docker-compose.test.yml up -d
until curl -fs -o /dev/null http://localhost:8080/api/service/readiness; do sleep 2; done
TEST_MAIL_HOST=localhost go test -tags=integration -run TestIntegration ./internal/mailclient/...
docker compose -f docker-compose.test.yml down
```

Overridable env (defaults in parentheses): `TEST_MAIL_IMAPS_PORT`
(`3993`), `TEST_MAIL_SMTPS_PORT` (`3465`), `TEST_MAIL_USER`
(`alice@example.test`), `TEST_MAIL_PASS` (`secret`).

## CI

The `integration-mail` job attaches greenmail as a service and runs the
same command with `TEST_MAIL_HOST=greenmail`. It is blocking.

greenmail opens its mail listeners before it applies
`greenmail.auth.disabled`, and skips that step entirely when a listener
starts slower than its 2s default timeout. A login in either state fails
with "Invalid login/password". The fixture raises the startup timeout, and
both CI and the local steps above wait for the readiness API, which answers
only after the configuration is applied.
