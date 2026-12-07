#!/usr/bin/env bash
set -euo pipefail

DOMAIN="${PHPANEL_MAIL_DNS_DOMAIN:-${1:-}}"
SELECTOR="${PHPANEL_MAIL_DNS_SELECTOR:-phpanel}"
DIG="${PHPANEL_MAIL_DNS_DIG:-dig}"
RESOLVER="${PHPANEL_MAIL_DNS_RESOLVER:-}"

usage() {
  cat <<USAGE
usage: PHPANEL_MAIL_DNS_DOMAIN=example.com $0

Verifies the public mail DNS records PH Panel expects for local mail routing.

Required environment:
  PHPANEL_MAIL_DNS_DOMAIN      domain to query

Optional:
  PHPANEL_MAIL_DNS_SELECTOR    DKIM selector (default: phpanel)
  PHPANEL_MAIL_DNS_RESOLVER    resolver passed to dig as @resolver
  PHPANEL_MAIL_DNS_DIG         default: dig
USAGE
}

die() {
  echo "mail-dns smoke: $*" >&2
  exit 1
}

dig_short() {
  if [[ -n "$RESOLVER" ]]; then
    "$DIG" +short "@$RESOLVER" "$@"
  else
    "$DIG" +short "$@"
  fi
}

txt_flatten() {
  tr -d '"'
}

if [[ "${1:-}" == "-h" || "${1:-}" == "--help" ]]; then
  usage
  exit 0
fi
if [[ -z "$DOMAIN" ]]; then
  die "PHPANEL_MAIL_DNS_DOMAIN is required"
fi

mx="$(dig_short MX "$DOMAIN" | txt_flatten)"
if [[ -z "$mx" ]]; then
  die "MX record missing for $DOMAIN"
fi
printf 'mail-dns: MX present\n'

spf="$(dig_short TXT "$DOMAIN" | txt_flatten)"
if ! grep -qi 'v=spf1' <<<"$spf"; then
  printf '%s\n' "$spf" >&2
  die "SPF TXT missing for $DOMAIN"
fi
printf 'mail-dns: SPF present\n'

dmarc="$(dig_short TXT "_dmarc.$DOMAIN" | txt_flatten)"
if ! grep -qi 'v=DMARC1' <<<"$dmarc"; then
  printf '%s\n' "$dmarc" >&2
  die "DMARC TXT missing for _dmarc.$DOMAIN"
fi
printf 'mail-dns: DMARC present\n'

dkim_name="$SELECTOR._domainkey.$DOMAIN"
dkim="$(dig_short TXT "$dkim_name" | txt_flatten)"
if ! grep -qi 'v=DKIM1' <<<"$dkim"; then
  printf '%s\n' "$dkim" >&2
  die "DKIM TXT missing for $dkim_name"
fi
printf 'mail-dns: DKIM present\n'
printf 'mail DNS smoke passed\n'
