#!/usr/bin/env bash
# Exercise the CI publication commands against a registry fixture, including
# failed uploads, readers holding an older manifest, and stale pipelines.
set -euo pipefail
ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
fail() { echo "publish-deploy-bundle: $*" >&2; exit 1; }
mkdir -p "$tmp/bin" "$tmp/work/scripts" "$tmp/work/dist" "$tmp/registry"

awk '
  /^deploy-bundle:/ { job = 1; next }
  job && /^  script:/ { script = 1; next }
  script && /^  [a-z_]+:/ { exit }
  script { print }
' "$ROOT_DIR/.gitlab-ci.yml" | sed -e '/^ *- |$/d' -e 's/^ *- //' >"$tmp/commands"
[[ -s "$tmp/commands" ]] || fail "missing CI script"
for command in make pnpm; do
  printf '#!/usr/bin/env sh\nexit 0\n' >"$tmp/bin/$command"
done
printf '#!/usr/bin/env sh\nexit 0\n' >"$tmp/work/scripts/build-deploy-bundle.sh"
if [[ -f "$ROOT_DIR/scripts/publish-deploy-bundle.sh" ]]; then
  ln -s "$ROOT_DIR/scripts/publish-deploy-bundle.sh" "$tmp/work/scripts/publish-deploy-bundle.sh"
fi
cat >"$tmp/bin/curl" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
upload='' output='' url='' write_code=0 follow=0 auth='' method=GET
while (($#)); do
  case "$1" in
    --upload-file) upload="$2"; shift ;;
    --output|-o) output="$2"; shift ;;
    --write-out|-w) write_code=1; shift ;;
    --location) follow=1 ;;
    --request|-X) method="$2"; shift ;;
    --config)
      if grep -qx 'user = "gitlab-ci-token:fixture"' "$2"; then auth=basic
      elif grep -qx 'header = "JOB-TOKEN: fixture"' "$2"; then auth=header
      else exit 96; fi
      shift ;;
    --header|-H) shift ;;
    https://*) url="$1" ;;
  esac
  shift
