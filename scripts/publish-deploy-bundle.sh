#!/usr/bin/env bash
# The deploy-bundle resource_group serializes the main pointer check and write.
# Each job has its own snapshot so interrupted uploads cannot break readers.
set -euo pipefail

if [[ -n "${CI_COMMIT_TAG:-}" ]]; then
    package_version="$CI_COMMIT_TAG"
elif [[ "${CI_COMMIT_BRANCH:-}" == main ]]; then
    [[ "${CI_PIPELINE_ID:-}" =~ ^[1-9][0-9]*$ && "${CI_JOB_ID:-}" =~ ^[1-9][0-9]*$ ]] || {
        echo "publish-deploy-bundle: numeric pipeline and job IDs required" >&2
        exit 1
    }
    package_version="build-$CI_JOB_ID"
else
    exit 0
fi
[[ "$package_version" =~ ^[A-Za-z0-9][A-Za-z0-9.+_-]*$ ]] || exit 1
grep -qxF "PACKAGE_VERSION=$package_version" dist/BUILD-INFO || {
    echo "publish-deploy-bundle: BUILD-INFO package version does not match this job" >&2
    exit 1
}

umask 077
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
# Basic auth lets curl drop credentials on cross-origin object-store
# redirects. A custom JOB-TOKEN header would be forwarded by --location.
printf 'user = "gitlab-ci-token:%s"\n' "${CI_JOB_TOKEN:?CI_JOB_TOKEN is required}" >"$tmp/curl.conf"
registry="${PACKAGE_REGISTRY_URL:?PACKAGE_REGISTRY_URL is required}"
registry="${registry%/}"

# curl --fail accepts redirects. Only a completed write may advance main or
# start deletion, and requests with a job-token header must never follow one.
registry_request() {
    local expected="$1" status
    shift
    status="$(curl --fail --silent --show-error --write-out '%{http_code}' "$@")" || return 1
    if [[ "$status" != "$expected" ]]; then
        echo "publish-deploy-bundle: registry returned HTTP $status, expected $expected" >&2
        return 1
    fi
}

# main keeps its newest builds, so a reader holding a recent pointer still
# finds its bundle; releases are never pruned. A failed prune only leaves
# extra builds behind.
keep_builds=5
prune_builds() {
    local name="${registry##*/}" api="${registry%/generic/*}" page=1 count id
    # A registry override must never cause deletions in a different project.
    [[ "$api" == */packages && "$registry" == "$api/generic/$name" && -n "$name" ]] || return 1
    printf 'header = "JOB-TOKEN: %s"\n' "$CI_JOB_TOKEN" >"$tmp/api.conf" || return 1
    : >"$tmp/packages" || return 1
    while :; do
        registry_request 200 --config "$tmp/api.conf" --output "$tmp/page" \
            "$api?package_name=$name&package_type=generic&per_page=100&page=$page" || return 1
        count="$(jq -es 'if length == 1 and (.[0] | type == "array") then .[0] | length
            else error("expected one package list") end' "$tmp/page")" || return 1
        (( count > 0 )) || break
        cat "$tmp/page" >>"$tmp/packages" || return 1
        page=$((page + 1))
    done
    jq -cs --arg name "$name" --arg current "$package_version" --argjson keep "$keep_builds" '
        add // []
        | map(select(.name == $name and .version != $current)
              | select(.version | strings | test("^build-[0-9]+$")))
        # Offset pagination can repeat a row when another publisher adds a package.
        | unique_by(.id) | sort_by(.created_at, .id) | reverse | .[($keep - 1):][].id' "$tmp/packages" >"$tmp/ids" || return 1
    while IFS= read -r id; do
        [[ "$id" =~ ^[1-9][0-9]*$ ]] || return 1
        registry_request 204 --config "$tmp/api.conf" --output /dev/null \
            --request DELETE "$api/$id" || return 1
    done <"$tmp/ids"
}

if [[ -z "${CI_COMMIT_TAG:-}" ]]; then
    # A slow older pipeline may get the resource group after a newer one.
    # Treat only 404 as an empty channel; authentication and network errors
    # must not allow a stale build to replace a pointer we could not read.
    status="$(curl --silent --show-error --location --config "$tmp/curl.conf" \
        --output "$tmp/current" --write-out '%{http_code}' "$registry/main/BUILD-INFO")"
    case "$status" in
        200)
            current="$(sed -n 's/^PIPELINE_ID=//p' "$tmp/current")"
            [[ "$current" =~ ^[1-9][0-9]*$ ]] || {
                echo "publish-deploy-bundle: invalid current pipeline ID" >&2
                exit 1
            }
            if (( current > CI_PIPELINE_ID )); then
                echo "publish-deploy-bundle: newer pipeline already published"
                exit 0
            fi
            ;;
        404) ;;
        *) echo "publish-deploy-bundle: reading main returned HTTP $status" >&2; exit 1 ;;
    esac
fi

# When duplicate uploads are disabled, a retried release can encounter
# files from a previous attempt. HTTP status alone cannot prove that.
upload_version_file() {
    local status
    status="$(curl --silent --show-error --write-out '%{http_code}' --config "$tmp/curl.conf" \
        --output /dev/null --upload-file "dist/$1" "$registry/$package_version/$1")" || return 1
    [[ "$status" == 201 ]] && return 0
    if [[ -n "${CI_COMMIT_TAG:-}" && "$status" =~ ^(400|403|409)$ ]]; then
        echo "publish-deploy-bundle: the registry refused $1 for version $package_version (HTTP $status)." \
            "Check permissions and existing files. Only if the upload is incomplete, delete the partial package version, then retry." >&2
    else
        echo "publish-deploy-bundle: registry returned HTTP $status, expected 201" >&2
    fi
    return 1
}
for file in phpanel-deploy.tar.gz phpanel-deploy.tar.gz.sha256 BUILD-INFO; do
    upload_version_file "$file"
done
if [[ -z "${CI_COMMIT_TAG:-}" ]]; then
    registry_request 201 --config "$tmp/curl.conf" --output /dev/null \
        --upload-file dist/BUILD-INFO "$registry/main/BUILD-INFO"
    prune_builds || echo "publish-deploy-bundle: pruning old builds failed" >&2
fi
