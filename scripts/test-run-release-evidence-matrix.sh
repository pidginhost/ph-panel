#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

make_remote_repo() {
  local dir="$1"
  local os_id="$2"
  local os_version="$3"
  local os_pretty="$4"
  mkdir -p "$dir/scripts"
  printf "export PHPANEL_REQUIRED_INPUTS_COMPLETE=1\n" >"$dir/release-evidence.env"
  cat >"$dir/os-release" <<OS
ID=$os_id
VERSION_ID=$os_version
PRETTY_NAME="$os_pretty"
OS
  cat >"$dir/scripts/collect-release-evidence.sh" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
distro=""
output=""
require_complete_inputs=0
while [[ $# -gt 0 ]]; do
  case "$1" in
    --distro)
      distro="$2"
      shift 2
      ;;
    --output)
      output="$2"
      shift 2
      ;;
    --require-complete-inputs)
      require_complete_inputs=1
      shift
      ;;
    *)
      shift
      ;;
  esac
done
if [[ "$require_complete_inputs" -eq 1 ]]; then
  if [[ "${PHPANEL_REQUIRED_INPUTS_COMPLETE:-}" != "1" ]]; then
    echo "bootstrap-mtls: missing env: PHPANEL_BOOTSTRAP_NODE_TOKENS"
    exit 1
  fi
  echo "release evidence required inputs complete"
  exit 0
fi
mkdir -p "$output"
printf "distro=%s\n" "$distro" >"$output/metadata.env"
printf "timestamp\tname\tstatus\texit_code\tlog_file\tlabel\tdetail\n" >"$output/summary.tsv"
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
  status="pass"
  if [[ "$check" == "${FAKE_FAIL_CHECK:-}" ]]; then
    status="fail"
  fi
  printf "2026-05-11T00:00:00Z\t%s\t%s\t0\t%s.log\t%s\t\n" "$check" "$status" "$check" "$check" >>"$output/summary.tsv"
  printf "status: %s\n" "$status" >"$output/$check.log"
  if [[ "$check" == "disk-quota" ]]; then
    printf "quota_backend: %s\n" "${FAKE_QUOTA_BACKEND:-vfsquota}" >>"$output/$check.log"
  fi
done
if [[ -n "${FAKE_FAIL_CHECK:-}" ]]; then
  exit 1
fi
SH
  chmod +x "$dir/scripts/collect-release-evidence.sh"
}

cat >"$tmp/fake-ssh" <<SH
#!/usr/bin/env bash
set -euo pipefail
target="\${1:-}"
shift
cmd="\$1"
case "\$target" in
  ubuntu-host)
    export PHPANEL_RELEASE_MATRIX_OS_RELEASE="$tmp/ubuntu/os-release"
    ;;
  debian-host)
    export PHPANEL_RELEASE_MATRIX_OS_RELEASE="$tmp/debian/os-release"
    ;;
  noble-host)
    export PHPANEL_RELEASE_MATRIX_OS_RELEASE="$tmp/noble/os-release"
    ;;
  fedora-host)
    export PHPANEL_RELEASE_MATRIX_OS_RELEASE="$tmp/fedora/os-release"
    ;;
  wrong-ubuntu-host)
    export PHPANEL_RELEASE_MATRIX_OS_RELEASE="$tmp/wrong-ubuntu/os-release"
    ;;
  incomplete-ubuntu-host)
    export PHPANEL_RELEASE_MATRIX_OS_RELEASE="$tmp/incomplete-ubuntu/os-release"
    ;;
  failing-debian-host)
    export PHPANEL_RELEASE_MATRIX_OS_RELEASE="$tmp/failing-debian/os-release"
    ;;
  noble-vfs-host)
    export PHPANEL_RELEASE_MATRIX_OS_RELEASE="$tmp/noble-vfs/os-release"
    ;;
  wrong-noble-host)
    export PHPANEL_RELEASE_MATRIX_OS_RELEASE="$tmp/wrong-noble/os-release"
    ;;
esac
bash -lc "\$cmd"
SH
chmod +x "$tmp/fake-ssh"

doc="$tmp/release-process.md"
cat >"$doc" <<'MD'
# Release Process

