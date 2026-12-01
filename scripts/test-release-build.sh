#!/usr/bin/env bash
# Execute the CI checkout and image commands against local Git and Docker fixtures.
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
failures=0
fail() { printf 'FAIL: %s\n' "$*" >&2; failures=$((failures + 1)); }

job() {
  awk -v key="$2:" '$1 == key { on = 1; print; next } on && /^[^ #]/ { exit } on' "$1"
}

section() {
  awk -v key="$1:" '$1 == key { on = 1; next } on && /^  [a-z_]+:/ { exit } on'
}

commands() {
  sed -e '/^ *- |$/d' -e 's/^ *- //'
}

job "$ROOT_DIR/core/.gitlab-ci.yml" .clone_sibling_agent | tail -n +2 | commands > "$tmp/checks.sh"
job "$ROOT_DIR/apps/webmail/.gitlab-ci.yml" .clone_sibling_agent | tail -n +2 | commands > "$tmp/webmail.sh"
job "$ROOT_DIR/.gitlab-ci.yml" deploy-bundle | section before_script | commands > "$tmp/bundle.sh"
job "$ROOT_DIR/core/.gitlab-ci.yml" build | section before_script | commands > "$tmp/image.sh"
job "$ROOT_DIR/core/.gitlab-ci.yml" build | section script | commands > "$tmp/build.sh"
for script in checks webmail bundle image build; do
  [[ -s "$tmp/$script.sh" ]] || { echo "missing CI commands: $script" >&2; exit 1; }
done

REAL_GIT="$(command -v git)"
export REAL_GIT AGENT_FIXTURE="$tmp/agent"
git init -q -b main "$AGENT_FIXTURE"
git -C "$AGENT_FIXTURE" -c user.name=Test -c user.email=test@example.com commit -q --allow-empty -m initial
git -C "$AGENT_FIXTURE" -c user.name=Test -c user.email=test@example.com tag -a v1.0.0 -m release
# git describe prefers the annotated tag if a checkout fetches both aliases.
git -C "$AGENT_FIXTURE" tag v1.0.1
git -C "$AGENT_FIXTURE" tag v1.0.2
tagged_commit="$(git -C "$AGENT_FIXTURE" rev-parse HEAD)"
git -C "$AGENT_FIXTURE" -c user.name=Test -c user.email=test@example.com commit -q --allow-empty -m newer
branch_commit="$(git -C "$AGENT_FIXTURE" rev-parse HEAD)"
# Both a branch and a tag may have the release name. Only the tag is a release.
git -C "$AGENT_FIXTURE" branch v1.0.0
git -C "$AGENT_FIXTURE" branch v2.0.0
git -C "$AGENT_FIXTURE" branch feature
git -C "$AGENT_FIXTURE" -c user.name=Test -c user.email=test@example.com commit -q --allow-empty -m latest
main_commit="$(git -C "$AGENT_FIXTURE" rev-parse HEAD)"

mkdir "$tmp/bin"
cat > "$tmp/bin/git" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
args=()
for arg in "$@"; do
  case "$arg" in
    https://gitlab-ci-token:*) arg="file://$AGENT_FIXTURE" ;;
  esac
  args+=("$arg")
