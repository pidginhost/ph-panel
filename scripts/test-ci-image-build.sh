#!/usr/bin/env bash
# Runs ci/images/build-image.sh with a stub BuildKit. A merge request must
# push only to the project's own registry with the job token, never with or
# to the shared Harbor registry. main must publish to Harbor and skip a tag
# that is already there.
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
fail() {
  echo "ci-image-build: $*" >&2
  cat "$tmp/out" >&2 2>/dev/null || true
  exit 1
}

mkdir -p "$tmp/bin"
cat >"$tmp/bin/buildctl-daemonless.sh" <<'SH'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$TEST_LOG"
printf '%s\n' "${DOCKER_CONFIG:-$HOME/.docker}" >>"$TEST_LOG.configs"
cp "${DOCKER_CONFIG:-$HOME/.docker}/config.json" "$TEST_AUTH" || exit 1
if [ -n "${CI_IMAGES_REGISTRY_USER+x}${CI_IMAGES_REGISTRY_PASSWORD+x}${CI_JOB_TOKEN+x}" ]; then
  echo "Registry credentials reached the BuildKit environment" >&2
  exit 1
fi
# The probe builds a one-line Dockerfile outside ci/images.
case " $* " in
  *' --local context=ci/images/'*) exit "${BUILD_EXIT:-0}" ;;
  *)
    n="$(cat "$TEST_LOG.probes" 2>/dev/null || echo 0)"
    echo $((n + 1)) >"$TEST_LOG.probes"
    if [ "${PROBE_FAIL_FIRST:-0}" = 1 ] && [ "$n" = 0 ]; then
      echo 'could not connect to buildkitd.sock' >&2
      exit 1
    fi
    [ "${TAG_PUBLISHED:-0}" = 1 ] && exit 0
    if [ -n "${PROBE_ERROR:-}" ]; then
      echo "$PROBE_ERROR" >&2
      exit 1
    fi
    for arg in "$@"; do
      case "$arg" in context=*) ref="$(awk '/^FROM / {print $2}' "${arg#context=}/Dockerfile")" ;; esac
    done
    echo "error: failed to solve: $ref: failed to resolve source metadata for $ref: $ref: not found" >&2
    exit 1 ;;
esac
SH
chmod +x "$tmp/bin/buildctl-daemonless.sh"

run() {
  local status=0 config
  : >"$tmp/log"
  : >"$tmp/log.configs"
  rm -f "$tmp/auth.json" "$tmp/log.probes"
  mkdir -p "$tmp/home"
  (cd "$ROOT_DIR" && env -i PATH="$tmp/bin:$PATH" HOME="$tmp/home" TEST_LOG="$tmp/log" TEST_AUTH="$tmp/auth.json" \
    IMAGE_NAME=ci-go CI_IMAGES_TAG=v99 CI_COMMIT_SHA=abcdef \
    CI_IMAGES_REGISTRY=harbor.example.invalid/phpanel \
    CI_IMAGES_REGISTRY_USER=harbor-user CI_IMAGES_REGISTRY_PASSWORD=harbor-secret \
    CI_REGISTRY=gitlab.example.invalid:5050 CI_JOB_TOKEN=job-token-secret \
    CI_REGISTRY_IMAGE=gitlab.example.invalid:5050/group/panel \
    "$@" sh ci/images/build-image.sh) >"$tmp/out" 2>&1 || status=$?
  while IFS= read -r config; do
    [[ ! -e "$config/config.json" ]] || fail "build left an auth file behind"
  done <"$tmp/log.configs"
  return "$status"
}
auth_for() { printf '%s:%s' "$1" "$2" | base64 | tr -d '\n'; }

# Merge request: project registry, job token, version tag only.
run CI_PIPELINE_SOURCE=merge_request_event CI_MERGE_REQUEST_IID=42 CI_IMAGES_TAG=mr-42-abcdef || fail "merge request build failed"
[ "$(wc -l <"$tmp/log" | tr -d ' ')" = 1 ] || fail "merge request ran more than one build"
grep -qF -- '--output type=image,name=gitlab.example.invalid:5050/group/panel/ci-images/ci-go:mr-42-abcdef,push=true' "$tmp/log" ||
  fail "merge request did not push to its own registry path"
grep -qF -- '--local context=ci/images/ci-go --local dockerfile=ci/images/ci-go' "$tmp/log" || fail "merge request built the wrong context"
! grep -Eq 'harbor|:latest' "$tmp/log" || fail "merge request build touched Harbor or :latest"
grep -qF "\"gitlab.example.invalid:5050\":{\"auth\":\"$(auth_for gitlab-ci-token job-token-secret)\"}" "$tmp/auth.json" ||
  fail "merge request did not authenticate with the job token"
! grep -q harbor "$tmp/auth.json" || fail "merge request wrote Harbor credentials"
! grep -q 'secret' "$tmp/log" || fail "a credential reached the BuildKit command line"

run CI_PIPELINE_SOURCE=merge_request_event CI_MERGE_REQUEST_IID=42 CI_IMAGES_TAG=mr-42-abcdef BUILD_EXIT=1 && fail "a failed MR build passed"

run CI_PIPELINE_SOURCE=merge_request_event CI_IMAGES_TAG=mr-42-abcdef && fail "a merge request without an IID was built"
[ ! -s "$tmp/log" ] || fail "a merge request without an IID ran BuildKit"

run CI_PIPELINE_SOURCE=merge_request_event CI_MERGE_REQUEST_IID=42 CI_IMAGES_TAG=mr-42-abcdef CI_JOB_TOKEN= && fail "an empty job token was accepted"
[ ! -s "$tmp/log" ] || fail "a merge request without a token ran BuildKit"
run CI_PIPELINE_SOURCE=push CI_COMMIT_BRANCH=main CI_IMAGES_REGISTRY_PASSWORD= && fail "empty Harbor password was accepted"
[ ! -s "$tmp/log" ] || fail "main ran BuildKit without credentials"

run CI_PIPELINE_SOURCE=merge_request_event CI_MERGE_REQUEST_IID=42 && fail "an MR used the main tag"
[ ! -s "$tmp/log" ] || fail "an MR ran BuildKit for a different tag"

# main, new tag: Harbor with both tags and the registry cache.
run CI_PIPELINE_SOURCE=push CI_COMMIT_BRANCH=main || fail "main build failed"
[ "$(wc -l <"$tmp/log" | tr -d ' ')" = 2 ] || fail "main did not probe and then build"
probe="$(head -n 1 "$tmp/log")"
build="$(tail -n 1 "$tmp/log")"
[[ "$probe" == *'--opt image-resolve-mode=pull'* ]] || fail "probe could use a cached image"
[[ "$probe" != *push=true* ]] || fail "the probe pushed"
grep -qF -- '--output type=image,"name=harbor.example.invalid/phpanel/ci-go:v99,harbor.example.invalid/phpanel/ci-go:latest",push=true' <<<"$build" ||
  fail "main did not push both tags to Harbor"
grep -qF -- '--import-cache type=registry,ref=harbor.example.invalid/phpanel/ci-go:latest' <<<"$build" ||
  fail "main lost its registry cache"
grep -qF "\"harbor.example.invalid\":{\"auth\":\"$(auth_for harbor-user harbor-secret)\"}" "$tmp/auth.json" ||
  fail "main did not authenticate to Harbor"
! grep -q 'secret' "$tmp/log" || fail "a credential reached the BuildKit command line"

run CI_PIPELINE_SOURCE=push CI_COMMIT_BRANCH=main BUILD_EXIT=1 && fail "a failed main build passed"

# main, tag already published: no build, no push.
run CI_PIPELINE_SOURCE=push CI_COMMIT_BRANCH=main TAG_PUBLISHED=1 || fail "main with a published tag failed"
[ "$(wc -l <"$tmp/log" | tr -d ' ')" = 1 ] || fail "main rebuilt a published tag"
! grep -qF 'push=true' "$tmp/log" || fail "main pushed over a published tag"
grep -q 'CI_IMAGES_TAG' "$tmp/out" || fail "a skipped build does not say to bump CI_IMAGES_TAG"

# A daemon that fails to start on the first probe gets a second one.
run CI_PIPELINE_SOURCE=push CI_COMMIT_BRANCH=main TAG_PUBLISHED=1 PROBE_FAIL_FIRST=1 || fail "a retried probe failed"
[ "$(wc -l <"$tmp/log" | tr -d ' ')" = 2 ] || fail "a failed probe was not retried once"
! grep -qF 'push=true' "$tmp/log" || fail "a retried probe still pushed over a published tag"

# A probe failure is not proof that the tag is absent.
for error in 'connection refused' 'unauthorized' 'buildkitd: not found' \
  'error: failed to solve: harbor.example.invalid/phpanel/ci-go:v9: not found'; do
  run CI_PIPELINE_SOURCE=push CI_COMMIT_BRANCH=main PROBE_ERROR="$error" && fail "inconclusive probe passed"
  [ "$(wc -l <"$tmp/log" | tr -d ' ')" = 2 ] || fail "inconclusive probe was not retried once"
  ! grep -qF 'push=true' "$tmp/log" || fail "inconclusive probe allowed a push"
done

# Any other ref: nothing.
run CI_PIPELINE_SOURCE=push CI_COMMIT_BRANCH=feature && fail "a feature branch built an image"
[ ! -s "$tmp/log" ] || fail "a feature branch ran BuildKit"

echo "ci image build ok"
