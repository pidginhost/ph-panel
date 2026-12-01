#!/usr/bin/env bash
# Prints the commit of the newest green pipeline on the agent's main branch
# whose test and build jobs ran and passed.
# The deploy bundle builds the agent from that commit, so a bundle never
# pairs the panel with an agent commit whose own pipeline failed or is
# still running.
#
# Usage: latest-green-agent.sh <api-v4-url> <agent-project-id>
# Auth: AGENT_API_TOKEN (read_api), else CI_JOB_TOKEN with READ_PIPELINES
#       and READ_JOBS in the agent project's fine-grained job token allowlist.
#       The token goes to curl in a header file, never on its command line.
set -euo pipefail

api="${1:?usage: latest-green-agent.sh <api-v4-url> <agent-project-id>}"
project="${2:?agent project id required}"

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
umask 077
if [[ -n "${AGENT_API_TOKEN:-}" ]]; then
    printf 'PRIVATE-TOKEN: %s\n' "$AGENT_API_TOKEN" >"$tmp/headers"
elif [[ -n "${CI_JOB_TOKEN:-}" ]]; then
    printf 'JOB-TOKEN: %s\n' "$CI_JOB_TOKEN" >"$tmp/headers"
else
    echo "latest-green-agent: set AGENT_API_TOKEN or CI_JOB_TOKEN" >&2
    exit 1
fi

# A green pipeline is not enough: agent Go jobs only run when Go files
# change, so a docs-only commit is green without having tested anything.
# Take the newest green pipeline whose test and build jobs both passed.
pipeline_page=1
while :; do
    curl -fsS -H "@$tmp/headers" \
        "$api/projects/$project/pipelines?ref=main&status=success&order_by=id&sort=desc&per_page=20&page=$pipeline_page" \
        >"$tmp/pipelines.json"
    jq -r 'if type != "array" then error("expected a pipeline array") else
        .[] | "\(.id) \(.sha)" end' "$tmp/pipelines.json" >"$tmp/candidates"
    while read -r id sha; do
        [[ "$id" =~ ^[0-9]+$ ]] || continue
        job_page=1
        tested=false
        built=false
        while :; do
            curl -fsS -H "@$tmp/headers" \
                "$api/projects/$project/pipelines/$id/jobs?scope%5B%5D=success&per_page=100&page=$job_page" \
                >"$tmp/jobs.json"
            jq -r 'if type != "array" then error("expected a job array") else
                [any(.[]; .name == "test"), any(.[]; .name == "build"), length] | @tsv end' \
                "$tmp/jobs.json" >"$tmp/job-summary"
            read -r page_tested page_built job_count <"$tmp/job-summary"
            if [[ "$page_tested" == true ]]; then tested=true; fi
            if [[ "$page_built" == true ]]; then built=true; fi
            if [[ "$tested" == true && "$built" == true ]]; then
                if [[ ! "$sha" =~ ^[0-9a-f]{40}$ ]]; then
                    echo "latest-green-agent: pipeline $id has an invalid commit id" >&2
                    exit 1
                fi
                printf '%s\n' "$sha"
                exit 0
            fi
            [[ "$job_count" -eq 100 ]] || break
            job_page=$((job_page + 1))
        done
    done <"$tmp/candidates"
    [[ "$(jq 'length' "$tmp/pipelines.json")" -eq 20 ]] || break
    pipeline_page=$((pipeline_page + 1))
done
echo "latest-green-agent: no green agent pipeline on main ran both test and build" >&2
exit 1
