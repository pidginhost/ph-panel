#!/usr/bin/env bash
# clone-agent.sh checks out AGENT_COMMIT when set, so the deploy bundle
# builds exactly the agent commit latest-green-agent.sh chose.
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

fail() {
  echo "clone-agent-commit: $*" >&2
  exit 1
}

commit() {
  git -C "$tmp/src" -c user.name=t -c user.email=t@example.invalid \
    commit --quiet --allow-empty -m "$1"
  git -C "$tmp/src" rev-parse HEAD
}
git init --quiet "$tmp/src"
first="$(commit one)"
commit two >/dev/null

remote="https://gitlab-ci-token:job-token@git.example.invalid/pidginhost/phpanel/phpanel-server-agent.git"
run_clone() {
  env -u CI_COMMIT_TAG GIT_CONFIG_COUNT=1 \
    GIT_CONFIG_KEY_0="url.$tmp/src.insteadOf" GIT_CONFIG_VALUE_0="$remote" \
    CI_JOB_TOKEN=job-token CI_SERVER_HOST=git.example.invalid "$@" \
    sh "$ROOT_DIR/scripts/clone-agent.sh" "$tmp/dest" >/dev/null 2>&1
}

run_clone AGENT_COMMIT="$first" || fail "clone with AGENT_COMMIT failed"
[ "$(git -C "$tmp/dest" rev-parse HEAD)" = "$first" ] || fail "AGENT_COMMIT was not checked out"

rm -rf "$tmp/dest"
if run_clone AGENT_COMMIT=0000000000000000000000000000000000000000; then
  fail "an unknown AGENT_COMMIT did not fail"
fi

echo "clone agent commit ok"