done
exec "$REAL_GIT" "${args[@]}"
SH
cat > "$tmp/bin/docker" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >> "$DOCKER_LOG"
if [[ "$1" == buildx && "${FAIL_BUILDX:-0}" == 1 ]]; then exit 1; fi
if [[ "$1" == push && "${FAIL_PUSH:-0}" == 1 ]]; then exit 1; fi
SH
# The image job runs in a rootless docker image where apk cannot write.
cat > "$tmp/bin/apk" <<'SH'
#!/usr/bin/env sh
if [ "${APK_ROOTLESS:-0}" = 1 ]; then echo "ERROR: Unable to open log: Permission denied" >&2; exit 99; fi
SH
printf '#!/usr/bin/env sh\nexit 0\n' > "$tmp/bin/go"
# Give main and the tag separate pipeline IDs, job lists and commits.
cat > "$tmp/bin/curl" <<'SH'
#!/usr/bin/env bash
case "$*" in
  *"/projects/845/pipelines")
    printf '[{"id":8,"ref":"%s","sha":"%s","status":"success"}]\n' "$CI_COMMIT_TAG" "$TAGGED_AGENT_COMMIT" ;;
  *"/projects/845/pipelines/8/jobs")
    if [[ "$CI_COMMIT_TAG" == v1.0.2 ]]; then
      echo '[]'
    else
      echo '[{"name":"test","status":"success"},{"name":"build","status":"success"}]'
    fi ;;
  *"/projects/845/pipelines?"*) printf '[{"id":7,"sha":"%s","status":"success"}]\n' "$GREEN_AGENT_COMMIT" ;;
  *"/projects/845/pipelines/7/jobs?"*) printf '[{"name":"test","status":"success"},{"name":"build","status":"success"}]\n' ;;
  *) echo "unexpected pipeline API request" >&2; exit 97 ;;
esac
SH
chmod +x "$tmp/bin/"*
export PATH="$tmp/bin:$PATH"
export CI_JOB_TOKEN='' CI_SERVER_HOST=example.invalid
export CI_REGISTRY=registry.example.invalid CI_REGISTRY_USER='' CI_REGISTRY_PASSWORD=''
export CI_REGISTRY_IMAGE=registry.example.invalid/project
export CI_COMMIT_SHA=0123456789abcdef CI_PIPELINE_IID=42
export DOCKER_LOG="$tmp/docker.log"
export CI_API_V4_URL=https://example.invalid/api/v4 AGENT_PROJECT_ID=845 AGENT_API_TOKEN=test-token
export GREEN_AGENT_COMMIT="$branch_commit"
export TAGGED_AGENT_COMMIT="$tagged_commit"

for checkout in checks webmail bundle image; do
  for scenario in release tag-only missing branch default; do
    work="$tmp/$checkout-$scenario"
    mkdir -p "$work/panel"
    ln -s "$ROOT_DIR/scripts" "$work/panel/scripts"
    case "$scenario" in
      release) export CI_COMMIT_TAG=v1.0.0 CI_COMMIT_REF_NAME=v1.0.0 ;;
      tag-only) export CI_COMMIT_TAG=v1.0.1 CI_COMMIT_REF_NAME=v1.0.1 ;;
      missing) export CI_COMMIT_TAG=v2.0.0 CI_COMMIT_REF_NAME=v2.0.0 ;;
      branch) export CI_COMMIT_TAG='' CI_COMMIT_REF_NAME=feature ;;
      default) export CI_COMMIT_TAG='' CI_COMMIT_REF_NAME=absent ;;
    esac
    APK_ROOTLESS=0
    [[ "$checkout" != image ]] || APK_ROOTLESS=1
    export APK_ROOTLESS
    status=0
    (cd "$work/panel" && bash -eu "$tmp/$checkout.sh") > "$work/output" 2>&1 || status=$?
    if [[ "$scenario" == missing ]]; then
      [[ "$status" != 0 ]] || fail "$checkout accepts a branch when the release tag is missing"
      continue
    fi
    if [[ "$status" != 0 ]]; then
      fail "$checkout cannot clone $scenario"
      continue
    fi
    destination="$work/phpanel-server-agent"
    [[ "$checkout" != image ]] || destination="$work/panel/phpanel-server-agent"
    expected="$main_commit"
    if [[ "$checkout" == checks || "$checkout" == webmail ]] && [[ "$scenario" == branch ]]; then expected="$branch_commit"; fi
    [[ "$checkout" != bundle ]] || expected="$GREEN_AGENT_COMMIT"
    [[ -z "$CI_COMMIT_TAG" ]] || expected="$tagged_commit"
    actual="$(git -C "$destination" rev-parse HEAD)"
    [[ "$actual" == "$expected" ]] || fail "$checkout checks out the wrong $scenario revision"
    if [[ -n "$CI_COMMIT_TAG" ]]; then
      version="$(git -C "$destination" describe --tags --always --dirty)"
      [[ "$version" == "$CI_COMMIT_TAG" ]] || fail "$checkout loses the $CI_COMMIT_TAG version stamp: $version"
    fi
  done
