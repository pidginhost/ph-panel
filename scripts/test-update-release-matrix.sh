#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

make_evidence() {
  local dir="$1"
  local distro="$2"
  local status="${3:-pass}"
  local log_prefix="${4:-}"
  mkdir -p "$dir"
  printf "distro=%s\n" "$distro" >"$dir/metadata.env"
  printf "timestamp\tname\tstatus\texit_code\tlog_file\tlabel\tdetail\n" >"$dir/summary.tsv"
  local check
  for check in \
    bare-install \
    bootstrap-mtls \
    tenant-lifecycle \
    control-plane-events \
    domain-dns-ssl \
    dns-record-lifecycle \
    dns-zone-lifecycle \
    custom-ssl \
    database-app \
    file-app \
    web-runtime \
    runtime-catalog \
    runtime-switch \
    node-ops \
    reconciler-drift \
    bootstrap-validation \
    migration \
    mail-local \
    mail-external \
    mail-dns \
    mailbox-usage \
    webmail \
    cron \
    nsjail \
    backup-s3 \
    backup-db \
    io-throttle \
    cgroup-live \
    nginx-serving \
    waf \
    disk-quota \
    postgres-provisioner \
    cpanel-docroot \
    cpanel-db-import \
    cluster-import-account \
    cluster-import \
    runtime-update-readiness \
    update-rollback; do
    row_status="pass"
    if [[ "$check" == "backup-s3" ]]; then
      row_status="$status"
    fi
    printf "2026-05-11T00:00:00Z\t%s\t%s\t0\t%s%s.log\t%s\t\n" \
      "$check" "$row_status" "$log_prefix" "$check" "$check" >>"$dir/summary.tsv"
    printf "status: %s\n" "$row_status" >"$dir/$check.log"
  done
}

doc="$tmp/release-process.md"
cat >"$doc" <<'MD'
# Release Process

| Distro | Bare install | Bootstrap + mTLS | Bootstrap validation | Tenant lifecycle | Migration | Mail smoke | Cron smoke | nsjail smoke | Backup/restore | Runtime/update |
|---|---|---|---|---|---|---|---|---|---|---|
| Ubuntu 26.04 | pending | pending | pending | pending | pending | pending | pending | pending | pending | pending |
| Debian 13 | pending | pending | pending | pending | pending | pending | pending | pending | pending | pending |
| Ubuntu 24.04 | pending | pending | pending | pending | pending | pending | pending | pending | pending | pending |
MD

make_evidence "$tmp/ubuntu" "Ubuntu 26.04"
out="$tmp/out.md"
"$ROOT_DIR/scripts/update-release-matrix.sh" --release-doc "$doc" --output "$out" "$tmp/ubuntu" >/dev/null
grep -q '| Ubuntu 26.04 | \[pass\](' "$out"
cells="$(grep '^| Ubuntu 26.04 |' "$out" | grep -o '\[pass\]' | wc -l)"
if [[ "$((cells))" -ne 10 ]]; then
  echo "expected one evidence cell per matrix column, got $cells" >&2
  exit 1
fi
grep -q '| Debian 13 | pending | pending | pending | pending | pending | pending | pending | pending | pending | pending |' "$out"

make_evidence "$tmp/ubuntu-remote-paths" "Ubuntu 26.04" "pass" "dist/release-evidence/20260511T000000Z-Ubuntu_26.04/"
out_remote="$tmp/out-remote.md"
"$ROOT_DIR/scripts/update-release-matrix.sh" --release-doc "$doc" --output "$out_remote" "$tmp/ubuntu-remote-paths" >/dev/null
grep -q '| Ubuntu 26.04 | \[pass\](' "$out_remote"

make_evidence "$tmp/debian-fail" "Debian 13" "fail"
if "$ROOT_DIR/scripts/update-release-matrix.sh" --release-doc "$doc" --output "$tmp/bad.md" "$tmp/debian-fail" >"$tmp/fail.out" 2>"$tmp/fail.err"; then
  echo "expected incomplete evidence to fail" >&2
  exit 1
fi
grep -q 'backup-s3=fail' "$tmp/fail.err"

make_evidence "$tmp/debian-duplicate" "Debian 13"
printf "2026-05-11T00:00:00Z\tbackup-s3\tfail\t1\tbackup-s3-duplicate.log\tbackup-s3\tduplicate row\n" >>"$tmp/debian-duplicate/summary.tsv"
if "$ROOT_DIR/scripts/update-release-matrix.sh" --release-doc "$doc" --output "$tmp/duplicate.md" "$tmp/debian-duplicate" >"$tmp/duplicate.out" 2>"$tmp/duplicate.err"; then
  echo "expected duplicate summary rows to fail" >&2
  exit 1
fi
grep -q 'backup-s3=duplicate' "$tmp/duplicate.err"

