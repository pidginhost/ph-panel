#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

mkdir -p "$tmp/bin"
cat >"$tmp/bin/curl" <<'SH'
#!/usr/bin/env bash
printf 'curl %s\n' "$*" >>"$FAKE_CURL_LOG"
url="${*: -1}"
case "$url" in
  *phpanel_waf_probe=hello*) printf '%s' "${FAKE_WAF_QUERY_CODE:-200}" ;;
  *phpanel_waf_probe=*) printf '%s' "${FAKE_WAF_ATTACK_CODE:-403}" ;;
  *) printf '%s' "${FAKE_WAF_BENIGN_CODE:-200}" ;;
esac
SH
chmod +x "$tmp/bin/curl"

run_smoke() {
  env PATH="$tmp/bin:$PATH" FAKE_CURL_LOG="$tmp/curl.log" \
    PHPANEL_WAF_URL="https://192.0.2.10/" \
    PHPANEL_WAF_HOST_HEADER="waf.example.com" \
    "$@" "$ROOT_DIR/scripts/smoke-test-waf.sh"
}

: >"$tmp/curl.log"
run_smoke >"$tmp/pass.out"
grep -q "waf: benign request returned 200" "$tmp/pass.out"
grep -q "waf: attack request returned 403" "$tmp/pass.out"
grep -q "WAF smoke passed" "$tmp/pass.out"
grep -q 'waf: benign query returned 200' "$tmp/pass.out"
grep -q -- '--connect-timeout 10 --max-time 30' "$tmp/curl.log"
grep -q 'https://192.0.2.10/?phpanel_waf_probe=hello$' "$tmp/curl.log"
grep -q -- "-H Host: waf.example.com https://192.0.2.10/$" "$tmp/curl.log"
grep -q "https://192.0.2.10/?phpanel_waf_probe=%3Cscript%3E" "$tmp/curl.log"
if grep -q -- " -k " "$tmp/curl.log"; then
  echo "waf smoke must verify TLS unless asked not to" >&2
  exit 1
fi

if run_smoke FAKE_WAF_ATTACK_CODE=200 >"$tmp/open.out" 2>"$tmp/open.err"; then
  echo "expected an unblocked attack to fail the WAF smoke" >&2
  exit 1
fi
grep -q "attack request must return 403, got 200" "$tmp/open.err"

if run_smoke FAKE_WAF_BENIGN_CODE=403 >"$tmp/denied.out" 2>"$tmp/denied.err"; then
  echo "expected a vhost that denies everything to fail the WAF smoke" >&2
  exit 1
fi
grep -q "benign request must return 2xx, got 403" "$tmp/denied.err"

: >"$tmp/curl.log"
run_smoke PHPANEL_WAF_INSECURE_TLS=true >/dev/null
grep -q -- " -k " "$tmp/curl.log"

if env PHPANEL_WAF_URL= "$ROOT_DIR/scripts/smoke-test-waf.sh" >/dev/null 2>"$tmp/missing.err"; then
  echo "expected a missing WAF URL to fail" >&2
  exit 1
fi
grep -q "PHPANEL_WAF_URL is required" "$tmp/missing.err"

if run_smoke FAKE_WAF_QUERY_CODE=403 >"$tmp/query.out" 2>"$tmp/query.err"; then
  echo 'expected a vhost that blocks all queries to fail the WAF smoke' >&2
  exit 1
fi
grep -q 'benign query must return 2xx, got 403' "$tmp/query.err"

if run_smoke FAKE_WAF_BENIGN_CODE=302 >"$tmp/redirect.out" 2>"$tmp/redirect.err"; then
  echo 'expected a redirect to fail the WAF smoke' >&2
  exit 1
fi
grep -q 'benign request must return 2xx, got 302' "$tmp/redirect.err"

printf 'WAF smoke tests passed\n'
