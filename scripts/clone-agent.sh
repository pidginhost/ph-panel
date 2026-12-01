#!/usr/bin/env sh
# Release builds must use the tag even when a branch has the same name.
set -eu

destination="${1:?usage: clone-agent.sh <destination> [branch]}"
branch="${2:-}"
repo="https://gitlab-ci-token:${CI_JOB_TOKEN}@${CI_SERVER_HOST}/pidginhost/phpanel/phpanel-server-agent.git"

if [ -n "${CI_COMMIT_TAG:-}" ]; then
  git init --quiet "$destination"
  git -C "$destination" remote add origin "$repo"
  # Keep only this tag: git describe may prefer another tag on the same commit.
  git -C "$destination" fetch --quiet --no-tags --depth=1 origin "refs/tags/$CI_COMMIT_TAG:refs/tags/$CI_COMMIT_TAG"
  git -C "$destination" checkout --quiet --detach "refs/tags/$CI_COMMIT_TAG"
elif [ -n "${AGENT_COMMIT:-}" ]; then
  # A pinned commit, such as the newest green main from latest-green-agent.sh.
  git clone --quiet --no-checkout "$repo" "$destination"
  git -C "$destination" checkout --quiet --detach "$AGENT_COMMIT"
elif [ -n "$branch" ] && git ls-remote --exit-code --heads "$repo" "$branch" >/dev/null; then
  git clone --depth=1 --branch "$branch" "$repo" "$destination"
else
  git clone --depth=1 "$repo" "$destination"
fi
