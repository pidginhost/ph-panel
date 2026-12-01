#!/usr/bin/env bash
# The deploy bundle pins the agent to the newest agent main commit whose
# pipeline passed, rather than a newer commit whose checks are still running.
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
SCRIPT="$ROOT_DIR/scripts/latest-green-agent.sh"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
bin="$tmp/bin"
mkdir -p "$bin"

fail() {
  echo "latest-green-agent: $*" >&2
  exit 1
}

# curl stub: logs argv, copies any -H @file header file, prints the fixture.
cat >"$bin/curl" <<'SH'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$CURL_ARGV_LOG"
prev=""
for arg in "$@"; do
  if [ "$prev" = "-H" ] || [ "$prev" = "--header" ]; then
    case "$arg" in @*) cat "${arg#@}" >>"$CURL_HEADER_LOG" ;; esac
  fi
  prev="$arg"
  case "$arg" in http*) url="$arg" ;; esac
done
page=1; per_page=20
IFS='&' read -ra params <<<"${url#*\?}"
for param in "${params[@]}"; do
  case "$param" in
    page=*) page="${param#*=}" ;;
    per_page=*) per_page="${param#*=}" ;;
  esac
done
# Apply the API's pagination to each fixture, including job lists.
case "$url" in
  */pipelines/*/jobs*)
    id="${url%%/jobs*}"; id="${id##*/}"
    [[ "${CURL_FAIL_JOBS:-}" != "$id:$page" ]] || exit 22
    fixture="$CURL_JOBS_DIR/$id.json" ;;
  *) fixture="$CURL_FIXTURE" ;;
esac
if [[ -f "$fixture" ]]; then
  jq --argjson page "$page" --argjson size "$per_page" \
    '.[(($page - 1) * $size):($page * $size)]' "$fixture"
else
  echo '[]'
fi
SH
chmod +x "$bin/curl"

sha_new="1111111111111111111111111111111111111111"
sha_old="2222222222222222222222222222222222222222"
token="glpat-secret-token-value"

run() {
  : >"$tmp/argv"
  : >"$tmp/headers"
  env -u AGENT_API_TOKEN -u CI_JOB_TOKEN PATH="$bin:$PATH" \
    CURL_ARGV_LOG="$tmp/argv" CURL_HEADER_LOG="$tmp/headers" CURL_FIXTURE="$tmp/fixture" \
    CURL_JOBS_DIR="$tmp/jobs" "$@" bash "$SCRIPT" https://git.example.invalid/api/v4 845
}

# jobs <pipeline id> <job name>... records the successful jobs of a pipeline.
jobs() {
  local id="$1"; shift
  mkdir -p "$tmp/jobs"
  printf '%s\n' "$@" | jq -R '{name: ., status: "success"}' | jq -s . >"$tmp/jobs/$id.json"
}

printf '[{"id":9,"sha":"%s","status":"success"},{"id":8,"sha":"%s","status":"success"}]\n' \
  "$sha_new" "$sha_old" >"$tmp/fixture"
# A docs-only commit gets a green pipeline that ran no Go jobs. The bundle
# must pair the panel with an agent commit whose tests and build passed.
jobs 9 pages
jobs 8 lint test build
got="$(run AGENT_API_TOKEN="$token")" || fail "a tested green pipeline was not found"
[ "$got" = "$sha_old" ] || fail "printed $got, want the newest pipeline that ran test and build"
grep -q 'pipelines/8/jobs' "$tmp/argv" || fail "did not read the pipeline's jobs"
jobs 9 test build
got="$(run AGENT_API_TOKEN="$token")" || fail "a tested green pipeline was not found"
[ "$got" = "$sha_new" ] || fail "printed $got, want the newest tested commit"
jobs 9 test
jobs 8 build
if run AGENT_API_TOKEN="$token" >/dev/null 2>&1; then
  fail "pipelines missing test or build were accepted"
fi
jobs 9 test build
grep -q 'projects/845/pipelines' "$tmp/argv" || fail "did not query the agent project's pipelines"
grep -q 'ref=main' "$tmp/argv" || fail "did not limit the query to main"
grep -q 'status=success' "$tmp/argv" || fail "did not limit the query to green pipelines"
if grep -qF "$token" "$tmp/argv"; then
  fail "the token appears on the curl command line"
fi
grep -qxF "PRIVATE-TOKEN: $token" "$tmp/headers" || fail "the API token is not sent as a header"

got="$(run CI_JOB_TOKEN="$token")" || fail "the CI job token was not used"
grep -qxF "JOB-TOKEN: $token" "$tmp/headers" || fail "the CI job token is not sent as a JOB-TOKEN header"

if env -u AGENT_API_TOKEN -u CI_JOB_TOKEN PATH="$bin:$PATH" CURL_ARGV_LOG="$tmp/argv" \
  CURL_HEADER_LOG="$tmp/headers" CURL_FIXTURE="$tmp/fixture" \
  bash "$SCRIPT" https://git.example.invalid/api/v4 845 >/dev/null 2>&1; then
  fail "ran without any token"
fi

echo '[]' >"$tmp/fixture"
if run AGENT_API_TOKEN="$token" >/dev/null 2>&1; then
  fail "an empty pipeline list did not fail"
fi

printf '[{"id":9,"sha":"%s","status":"success"}]\n' "not-a-sha; rm -rf /" >"$tmp/fixture"
if run AGENT_API_TOKEN="$token" >/dev/null 2>&1; then
  fail "a malformed commit id was accepted"
fi

# Documentation-only pipelines must not hide the last tested build just
# because it has moved beyond the first page of successful pipelines.
jq -n --arg new "$sha_new" --arg old "$sha_old" \
  '[range(30;10;-1) | {id: ., sha: $new, status: "success"}] +
   [{id: 8, sha: $old, status: "success"}]' >"$tmp/fixture"
jobs 8 test build
got="$(run AGENT_API_TOKEN="$token")" || fail "a tested pipeline beyond the first page was not found"
[ "$got" = "$sha_old" ] || fail "selected the wrong pipeline after pagination"
grep -q 'pipelines?.*&page=2' "$tmp/argv" || fail "did not fetch the next pipeline page"
jobs 8 pages
if run AGENT_API_TOKEN="$token" >/dev/null 2>&1; then
  fail "pipeline pagination accepted an untested commit"
fi

# Required jobs can span pages too. They must belong to the same pipeline.
printf '[{"id":9,"sha":"%s"},{"id":8,"sha":"%s"}]\n' "$sha_new" "$sha_old" >"$tmp/fixture"
jq -n '[{name: "build", status: "success"}] +
  [range(99) | {name: "other", status: "success"}] +
  [{name: "test", status: "success"}]' >"$tmp/jobs/9.json"
jobs 8 test build
got="$(run AGENT_API_TOKEN="$token")" || fail "required jobs on separate pages were not found"
[ "$got" = "$sha_new" ] || fail "job pagination skipped the newest tested commit"
if run AGENT_API_TOKEN="$token" CURL_FAIL_JOBS=9:2 >/dev/null 2>&1; then
  fail "a failed jobs page silently selected an older commit"
fi
jobs 9 test
jobs 8 build
if run AGENT_API_TOKEN="$token" >/dev/null 2>&1; then
  fail "jobs from different pipelines were combined"
fi

echo "latest green agent ok"