| Distro | Bare install | Bootstrap + mTLS | Bootstrap validation | Tenant lifecycle | Migration | Mail smoke | Cron smoke | nsjail smoke | Backup/restore | Runtime/update |
|---|---|---|---|---|---|---|---|---|---|---|
| Ubuntu 26.04 | pending | pending | pending | pending | pending | pending | pending | pending | pending | pending |
| Debian 13 | pending | pending | pending | pending | pending | pending | pending | pending | pending | pending |
| Ubuntu 24.04 | pending | pending | pending | pending | pending | pending | pending | pending | pending | pending |
MD
cp "$doc" "$tmp/pending-release-process.md"

make_remote_repo "$tmp/ubuntu" "ubuntu" "26.04" "Ubuntu 26.04 LTS"
make_remote_repo "$tmp/debian" "debian" "13" "Debian GNU/Linux 13 (trixie)"
make_remote_repo "$tmp/noble" "ubuntu" "24.04" "Ubuntu 24.04.3 LTS"
# One matrix host keeps tenant homes on ZFS; the others use VFS quota.
printf "export FAKE_QUOTA_BACKEND=zfs\n" >>"$tmp/noble/release-evidence.env"

PHPANEL_RELEASE_MATRIX_SSH="$tmp/fake-ssh" \
  "$ROOT_DIR/scripts/run-release-evidence-matrix.sh" \
    --release-doc "$doc" \
    --output "$tmp/evidence" \
    --host "Ubuntu 26.04|ubuntu-host|$tmp/ubuntu|$tmp/ubuntu/release-evidence.env" \
    --host "Debian 13|debian-host|$tmp/debian|$tmp/debian/release-evidence.env" \
    --host "Ubuntu 24.04|noble-host|$tmp/noble|$tmp/noble/release-evidence.env" >"$tmp/out" 2>"$tmp/err"

grep -q "release evidence matrix collected into $tmp/evidence" "$tmp/out"
grep -q "| Ubuntu 26.04 | \\[pass\\](" "$doc"
grep -q "| Debian 13 | \\[pass\\](" "$doc"
grep -q "| Ubuntu 24.04 | \\[pass\\](" "$doc"
test -f "$tmp/evidence/Ubuntu_26.04/summary.tsv"
test -f "$tmp/evidence/Debian_13/summary.tsv"
test -f "$tmp/evidence/Ubuntu_24.04/summary.tsv"

hosts_file="$tmp/hosts.txt"
cat >"$hosts_file" <<HOSTS
# PH Panel release validation hosts
Ubuntu 26.04|ubuntu-host|$tmp/ubuntu|$tmp/ubuntu/release-evidence.env

Debian 13|debian-host|$tmp/debian|$tmp/debian/release-evidence.env
Ubuntu 24.04|noble-host|$tmp/noble|$tmp/noble/release-evidence.env
HOSTS
PHPANEL_RELEASE_MATRIX_SSH="$tmp/fake-ssh" \
  "$ROOT_DIR/scripts/run-release-evidence-matrix.sh" \
    --release-doc "$doc" \
    --output "$tmp/evidence-from-file" \
    --skip-update \
    --hosts-file "$hosts_file" >"$tmp/file.out" 2>"$tmp/file.err"
grep -q "matrix preview written to $tmp/evidence-from-file/release-process.updated.md" "$tmp/file.out"
test -f "$tmp/evidence-from-file/Ubuntu_26.04/summary.tsv"
test -f "$tmp/evidence-from-file/Debian_13/summary.tsv"
test -f "$tmp/evidence-from-file/Ubuntu_24.04/summary.tsv"

if PHPANEL_RELEASE_MATRIX_SSH="$tmp/fake-ssh" \
  "$ROOT_DIR/scripts/run-release-evidence-matrix.sh" \
    --release-doc "$doc" \
    --output "$tmp/missing" \
    --host "Ubuntu 26.04|ubuntu-host|$tmp/ubuntu|$tmp/ubuntu/release-evidence.env" \
    --host "Debian 13|debian-host|$tmp/debian|$tmp/debian/release-evidence.env" >"$tmp/missing.out" 2>"$tmp/missing.err"; then
  echo "expected missing distro matrix run to fail" >&2
  exit 1
fi
grep -q "expected exactly one --host for Ubuntu 24.04, found 0" "$tmp/missing.err"

