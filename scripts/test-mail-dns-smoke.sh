#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

log_file="$tmp/commands.log"
: >"$log_file"

cat >"$tmp/fake-dig" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
printf 'dig %s\n' "$*" >>"$PHPANEL_TEST_MAIL_DNS_LOG"
query="${*: -2}"
case "$query" in
  "MX example.test")
    printf '10 mail.example.test.\n'
    ;;
  "TXT example.test")
    printf '"v=spf1 mx a:mail.example.test ~all"\n'
    ;;
  "TXT _dmarc.example.test")
    printf '"v=DMARC1; p=none"\n'
    ;;
  "TXT phpanel._domainkey.example.test")
    printf '"v=DKIM1; k=rsa; p=abc"\n'
    ;;
esac
SH

chmod +x "$tmp/fake-dig"

PHPANEL_MAIL_DNS_DIG="$tmp/fake-dig" \
PHPANEL_TEST_MAIL_DNS_LOG="$log_file" \
PHPANEL_MAIL_DNS_DOMAIN="example.test" \
  "$ROOT_DIR/scripts/smoke-test-mail-dns.sh" >"$tmp/out"

grep -q "mail-dns: MX present" "$tmp/out"
grep -q "mail-dns: SPF present" "$tmp/out"
grep -q "mail-dns: DMARC present" "$tmp/out"
grep -q "mail-dns: DKIM present" "$tmp/out"
grep -q "dig +short MX example.test" "$log_file"
grep -q "dig +short TXT phpanel._domainkey.example.test" "$log_file"

printf 'mail DNS smoke tests passed\n'
