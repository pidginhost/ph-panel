# CI Images

Pre-baked Docker images that every CI pipeline in this monorepo runs on.
The goal is to stop paying for the same tool installs on every pipeline:
`go install golangci-lint@latest`, `npm install -g pnpm`,
`apk add bash coreutils jq make`, the `curl | tar xz` of mdbook, etc.
Each of those is a disk write on the runner; baking them once per image
means every pipeline starts from a hot toolchain.

## Images

| Image | Base | Bakes |
|-------|------|-------|
| `ci-go` | `golang:1.27.5` | golangci-lint, gosec, govulncheck, staticcheck, golang-migrate |
| `ci-node` | `node:26-alpine` | pnpm pinned to root `package.json` `packageManager` |
| `ci-alpine-tools` | `alpine:3.25` | bash, coreutils, curl, git, jq, make, tar, mdbook |
| `ci-docker` | `docker:29.10.0-cli-alpine3.24` | bash, ca-certificates, git, jq for the webmail build-web job |

main publishes all four to
`registry.pidginhost.cloud/phpanel/<name>:<CI_IMAGES_TAG>` (and `:latest`,
the build cache). Protect `CI_IMAGES_REGISTRY_USER` and
`CI_IMAGES_REGISTRY_PASSWORD` in GitLab and scope both to `ci-images`.
Remove any wildcard copies before enabling MR builds. Only the main
publishers enter this environment. Configure Harbor to keep `v*` immutable.
Main serializes publication per image and skips existing tags. If the tag
lookup fails twice without confirming a missing tag, the job stops.

## Pinning

Consumers in child pipelines reference the explicit version tag
(`ci-go:v5`, never `:latest`) so a pipeline's image set is reproducible
at any commit. The tag is defined in `ci/images/.gitlab-ci.yml` as
`CI_IMAGES_TAG`. Bump it when an image's contents change in a way that
should force every downstream pipeline to migrate together.

Always bump the tag rather than rebuilding under the existing one:
runners pull `if-not-present`, so republishing the same tag leaves a
cached older image in place and the change never reaches the jobs.

The root `audit:prod` job pins its own pnpm CLI. Its `--pm-on-fail=ignore`
option prevents the workspace's `packageManager` from replacing that CLI
with the version used for installs.

## Bootstrap

A merge request that changes anything under `ci/images/` builds all four
images automatically with its job token and pushes them to this project's
GitLab registry at
`$CI_REGISTRY_IMAGE/ci-images/<name>:mr-<iid>-<commit-sha>`.
[GitLab allows two path components after the project](https://docs.gitlab.com/user/packages/container_registry/#naming-convention-for-your-container-images).
Putting the MR number and commit in the tag keeps the path within that
limit and avoids stale runner caches across commits. The workflow sets
`CI_IMAGES_REGISTRY` and `CI_IMAGES_TAG` for root and child jobs.
MR builds never enter the publishing environment or push to Harbor.
Configure the project's cleanup policy to expire old MR tags.

On main, an image rebuilds when its own directory, `ci/images/.gitlab-ci.yml`
or `ci/images/build-image.sh` changes. Edits to the root `.gitlab-ci.yml`
do not rebuild images. Checks and child pipelines wait for the selected
builds to succeed.

Changing only the tag in a child pipeline can leave it pointing at an
unpublished image. The runner then fails with `manifest unknown`.

## Refreshing pinned tool versions

Edit the `ENV` block in the relevant Dockerfile, bump `CI_IMAGES_TAG`
in `ci/images/.gitlab-ci.yml`, and update each child pipeline to use
the new tag. The bump-tag step is what guarantees pipelines on older
commits keep working against the older image.