make_remote_repo "$tmp/fedora" "fedora" "42" "Fedora Linux 42"
if PHPANEL_RELEASE_MATRIX_SSH="$tmp/fake-ssh" \
  "$ROOT_DIR/scripts/run-release-evidence-matrix.sh" \
    --release-doc "$doc" \
    --output "$tmp/unsupported" \
    --host "Ubuntu 26.04|ubuntu-host|$tmp/ubuntu|$tmp/ubuntu/release-evidence.env" \
    --host "Debian 13|debian-host|$tmp/debian|$tmp/debian/release-evidence.env" \
    --host "Ubuntu 24.04|noble-host|$tmp/noble|$tmp/noble/release-evidence.env" \
    --host "Fedora 42|fedora-host|$tmp/fedora|$tmp/fedora/release-evidence.env" >"$tmp/unsupported.out" 2>"$tmp/unsupported.err"; then
  echo "expected unsupported distro matrix run to fail" >&2
  exit 1
fi
grep -q "unsupported --host distro: Fedora 42" "$tmp/unsupported.err"
if grep -q "fedora-host" "$tmp/unsupported.err"; then
  echo "unsupported distro should fail before SSH collection" >&2
  exit 1
fi

# 1.0 ships the Debian family only; AlmaLinux 10 waits on the RHEL gaps.
if PHPANEL_RELEASE_MATRIX_SSH="$tmp/fake-ssh" \
  "$ROOT_DIR/scripts/run-release-evidence-matrix.sh" \
    --release-doc "$doc" \
    --output "$tmp/rhel" \
    --host "Ubuntu 26.04|ubuntu-host|$tmp/ubuntu|$tmp/ubuntu/release-evidence.env" \
    --host "Debian 13|debian-host|$tmp/debian|$tmp/debian/release-evidence.env" \
    --host "Ubuntu 24.04|noble-host|$tmp/noble|$tmp/noble/release-evidence.env" \
    --host "AlmaLinux 10|alma-host|$tmp/noble|$tmp/noble/release-evidence.env" >"$tmp/rhel.out" 2>"$tmp/rhel.err"; then
  echo "expected AlmaLinux 10 to be outside the 1.0 matrix" >&2
  exit 1
fi
grep -q "unsupported --host distro: AlmaLinux 10" "$tmp/rhel.err"

make_remote_repo "$tmp/wrong-ubuntu" "debian" "13" "Debian GNU/Linux 13 (trixie)"
if PHPANEL_RELEASE_MATRIX_SSH="$tmp/fake-ssh" \
  "$ROOT_DIR/scripts/run-release-evidence-matrix.sh" \
    --release-doc "$doc" \
    --output "$tmp/mismatch" \
    --host "Ubuntu 26.04|wrong-ubuntu-host|$tmp/wrong-ubuntu|$tmp/wrong-ubuntu/release-evidence.env" \
    --host "Debian 13|debian-host|$tmp/debian|$tmp/debian/release-evidence.env" \
    --host "Ubuntu 24.04|noble-host|$tmp/noble|$tmp/noble/release-evidence.env" >"$tmp/mismatch.out" 2>"$tmp/mismatch.err"; then
  echo "expected mismatched remote distro to fail" >&2
  exit 1
fi
grep -q "host distro mismatch for Ubuntu 26.04" "$tmp/mismatch.err"
test ! -f "$tmp/mismatch/Ubuntu_26.04/summary.tsv"

make_remote_repo "$tmp/incomplete-ubuntu" "ubuntu" "26.04" "Ubuntu 26.04 LTS"
: >"$tmp/incomplete-ubuntu/release-evidence.env"
if PHPANEL_RELEASE_MATRIX_SSH="$tmp/fake-ssh" \
  "$ROOT_DIR/scripts/run-release-evidence-matrix.sh" \
    --release-doc "$doc" \
    --output "$tmp/incomplete" \
    --host "Ubuntu 26.04|incomplete-ubuntu-host|$tmp/incomplete-ubuntu|$tmp/incomplete-ubuntu/release-evidence.env" \
    --host "Debian 13|debian-host|$tmp/debian|$tmp/debian/release-evidence.env" \
    --host "Ubuntu 24.04|noble-host|$tmp/noble|$tmp/noble/release-evidence.env" >"$tmp/incomplete.out" 2>"$tmp/incomplete.err"; then
  echo "expected incomplete remote evidence inputs to fail" >&2
  exit 1
fi
grep -q "bootstrap-mtls: missing env: PHPANEL_BOOTSTRAP_NODE_TOKENS" "$tmp/incomplete.err"
test ! -f "$tmp/incomplete/Ubuntu_26.04/summary.tsv"

