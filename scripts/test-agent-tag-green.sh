#!/usr/bin/env bash
# A release tag builds the agent from the agent tag of the same name. The
# panel tag pipeline must refuse it unless that agent tag's own pipeline
# passed for the same commit.
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
SCRIPT="$ROOT_DIR/scripts/agent-tag-green.sh"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
mkdir -p "$tmp/bin"

# Check auth on each request and serve only the requested fixture page.
cat >"$tmp/bin/curl" <<'SH'
#!/usr/bin/env bash
set -eu
page=1
header=''
previous=''
for arg in "$@"; do
  if [[ "$previous" == -H && "$arg" == @* ]]; then header="${arg#@}"; fi
  case "$arg" in
    *fixture-credential*) exit 95 ;;
    http*) url="$arg" ;;
    page=*) page="${arg#page=}" ;;
  esac
  previous="$arg"
done
grep -Fxq "$EXPECTED_HEADER: fixture-credential" "$header" || exit 95
case "$url" in
  */pipelines/7/jobs)
    [[ "${FAIL_PAGE:-}" != "$page" ]] || exit 22
    cat "$CURL_JOBS.$page" ;;
  */pipelines)
    for param in -G ref=v1.2.1 scope=tags order_by=id sort=desc; do
      [[ " $* " == *" $param "* ]] || exit 96
    done
    [[ " $* " != *' status=success '* ]] || exit 96
    cat "$CURL_FIXTURE" ;;
  *) exit 96 ;;
esac
SH
chmod +x "$tmp/bin/curl"

sha="1111111111111111111111111111111111111111"
other="2222222222222222222222222222222222222222"
jobs_ok='[{"name":"test","status":"success"},{"name":"build","status":"success"}]'
private_token=
expected_header=JOB-TOKEN
check() {
  local want=$1 fixture=$2 jobs=${3:-$jobs_ok}
  printf '%s' "$fixture" >"$tmp/fixture.json"
  printf '%s' "$jobs" >"$tmp/jobs.json.1"
  printf '%s' "${4:-[]}" >"$tmp/jobs.json.2"
  set +e
  AGENT_API_TOKEN="$private_token" EXPECTED_HEADER="$expected_header" \
    PATH="$tmp/bin:$PATH" CURL_FIXTURE="$tmp/fixture.json" CURL_JOBS="$tmp/jobs.json" \
    CI_JOB_TOKEN=fixture-credential "$SCRIPT" https://git.example.test/api/v4 845 v1.2.1 "$sha" >/dev/null 2>"$tmp/err"
  local got=$?
  set -e
  if [[ "$want" == pass && $got -ne 0 ]] || [[ "$want" == fail && $got -eq 0 ]]; then
    echo "agent-tag-green: want $want for $fixture / $jobs, got exit $got: $(cat "$tmp/err")" >&2
    exit 1
  fi
}

ok="{\"id\":7,\"ref\":\"v1.2.1\",\"sha\":\"$sha\",\"status\":\"success\"}"
check pass "[$ok]"
private_token=fixture-credential expected_header=PRIVATE-TOKEN check pass "[$ok]"
check fail '[]'
check fail "[{\"id\":7,\"ref\":\"v1.2.1\",\"sha\":\"$other\",\"status\":\"success\"}]"
check fail "[{\"id\":7,\"ref\":\"v1.2.10\",\"sha\":\"$sha\",\"status\":\"success\"}]"
# The newest pipeline for the commit failed: an older pass does not count.
check fail "[{\"id\":9,\"ref\":\"v1.2.1\",\"sha\":\"$sha\",\"status\":\"failed\"},$ok]"
check fail "[$ok]" '[{"name":"test","status":"success"}]'
check fail "[$ok]" '[{"name":"test","status":"failed"},{"name":"build","status":"success"}]'
check fail "[$ok] invalid trailer"
check fail "[$ok] []"
first_page="$(jq -cn '[{name:"test",status:"success"}] + [range(99) | {name:"other",status:"success"}]')"
check pass "[$ok]" "$first_page" '[{"name":"build","status":"success"}]'
FAIL_PAGE=2 check fail "[$ok]" "$first_page" '[{"name":"build","status":"success"}]'
check fail "[$ok]" "$first_page" 'not json'
check fail 'not json'

bundle="$(awk '/^deploy-bundle:$/{f=1; next} f && /^[^ #]/{exit} f' "$ROOT_DIR/.gitlab-ci.yml")"
grep -Fq "scripts/agent-tag-green.sh \"\$CI_API_V4_URL\" \"\$AGENT_PROJECT_ID\" \"\$CI_COMMIT_TAG\"" <<<"$bundle" ||
  { echo "agent-tag-green: deploy-bundle does not check the agent tag pipeline" >&2; exit 1; }

printf 'agent tag green tests passed\n'
