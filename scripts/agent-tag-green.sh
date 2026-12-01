#!/usr/bin/env bash
# Exits 0 when the agent project has a passed pipeline for <tag> at
# <commit>, the agent commit a release tag builds into the deploy bundle.
#
# Usage: agent-tag-green.sh <api-v4-url> <agent-project-id> <tag> <commit>
# Auth: AGENT_API_TOKEN (read_api), else CI_JOB_TOKEN with READ_PIPELINES and
#       READ_JOBS in the agent project's allowlist. The token goes to curl in a
#       header file, never on its command line.
set -euo pipefail

api="${1:?usage: agent-tag-green.sh <api-v4-url> <agent-project-id> <tag> <commit>}"
project="${2:?agent project id required}"
tag="${3:?tag required}"
commit="${4:?commit required}"
[[ "$tag" =~ ^v[0-9A-Za-z.+-]+$ ]] || { echo "agent-tag-green: invalid tag $tag" >&2; exit 1; }

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
umask 077
if [[ -n "${AGENT_API_TOKEN:-}" ]]; then
    printf 'PRIVATE-TOKEN: %s\n' "$AGENT_API_TOKEN" >"$tmp/headers"
elif [[ -n "${CI_JOB_TOKEN:-}" ]]; then
    printf 'JOB-TOKEN: %s\n' "$CI_JOB_TOKEN" >"$tmp/headers"
else
    echo "agent-tag-green: set AGENT_API_TOKEN or CI_JOB_TOKEN" >&2
    exit 1
fi

# Tag pipelines only, newest first: the newest pipeline for the commit is
# the one that counts, so a later failed rerun is not hidden by an older pass.
curl -fsS --globoff -G -H "@$tmp/headers" \
    --data-urlencode "ref=$tag" --data-urlencode "sha=$commit" --data-urlencode "scope=tags" \
    --data-urlencode "order_by=id" --data-urlencode "sort=desc" --data-urlencode "per_page=1" \
    "$api/projects/$project/pipelines" >"$tmp/pipelines.json"
id="$(jq -sr --arg sha "$commit" --arg ref "$tag" \
    'if length != 1 or (.[0] | type != "array") then error("expected one pipeline array") else
     .[0][0] | select(.sha == $sha and .ref == $ref and .status == "success") | .id end' \
    "$tmp/pipelines.json")"
if [[ "$id" =~ ^[0-9]+$ ]]; then
    missing='["test","build"]'
    page=1
    while :; do
        curl -fsS --globoff -G -H "@$tmp/headers" --data-urlencode "scope[]=success" \
            --data-urlencode "per_page=100" --data-urlencode "page=$page" \
            "$api/projects/$project/pipelines/$id/jobs" >"$tmp/jobs.json"
        missing="$(jq -ce --argjson missing "$missing" '
            if type != "array" then error("expected a job array")
            else $missing - [.[] | select(.status == "success") | .name] end
        ' "$tmp/jobs.json")"
        [[ "$missing" != '[]' ]] || exit 0
        [[ "$(jq 'length' "$tmp/jobs.json")" == 100 ]] || break
        page=$((page + 1))
    done
fi
echo "agent-tag-green: $tag at $commit needs a passed tag pipeline with successful test and build jobs; retry deploy-bundle once it passes" >&2
exit 1
