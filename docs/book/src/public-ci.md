# Public CI Reference

The root pipeline dispatches child pipelines for `core` and each app based on
path changes. Public forks can use the same shape, but must provide their own
variables and registry credentials.

## Required Variables

| Variable | Scope | Purpose |
|---|---|---|
| `CI_REGISTRY` / `CI_REGISTRY_IMAGE` | GitLab provided | Container image destination. |
| `CI_JOB_TOKEN` | GitLab provided | Clones the sibling agent repo during panel builds when the projects share a GitLab group. |
| `PHPANEL_RELEASE_GPG_KEY` | protected, masked | ASCII-armored private key used only by release jobs that sign apt/RPM metadata. |
| `PHPANEL_RELEASE_GPG_KEY_ID` | protected | Key id/fingerprint expected by package signing jobs. |
| `CI_IMAGES_REGISTRY_USER` | protected, environment `ci-images` | Push user for the CI images on main (`ci/images/build-image.sh`). Merge requests push their images to the project registry with the job token instead. |
| `CI_IMAGES_REGISTRY_PASSWORD` | protected, masked, environment `ci-images` | Push password for the CI images on main. |

Set the exact environment scopes before running pipelines. Remove wildcard
copies of the push credentials, including inherited variables. Only main
image publishers use `ci-images`. For internal mirrors, protect and mask
`GITHUB_TOKEN` and scope it to `github` for `deploy:github` and
`release:github` only.

## Optional Variables

| Variable | Purpose |
|---|---|
| `PHPANEL_PAGES_URL` | Base URL used in alert/runbook links generated for public docs. |
| `PHPANEL_SENTRY_DSN` | Frontend error reporting for hosted demo builds. Leave empty for OSS builds. |
| `PHPANEL_SKIP_DESKTOP` | Set to `1` to skip Wails desktop build jobs in constrained runners. |
| `PHPANEL_RELEASE_CHANNEL` | `stable`, `candidate`, or `dev`; used by package publishing jobs. |

## Fork Setup

1. Mirror or fork `ph-panel-agent` alongside the panel project.
2. Point the CI agent clone commands at your fork and keep their checkout directory named `phpanel-server-agent`.
3. Mark signing variables as protected and masked.
4. Restrict release jobs to protected tags.
5. Run non-release CI first; release jobs should only add signing and publishing.

The mirror jobs skip public checkouts because the mirror scripts are internal.

Never put production `ENCRYPTION_KEY`, provider credentials, or live panel
database URLs in CI variables. Test jobs should use disposable services and
seed data only.
