#!/usr/bin/env bash
# Writes shell-readable BUILD-INFO for the deploy bundle.
#
# Usage: write-build-info.sh <out-file> <panel-repo> <agent-dir> <migrations-dir>
# Env: VERSION (required), CI_PIPELINE_ID, CI_JOB_ID, CI_COMMIT_TAG (optional)
set -euo pipefail

out="${1:?usage: write-build-info.sh <out-file> <panel-repo> <agent-dir> <migrations-dir>}"
panel_repo="${2:?panel repo required}"
agent_dir="${3:?staged agent directory required}"
migrations="${4:?migrations dir required}"

version="${VERSION:?VERSION is required}"
if [[ ! "$version" =~ ^[A-Za-z0-9.+~_-]+$ ]]; then
    echo "write-build-info: unsafe VERSION: $version" >&2
    exit 1
fi
pipeline="${CI_PIPELINE_ID:-local}"
if [[ ! "$pipeline" =~ ^[A-Za-z0-9]+$ ]]; then
    echo "write-build-info: unsafe CI_PIPELINE_ID: $pipeline" >&2
    exit 1
fi
job="${CI_JOB_ID:-local}"
if [[ ! "$job" =~ ^[A-Za-z0-9]+$ ]]; then
    echo "write-build-info: unsafe CI_JOB_ID" >&2
    exit 1
fi
package_version="${CI_COMMIT_TAG:-build-$job}"
if [[ ! "$package_version" =~ ^[A-Za-z0-9][A-Za-z0-9.+_-]*$ ]]; then
    echo "write-build-info: unsafe package version" >&2
    exit 1
fi

panel_commit="$(git -C "$panel_repo" rev-parse --verify 'HEAD^{commit}')"
agent_commit=none
if [[ -d "$agent_dir" ]]; then
    # A sibling checkout can be newer than dist/, or unrelated to binaries
    # supplied through AGENT_*_BINARY. Read the artifacts we actually ship.
    for name in phpanel-agent phpanel-agent-tool phpanel-cgexec; do
        info="$(go version -m "$agent_dir/$name-linux-amd64")"
        revision="$(awk '$1 == "build" && $2 ~ /^vcs.revision=/ { sub(/^vcs.revision=/, "", $2); print $2 }' <<<"$info")"
        modified="$(awk '$1 == "build" && $2 ~ /^vcs.modified=/ { sub(/^vcs.modified=/, "", $2); print $2 }' <<<"$info")"
        if [[ ! "$revision" =~ ^[0-9a-f]{40}$ || "$modified" != false ]]; then
            echo "write-build-info: $name needs a clean Git revision in its Go build settings" >&2
            exit 1
        fi
        if [[ "$agent_commit" != none && "$revision" != "$agent_commit" ]]; then
            echo "write-build-info: agent binaries have different revisions" >&2
            exit 1
        fi
        agent_commit="$revision"
    done
fi

[[ -d "$migrations" ]] || { echo "write-build-info: no migrations dir $migrations" >&2; exit 1; }
schema=0
for f in "$migrations"/[0-9]*.up.sql; do
    [[ -e "$f" ]] || continue
    n="${f##*/}"
    n="${n%%_*}"
    n=$((10#$n))
    (( n > schema )) && schema=$n
done
(( schema > 0 )) || { echo "write-build-info: no up migrations in $migrations" >&2; exit 1; }

{
    echo "BUILD_ID=${panel_commit:0:12}-${agent_commit:0:12}"
    echo "PANEL_COMMIT=$panel_commit"
    echo "AGENT_COMMIT=$agent_commit"
    # Quoting also prevents tilde expansion when an operator sources the file.
    echo "VERSION='$version'"
    echo "SCHEMA_VERSION=$schema"
    echo "PIPELINE_ID=$pipeline"
    echo "PACKAGE_VERSION=$package_version"
} >"$out"