make_evidence "$tmp/debian-missing-log" "Debian 13"
rm "$tmp/debian-missing-log/backup-s3.log"
if "$ROOT_DIR/scripts/update-release-matrix.sh" --release-doc "$doc" --output "$tmp/missing-log.md" "$tmp/debian-missing-log" >"$tmp/missing-log.out" 2>"$tmp/missing-log.err"; then
  echo "expected missing evidence log to fail" >&2
  exit 1
fi
grep -q 'backup-s3=missing-log' "$tmp/missing-log.err"

make_evidence "$tmp/debian-failed-log" "Debian 13"
printf "status: fail\n" >"$tmp/debian-failed-log/backup-s3.log"
if "$ROOT_DIR/scripts/update-release-matrix.sh" --release-doc "$doc" --output "$tmp/failed-log.md" "$tmp/debian-failed-log" >"$tmp/failed-log.out" 2>"$tmp/failed-log.err"; then
  echo "expected failed evidence log to fail" >&2
  exit 1
fi
grep -q 'backup-s3=log-not-pass' "$tmp/failed-log.err"

make_evidence "$tmp/debian-bad-header" "Debian 13"
tail -n +2 "$tmp/debian-bad-header/summary.tsv" >"$tmp/debian-bad-header/rows.tsv"
{
  printf "name\tstatus\tlog_file\n"
  cat "$tmp/debian-bad-header/rows.tsv"
} >"$tmp/debian-bad-header/summary.tsv"
if "$ROOT_DIR/scripts/update-release-matrix.sh" --release-doc "$doc" --output "$tmp/bad-header.md" "$tmp/debian-bad-header" >"$tmp/bad-header.out" 2>"$tmp/bad-header.err"; then
  echo "expected malformed summary header to fail" >&2
  exit 1
fi
grep -q 'invalid summary.tsv header' "$tmp/bad-header.err"

make_evidence "$tmp/unsupported" "Fedora 42"
if "$ROOT_DIR/scripts/update-release-matrix.sh" --release-doc "$doc" --output "$tmp/unsupported.md" "$tmp/unsupported" >"$tmp/unsupported.out" 2>"$tmp/unsupported.err"; then
  echo "expected unsupported distro to fail" >&2
  exit 1
fi
grep -q 'release matrix has no row for distro: Fedora 42' "$tmp/unsupported.err"

make_evidence "$tmp/ubuntu-again" "Ubuntu 26.04"
if "$ROOT_DIR/scripts/update-release-matrix.sh" --release-doc "$doc" --output "$tmp/duplicate-distro.md" "$tmp/ubuntu" "$tmp/ubuntu-again" >"$tmp/duplicate-distro.out" 2>"$tmp/duplicate-distro.err"; then
  echo "expected duplicate distro evidence to fail" >&2
  exit 1
fi
grep -q 'duplicate evidence for distro: Ubuntu 26.04' "$tmp/duplicate-distro.err"

make_evidence "$tmp/debian-no-waf" "Debian 13"
grep -v $'\twaf\t' "$tmp/debian-no-waf/summary.tsv" >"$tmp/debian-no-waf/rows.tsv"
mv "$tmp/debian-no-waf/rows.tsv" "$tmp/debian-no-waf/summary.tsv"
if "$ROOT_DIR/scripts/update-release-matrix.sh" --release-doc "$doc" --output "$tmp/no-waf.md" "$tmp/debian-no-waf" >"$tmp/no-waf.out" 2>"$tmp/no-waf.err"; then
  echo "expected evidence without the WAF row to fail" >&2
  exit 1
fi
grep -q 'waf=missing' "$tmp/no-waf.err"

wide_doc="$tmp/wide-release-process.md"
cat >"$wide_doc" <<'MD'
| Distro | A | B | C | D | E | F | G | H | I | J | K | L |
|---|---|---|---|---|---|---|---|---|---|---|---|---|
| Ubuntu 26.04 | pending | pending | pending | pending | pending | pending | pending | pending | pending | pending | pending | pending |
MD
"$ROOT_DIR/scripts/update-release-matrix.sh" --release-doc "$wide_doc" --output "$tmp/wide.md" "$tmp/ubuntu" >/dev/null
cells="$(grep '^| Ubuntu 26.04 |' "$tmp/wide.md" | grep -o '\[pass\]' | wc -l)"
if [[ "$((cells))" -ne 12 ]]; then
  echo "expected the row to fill all 12 matrix columns, got $cells" >&2
  exit 1
fi

headless_doc="$tmp/headless-release-process.md"
grep -v '^| Distro |' "$doc" >"$headless_doc"
if "$ROOT_DIR/scripts/update-release-matrix.sh" --release-doc "$headless_doc" --output "$tmp/headless.md" "$tmp/ubuntu" >"$tmp/headless.out" 2>"$tmp/headless.err"; then
  echo "expected a matrix without a header row to fail" >&2
  exit 1
fi
grep -q 'release matrix has no | Distro | header row' "$tmp/headless.err"

printf 'release matrix updater tests passed\n'
