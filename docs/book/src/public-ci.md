# Public CI Reference

The root pipeline dispatches child pipelines for `core` and each app based on
path changes. Public forks can use the same shape, but must provide their own
variables and registry credentials.

## Required Variables

| Variable | Scope | Purpose |
|---|---|---|
| `CI_REGISTRY` / `CI_REGISTRY_IMAGE` | GitLab provided | Container image destination. |
| `CI_JOB_TOKEN` | GitLab provided | Clones the sibling agent repo during panel builds when the projects share a GitLab group. |
| `PHPANEL_AGENT_REPO` | project/group | HTTPS clone URL for `phpanel-server-agent` when the default sibling path is not available. |
| `PHPANEL_RELEASE_GPG_KEY` | protected, masked | ASCII-armored private key used only by release jobs that sign apt/RPM metadata. |
| `PHPANEL_RELEASE_GPG_KEY_ID` | protected | Key id/fingerprint expected by package signing jobs. |
| `PHPANEL_CONTAINER_REGISTRY_USER` | protected | Registry user for release image pushes when the GitLab defaults are not used. |
| `PHPANEL_CONTAINER_REGISTRY_PASSWORD` | protected, masked | Registry password/token for release image pushes. |

## Optional Variables

| Variable | Purpose |
|---|---|
| `PHPANEL_PAGES_URL` | Base URL used in alert/runbook links generated for public docs. |
| `PHPANEL_SENTRY_DSN` | Frontend error reporting for hosted demo builds. Leave empty for OSS builds. |
| `PHPANEL_SKIP_DESKTOP` | Set to `1` to skip Wails desktop build jobs in constrained runners. |
| `PHPANEL_RELEASE_CHANNEL` | `stable`, `candidate`, or `dev`; used by package publishing jobs. |

## Fork Setup

1. Mirror or fork `phpanel-server-agent` beside the panel repo.
2. Set `PHPANEL_AGENT_REPO` if the sibling checkout is not available at
   `../phpanel-server-agent`.
3. Mark signing variables as protected and masked.
4. Restrict release jobs to protected tags.
5. Run non-release CI first; release jobs should only add signing and publishing.
6. Delete the `mirror:test` and `deploy:github` jobs. They publish this
   project's GitHub mirror and need files that are not part of it.

Never put production `ENCRYPTION_KEY`, provider credentials, or live panel
database URLs in CI variables. Test jobs should use disposable services and
seed data only.