done
status() { if [[ "$write_code" == 1 ]]; then printf '%s' "$1"; fi; }
api=https://registry.example.invalid/api/v4/projects/837/packages
if [[ "$url" == "$api?"* || "$method" == DELETE ]]; then
  [[ "$url" == "$api"* ]] || exit 97
  # Packages API: build-N has id N; main and tags list with id 0 so that
  # deleting one is caught below.
  [[ "$auth" == header && "$follow" == 0 && "${API_ERROR:-0}" == 0 ]] || exit 22
  rest="${url#"$api"}"
  if [[ "$method" == DELETE ]]; then
    if [[ "${REDIRECT_DELETE:-0}" == 1 ]]; then status 302; exit 0; fi
    [[ "$rest" =~ ^/([1-9][0-9]*)$ && -d "$REGISTRY/build-${BASH_REMATCH[1]}" ]] || exit 97
    rm -rf "$REGISTRY/build-${BASH_REMATCH[1]}"
    printf '%s\n' "build-${BASH_REMATCH[1]}" >>"$DELETE_LOG"
    status 204
    exit 0
  fi
  [[ "$method" == GET && "$rest" == '?package_name=phpanel&package_type=generic&per_page=100&page='* ]] || exit 97
  page="${rest##*page=}"
  if [[ "$page" == 2 && "${EMPTY_PAGE:-0}" == 1 ]]; then
    [[ -z "$output" ]] || : >"$output"
    status 200
    exit 0
  fi
  (cd "$REGISTRY" && printf '%s\n' */) | jq -Rn --argjson page "$page" --argjson overlap "${PAGE_OVERLAP:-0}" '
    [inputs | rtrimstr("/") as $version
     | (($version | ltrimstr("build-") | tonumber?) // 0) as $id
     | {id: $id, name: "phpanel", version: $version, created_at: ($id | todateiso8601)}]
    | sort_by(.id)
    # A GitLab name filter includes partial matches. Split real builds across pages.
    | [range(101 - length) | {id: (1000 + .), name: "phpanel-extra", version: "build-1"}] + .
    # An unrelated upload between offset-based requests can repeat a package.
    | if $overlap == 1 and $page > 1 then [.[0]] + . else . end
    | .[(($page - 1) * 100):($page * 100)]' >"${output:-/dev/stdout}"
  status 200
  exit 0
fi
[[ "$auth" == basic ]] || exit 96
[[ -n "$upload" || "$follow" == 1 ]] || exit 96
path="${url#"$PACKAGE_REGISTRY_URL/"}"
[[ "$path" != "$url" && "$path" != *..* ]] || exit 97
if [[ -n "$upload" ]]; then
  [[ "$path" != "${FAIL_UPLOAD:-}" ]] || exit 22
  if [[ "$path" == "${REJECT_UPLOAD:-}" ]]; then status "$UPLOAD_STATUS"; exit 0; fi
  mkdir -p "$REGISTRY/$(dirname "$path")"
  cp "$upload" "$REGISTRY/$path"
  printf '%s\n' "$path" >>"$UPLOAD_LOG"
  status 201
elif [[ "${GET_ERROR:-0}" == 1 ]]; then
  status 403
elif [[ -f "$REGISTRY/$path" ]]; then
  if [[ -n "$output" ]]; then cp "$REGISTRY/$path" "$output"; else cat "$REGISTRY/$path"; fi
  status 200
else
  [[ -z "$output" ]] || : >"$output"
  status 404
fi
SH
chmod +x "$tmp/bin/"* "$tmp/work/scripts/build-deploy-bundle.sh"
export PATH="$tmp/bin:$PATH" REGISTRY="$tmp/registry" UPLOAD_LOG="$tmp/uploads" DELETE_LOG="$tmp/deletes"
export PACKAGE_REGISTRY_URL=https://registry.example.invalid/api/v4/projects/837/packages/generic/phpanel CI_JOB_TOKEN=fixture
export CI_API_V4_URL=https://registry.example.invalid/api/v4 CI_PROJECT_ID=837
export CI_COMMIT_SHORT_SHA=12345678 CI_COMMIT_TAG='' CI_COMMIT_BRANCH=main

prepare() {
  export CI_PIPELINE_ID="$1" CI_JOB_ID="$2"
  printf 'bundle from job %s\n' "$CI_JOB_ID" >"$tmp/work/dist/phpanel-deploy.tar.gz"
  printf 'PIPELINE_ID=%s\nPACKAGE_VERSION=%s\n' "$CI_PIPELINE_ID" "${CI_COMMIT_TAG:-build-$CI_JOB_ID}" >"$tmp/work/dist/BUILD-INFO"
  : >"$UPLOAD_LOG"
  : >"$DELETE_LOG"
}
publish() { (cd "$tmp/work" && bash -eu "$tmp/commands") >"$tmp/output" 2>&1; }
check_snapshot() {
  local version
  version="$(sed -n 's/^PACKAGE_VERSION=//p' "$1")"
  [[ -f "$REGISTRY/$version/phpanel-deploy.tar.gz" ]] || fail "manifest points at a missing bundle"
  (cd "$REGISTRY/$version" && sha256sum -c phpanel-deploy.tar.gz.sha256 >/dev/null) || fail "snapshot checksum mismatch"
  cmp "$1" "$REGISTRY/$version/BUILD-INFO" || fail "snapshot metadata mismatch"
}

prepare 100 200
publish || fail "first publication failed"
check_snapshot "$REGISTRY/main/BUILD-INFO"
cp "$REGISTRY/main/BUILD-INFO" "$tmp/old-manifest"
[[ ! -e "$REGISTRY/main/phpanel-deploy.tar.gz" ]] || fail "main carries a mutable tarball"

prepare 101 201
FAIL_UPLOAD=build-201/phpanel-deploy.tar.gz.sha256 publish && fail "upload failure was ignored"
cmp "$tmp/old-manifest" "$REGISTRY/main/BUILD-INFO" || fail "failed upload moved main"
check_snapshot "$tmp/old-manifest"

prepare 101 202
publish || fail "second publication failed"
check_snapshot "$REGISTRY/main/BUILD-INFO"
check_snapshot "$tmp/old-manifest"
[[ "$(tail -n 1 "$UPLOAD_LOG")" == main/BUILD-INFO ]] || fail "main moved before the snapshot completed"
cp "$REGISTRY/main/BUILD-INFO" "$tmp/new-manifest"

prepare 99 203
publish || fail "stale pipeline was not handled"
cmp "$tmp/new-manifest" "$REGISTRY/main/BUILD-INFO" || fail "an older pipeline rolled main back"
[[ ! -s "$UPLOAD_LOG" ]] || fail "stale pipeline published files"
[[ ! -s "$DELETE_LOG" ]] || fail "stale pipeline pruned builds"

prepare 102 204
GET_ERROR=1 publish && fail "registry read failure was ignored"
[[ ! -s "$UPLOAD_LOG" ]] || fail "registry read failure still published files"

# Keep the current build, the newest other builds, main and releases.
mkdir -p "$REGISTRY/v0.9.0"
for job in 150 151 152 153 154 155; do mkdir -p "$REGISTRY/build-$job"; done
prepare 104 209
for code in 302 200; do
  REJECT_UPLOAD=main/BUILD-INFO UPLOAD_STATUS=$code publish && fail "pointer upload accepted HTTP $code"
  cmp "$tmp/new-manifest" "$REGISTRY/main/BUILD-INFO" || fail "rejected upload moved main"
  [[ ! -s "$DELETE_LOG" ]] || fail "pruned after a rejected pointer upload"
done

prepare 105 207
# The upload destination determines which project's package list may be pruned.
CI_PROJECT_ID=999 publish || fail "publication with old builds failed"
check_snapshot "$REGISTRY/main/BUILD-INFO"
if grep -q 'pruning old builds failed' "$tmp/output"; then fail "pruning failed"; fi
[[ "$(cd "$REGISTRY" && echo build-*)" == "build-200 build-201 build-202 build-207 build-209" ]] ||
  fail "kept the wrong builds: $(cd "$REGISTRY" && echo build-*)"
[[ -d "$REGISTRY/v0.9.0" && -f "$REGISTRY/main/BUILD-INFO" ]] || fail "pruned main or a release"

# A job ID can be older than other registry entries. Reserve a slot for main.
prepare 106 110
PAGE_OVERLAP=1 publish || fail "publication of an older build version failed"
check_snapshot "$REGISTRY/main/BUILD-INFO"
[[ "$(cd "$REGISTRY" && echo build-*)" == "build-110 build-201 build-202 build-207 build-209" ]] ||
  fail "the current build did not count toward the retention limit"

prepare 107 210
EMPTY_PAGE=1 publish || fail "an empty list response failed publication"
[[ ! -s "$DELETE_LOG" ]] || fail "pruned from a partial listing"
grep -q 'pruning old builds failed' "$tmp/output" || fail "accepted an empty page body"

prepare 108 208
API_ERROR=1 publish || fail "a failed prune failed the publication"
check_snapshot "$REGISTRY/main/BUILD-INFO"
grep -q 'build-208' "$REGISTRY/main/BUILD-INFO" || fail "a failed prune kept main back"
grep -q 'pruning old builds failed' "$tmp/output" || fail "a failed prune was silent"

prepare 109 211
REDIRECT_DELETE=1 publish || fail "a rejected deletion failed publication"
check_snapshot "$REGISTRY/main/BUILD-INFO"
grep -q 'pruning old builds failed' "$tmp/output" || fail "a rejected deletion was silent"
[[ ! -s "$DELETE_LOG" ]] || fail "a redirected deletion removed a build"

prepare 110 212
publish || fail "cleanup retry failed publication"
[[ "$(cd "$REGISTRY" && echo build-*)" == "build-208 build-209 build-210 build-211 build-212" ]] ||
  fail "cleanup did not recover on the next publication"

cp "$REGISTRY/main/BUILD-INFO" "$tmp/new-manifest"
export CI_COMMIT_TAG=v1.0.0 CI_COMMIT_BRANCH=''
prepare 103 205
publish || fail "tag publication failed"
check_snapshot "$REGISTRY/v1.0.0/BUILD-INFO"
cmp "$tmp/new-manifest" "$REGISTRY/main/BUILD-INFO" || fail "tag publication moved main"
[[ ! -s "$DELETE_LOG" ]] || fail "tag publication pruned builds"

# Release versions are immutable in the registry. A retry after a partial
# upload is refused and says how to recover.
prepare 103 205
REJECT_UPLOAD=v1.0.0/phpanel-deploy.tar.gz UPLOAD_STATUS=403 publish && fail "a refused release upload was ignored"
grep -q 'v1.0.0 .*delete the partial package version' "$tmp/output" || fail "a refused release upload does not say how to recover"
[[ ! -s "$UPLOAD_LOG" ]] || fail "a refused release upload went on uploading"

# Authentication, size and rate-limit failures are not duplicate uploads.
for code in 401 413 429 500; do
  REJECT_UPLOAD=v1.0.0/phpanel-deploy.tar.gz UPLOAD_STATUS=$code publish && fail "accepted HTTP $code"
  grep -q "HTTP $code" "$tmp/output" || fail "missing registry error HTTP $code"
  if grep -q 'delete' "$tmp/output"; then fail "suggested deletion on HTTP $code"; fi
  [[ ! -s "$UPLOAD_LOG" ]] || fail "continued publishing after HTTP $code"
done

export CI_COMMIT_TAG='' CI_COMMIT_BRANCH=feature
prepare 104 206
publish || fail "MR build failed"
[[ ! -s "$UPLOAD_LOG" ]] || fail "MR build published files"

awk '/^deploy-bundle:/ { job=1; next } job && /^[^ #]/ { exit } job' "$ROOT_DIR/.gitlab-ci.yml" >"$tmp/job"
grep -q '^  resource_group: deploy-bundle$' "$tmp/job" || fail "publication is not serialized"
echo "deploy bundle publication ok"
