#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

tenant_home="$tmp/home/phsmoke"
mkdir -p "$tmp/bin" "$tenant_home"
cat >"$tmp/bin/getent" <<SH
#!/usr/bin/env bash
if [[ "\$1" == passwd && "\$2" == phsmoke ]]; then
  printf 'phsmoke:x:1001:1001::%s:/usr/sbin/nologin\n' "$tenant_home"
  exit 0
fi
exit 2
SH
cat >"$tmp/bin/findmnt" <<'SH'
#!/usr/bin/env bash
printf '%s\n' "$FAKE_FSTYPE"
SH
# sudo -u USER CMD: record the user, run CMD.
cat >"$tmp/bin/sudo" <<'SH'
#!/usr/bin/env bash
if [[ "$1" == -u ]]; then
  printf 'sudo -u %s %s\n' "$2" "${*:3}" >>"$FAKE_SUDO_LOG"
  shift 2
fi
exec "$@"
SH
cat >"$tmp/bin/dd" <<'SH'
#!/usr/bin/env bash
if [[ "${FAKE_REQUIRE_C_LOCALE:-0}" == 1 && "${LC_ALL:-}" != C ]]; then
  echo 'localized quota diagnostic' >&2
  exit 1
fi
of=""
for arg in "$@"; do
  case "$arg" in
    of=*) of="${arg#of=}" ;;
  esac
done
printf 'probe' >"$of"
case "${FAKE_DD_RESULT:-quota}" in
  quota)
    printf "dd: error writing '%s': Disk quota exceeded\n" "$of" >&2
    exit 1
    ;;
  other)
    printf "dd: error writing '%s': Input/output error\n" "$of" >&2
    exit 1
    ;;
esac
exit 0
SH
cat >"$tmp/bin/rm" <<'SH'
#!/usr/bin/env bash
if [[ "${FAKE_CLEANUP_FAIL:-0}" == 1 ]]; then
  echo 'cleanup refused' >&2
  exit 1
fi
exec /bin/rm "$@"
SH
chmod +x "$tmp/bin/getent" "$tmp/bin/findmnt" "$tmp/bin/sudo" "$tmp/bin/dd" "$tmp/bin/rm"

run_smoke() {
  : >"$tmp/sudo.log"
  env PATH="$tmp/bin:$PATH" FAKE_SUDO_LOG="$tmp/sudo.log" \
    PHPANEL_QUOTA_ACCOUNT=phsmoke "$@" "$ROOT_DIR/scripts/smoke-test-disk-quota.sh"
}

run_smoke FAKE_FSTYPE=zfs >"$tmp/zfs.out"
grep -qx "quota_backend: zfs" "$tmp/zfs.out"
grep -q "Disk quota exceeded" "$tmp/zfs.out"
grep -q "disk quota smoke passed" "$tmp/zfs.out"
grep -q "sudo -u phsmoke .*dd " "$tmp/sudo.log"
test -z "$(find "$tenant_home" -name '.phpanel-quota-probe*' -print)"

run_smoke FAKE_FSTYPE=ext4 >"$tmp/ext4.out"
grep -qx "quota_backend: vfsquota" "$tmp/ext4.out"

if run_smoke FAKE_FSTYPE=ext4 FAKE_DD_RESULT=ok >"$tmp/open.out" 2>"$tmp/open.err"; then
  echo "expected a write that never hits the quota to fail" >&2
  exit 1
fi
grep -q "without hitting the quota" "$tmp/open.err"
test -z "$(find "$tenant_home" -name '.phpanel-quota-probe*' -print)"

if run_smoke FAKE_FSTYPE=xfs FAKE_DD_RESULT=other >"$tmp/io.out" 2>"$tmp/io.err"; then
  echo "expected a non-quota write error to fail" >&2
  exit 1
fi
grep -q "dd failed without a quota error" "$tmp/io.err"

if PHPANEL_QUOTA_ACCOUNT=nobody-here env PATH="$tmp/bin:$PATH" FAKE_SUDO_LOG="$tmp/sudo.log" FAKE_FSTYPE=ext4 \
  "$ROOT_DIR/scripts/smoke-test-disk-quota.sh" >/dev/null 2>"$tmp/nohome.err"; then
  echo "expected an unknown account to fail" >&2
  exit 1
fi
grep -q "no home directory for nobody-here" "$tmp/nohome.err"

# Neither existing tenant data nor a symlink target may be touched.
printf 'tenant data\n' >"$tenant_home/.phpanel-quota-probe"
cp "$tenant_home/.phpanel-quota-probe" "$tmp/expected"
run_smoke FAKE_FSTYPE=ext4 >"$tmp/existing.out"
cmp "$tmp/expected" "$tenant_home/.phpanel-quota-probe"
rm "$tenant_home/.phpanel-quota-probe"
cp "$tmp/expected" "$tenant_home/important"
ln -s "$tenant_home/important" "$tenant_home/.phpanel-quota-probe"
run_smoke FAKE_FSTYPE=zfs >"$tmp/symlink.out"
cmp "$tmp/expected" "$tenant_home/important"
test -L "$tenant_home/.phpanel-quota-probe"
rm "$tenant_home/.phpanel-quota-probe"
test -z "$(find "$tenant_home" -name '.phpanel-quota-probe*' -print)"

for fstype in tmpfs btrfs nfs ''; do
  if run_smoke FAKE_FSTYPE="$fstype" >"$tmp/unsupported.out" 2>"$tmp/unsupported.err"; then
    echo "expected unsupported filesystem '$fstype' to fail" >&2
    exit 1
  fi
  grep -q 'unsupported filesystem' "$tmp/unsupported.err"
  test ! -s "$tmp/sudo.log"
done

run_smoke FAKE_FSTYPE=ext4 FAKE_REQUIRE_C_LOCALE=1 LC_ALL=POSIX >"$tmp/locale.out"
grep -q 'disk quota smoke passed' "$tmp/locale.out"

if run_smoke FAKE_FSTYPE=zfs FAKE_CLEANUP_FAIL=1 >"$tmp/cleanup.out" 2>"$tmp/cleanup.err"; then
  echo 'expected probe cleanup failure to fail the smoke' >&2
  exit 1
fi
if grep -q 'disk quota smoke passed\|quota_backend:' "$tmp/cleanup.out"; then
  echo 'cleanup failure must not produce successful quota evidence' >&2
  exit 1
fi

printf 'disk quota smoke tests passed\n'