done

# A real agent tag can be cloned even when its pipeline lacks required jobs.
work="$tmp/bundle-untested"
mkdir -p "$work/panel"
ln -s "$ROOT_DIR/scripts" "$work/panel/scripts"
if (cd "$work/panel" && APK_ROOTLESS=0 CI_COMMIT_TAG=v1.0.2 bash -eu "$tmp/bundle.sh") > "$work/output" 2>&1; then
  fail "bundle accepts a tag without successful test and build jobs"
fi
[[ "$(git -C "$work/phpanel-server-agent" rev-parse HEAD)" == "$tagged_commit" ]] ||
  fail "untested tag did not reach the pipeline check"

for tag in '' v1.0.0-rc.1 v1.0.0; do
  for fallback in 0 1; do
    export CI_COMMIT_TAG="$tag" FAIL_BUILDX="$fallback" FAIL_PUSH=0
    work="$tmp/build-${tag:-main}-$fallback"
    mkdir "$work"
    : > "$DOCKER_LOG"
    (cd "$work" && bash -eu "$tmp/build.sh") > "$work/output" 2>&1
    image="$CI_REGISTRY_IMAGE/phpanel:${tag:-$CI_COMMIT_SHA}"
    grep -qFx "push $image" "$DOCKER_LOG" || fail "${tag:-main} pushes the wrong source image"
    grep -qF -- "-t $image ." "$DOCKER_LOG" || fail "${tag:-main} builds the wrong source image"
    grep -qFx "IMAGE_TAG=${tag:-$CI_COMMIT_SHA}" "$work/build.env" || fail "${tag:-main} exports the wrong image tag"
    case "$tag" in
      '') alias=latest ;;
      *-*) alias='' ;;
      *) alias=stable ;;
    esac
    if [[ -n "$alias" ]]; then
      if [[ "$fallback" == 0 ]]; then
        grep -qFx "buildx imagetools create --tag $CI_REGISTRY_IMAGE/phpanel:$alias $image" "$DOCKER_LOG" ||
          fail "${tag:-main} promotes the wrong image via buildx"
      else
        grep -qFx "tag $image $CI_REGISTRY_IMAGE/phpanel:$alias" "$DOCKER_LOG" ||
          fail "${tag:-main} promotes the wrong image via docker tag"
        grep -qFx "push $CI_REGISTRY_IMAGE/phpanel:$alias" "$DOCKER_LOG" || fail "missing fallback push"
      fi
    fi
    for forbidden in latest stable "$CI_COMMIT_SHA"; do
      [[ "$forbidden" != "$alias" && "$forbidden" != "${tag:-$CI_COMMIT_SHA}" ]] || continue
      if grep -E '^(push|tag|buildx) ' "$DOCKER_LOG" | grep -qF "phpanel:$forbidden"; then
        fail "${tag:-main} writes or promotes the shared $forbidden image"
      fi
    done
  done
done

# A failed source push must stop before either promotion path or the dotenv output.
export CI_COMMIT_TAG=v1.0.0 FAIL_PUSH=1 FAIL_BUILDX=0
mkdir "$tmp/failed-push"
: > "$DOCKER_LOG"
if (cd "$tmp/failed-push" && bash -eu "$tmp/build.sh") > "$tmp/failed-push/output" 2>&1; then
  fail "source push failure is ignored"
fi
if grep -Eq '^(tag|buildx) ' "$DOCKER_LOG" || [[ -e "$tmp/failed-push/build.env" ]]; then
  fail "a failed source push still promotes or exports an image"
fi

if ((failures > 0)); then exit 1; fi
echo "release build tests passed"