make_remote_repo "$tmp/failing-debian" "debian" "13" "Debian GNU/Linux 13 (trixie)"
printf "export FAKE_FAIL_CHECK=database-app\n" >>"$tmp/failing-debian/release-evidence.env"
partial_doc="$tmp/partial-release-process.md"
cp "$tmp/pending-release-process.md" "$partial_doc"
if PHPANEL_RELEASE_MATRIX_SSH="$tmp/fake-ssh" \
  "$ROOT_DIR/scripts/run-release-evidence-matrix.sh" \
    --release-doc "$partial_doc" \
    --output "$tmp/partial" \
    --host "Debian 13|failing-debian-host|$tmp/failing-debian|$tmp/failing-debian/release-evidence.env" \
    --host "Ubuntu 26.04|incomplete-ubuntu-host|$tmp/incomplete-ubuntu|$tmp/incomplete-ubuntu/release-evidence.env" \
    --host "Ubuntu 24.04|noble-host|$tmp/noble|$tmp/noble/release-evidence.env" >"$tmp/partial.out" 2>"$tmp/partial.err"; then
  echo "expected a failing host to fail the matrix run" >&2
  exit 1
fi
test -f "$tmp/partial/Debian_13/summary.tsv"
grep -q "status: fail" "$tmp/partial/Debian_13/database-app.log"
test -f "$tmp/partial/Ubuntu_24.04/summary.tsv"
grep -q "Debian 13: fail: database-app=fail" "$tmp/partial.err"
grep -q "Ubuntu 26.04: fail: no evidence fetched" "$tmp/partial.err"
grep -q "Ubuntu 24.04: pass" "$tmp/partial.err"
grep -q "2 of 3 hosts failed" "$tmp/partial.err"
cmp -s "$tmp/pending-release-process.md" "$partial_doc"

make_remote_repo "$tmp/noble-vfs" "ubuntu" "24.04" "Ubuntu 24.04.3 LTS"
vfs_doc="$tmp/vfs-release-process.md"
cp "$tmp/pending-release-process.md" "$vfs_doc"
if PHPANEL_RELEASE_MATRIX_SSH="$tmp/fake-ssh" \
  "$ROOT_DIR/scripts/run-release-evidence-matrix.sh" \
    --release-doc "$vfs_doc" \
    --output "$tmp/vfs-only" \
    --host "Ubuntu 26.04|ubuntu-host|$tmp/ubuntu|$tmp/ubuntu/release-evidence.env" \
    --host "Ubuntu 24.04|noble-vfs-host|$tmp/noble-vfs|$tmp/noble-vfs/release-evidence.env" \
    --host "Debian 13|debian-host|$tmp/debian|$tmp/debian/release-evidence.env" >"$tmp/vfs-only.out" 2>"$tmp/vfs-only.err"; then
  echo "expected a matrix without a ZFS quota host to fail" >&2
  exit 1
fi
grep -q "no matrix host proved the zfs disk quota backend" "$tmp/vfs-only.err"
cmp -s "$tmp/pending-release-process.md" "$vfs_doc"

# The Ubuntu version matters, not just the distro ID: a 26.04 host cannot
# stand in for the 24.04 row.
make_remote_repo "$tmp/wrong-noble" "ubuntu" "26.04" "Ubuntu 26.04 LTS"
version_doc="$tmp/version-release-process.md"
cp "$tmp/pending-release-process.md" "$version_doc"
if PHPANEL_RELEASE_MATRIX_SSH="$tmp/fake-ssh" \
  "$ROOT_DIR/scripts/run-release-evidence-matrix.sh" \
    --release-doc "$version_doc" \
    --output "$tmp/wrong-version" \
    --host "Ubuntu 26.04|ubuntu-host|$tmp/ubuntu|$tmp/ubuntu/release-evidence.env" \
    --host "Ubuntu 24.04|wrong-noble-host|$tmp/wrong-noble|$tmp/wrong-noble/release-evidence.env" \
    --host "Debian 13|debian-host|$tmp/debian|$tmp/debian/release-evidence.env" >"$tmp/version.out" 2>"$tmp/version.err"; then
  echo "expected a mismatched Ubuntu version to fail" >&2
  exit 1
fi
grep -q "host distro mismatch for Ubuntu 24.04" "$tmp/version.err"
test ! -f "$tmp/wrong-version/Ubuntu_24.04/summary.tsv"
cmp -s "$tmp/pending-release-process.md" "$version_doc"

printf 'release evidence matrix runner tests passed\n'
