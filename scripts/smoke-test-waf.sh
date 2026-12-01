#!/usr/bin/env bash
set -euo pipefail

URL="${PHPANEL_WAF_URL:-}"
HOST_HEADER="${PHPANEL_WAF_HOST_HEADER:-}"
INSECURE_TLS="${PHPANEL_WAF_INSECURE_TLS:-false}"

usage() {
  cat <<USAGE
usage: PHPANEL_WAF_URL=https://192.0.2.10 $0

Proves the WAF blocks on a live vhost: plain and benign query requests must
return 2xx, and a script-tag query argument must get 403 from ModSecurity
and the OWASP CRS. The domain needs WAF mode "on" and a page at /.

Required environment:
  PHPANEL_WAF_URL           base URL of a WAF-enabled tenant vhost

Optional:
  PHPANEL_WAF_HOST_HEADER   Host header, when the URL is an address
  PHPANEL_WAF_INSECURE_TLS  true to skip HTTPS certificate checks (default: false)
USAGE
}

die() {
  echo "waf smoke: $*" >&2
  exit 1
}

if [[ "${1:-}" == "-h" || "${1:-}" == "--help" ]]; then
  usage
  exit 0
fi
if [[ -z "$URL" ]]; then
  die "PHPANEL_WAF_URL is required"
fi

args=(-sS --connect-timeout 10 --max-time 30 -o /dev/null -w '%{http_code}')
if [[ -n "$HOST_HEADER" ]]; then
  args+=(-H "Host: $HOST_HEADER")
fi
if [[ "$INSECURE_TLS" == "true" ]]; then
  args+=(-k)
fi
base="${URL%/}"

benign="$(curl "${args[@]}" "$base/")"
printf 'waf: benign request returned %s\n' "$benign"
if [[ "$benign" != 2[0-9][0-9] ]]; then
  die "benign request must return 2xx, got $benign"
fi

# A server that rejects every query has not demonstrated attack detection.
benign_query="$(curl "${args[@]}" "$base/?phpanel_waf_probe=hello")"
printf 'waf: benign query returned %s\n' "$benign_query"
if [[ "$benign_query" != 2[0-9][0-9] ]]; then
  die "benign query must return 2xx, got $benign_query"
fi

# A reflected script tag in a query argument. The CRS XSS rules score it past
# the default inbound anomaly threshold at paranoia level 1.
attack="$(curl "${args[@]}" "$base/?phpanel_waf_probe=%3Cscript%3Ealert(1)%3C%2Fscript%3E")"
printf 'waf: attack request returned %s\n' "$attack"
if [[ "$attack" != "403" ]]; then
  die "attack request must return 403, got $attack"
fi
printf 'WAF smoke passed\n'
