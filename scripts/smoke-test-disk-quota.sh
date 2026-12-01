#!/usr/bin/env bash
set -euo pipefail

ACCOUNT="${PHPANEL_QUOTA_ACCOUNT:-}"
PROBE_MIB=2048

usage() {
  cat <<USAGE
usage: PHPANEL_QUOTA_ACCOUNT=<tenant-user> $0

Proves the kernel enforces a tenant's disk limit: writes random data into the
tenant's home as the tenant until the write fails with "Disk quota exceeded",
then removes the probe file. Prints the quota backend the home lives on
(vfsquota for ext4/XFS, zfs for a ZFS dataset).

Required environment:
  PHPANEL_QUOTA_ACCOUNT  system user of a tenant whose plan disk limit is
                         under $PROBE_MIB MiB
USAGE
}

die() {
  echo "disk-quota smoke: $*" >&2
  exit 1
}

if [[ "${1:-}" == "-h" || "${1:-}" == "--help" ]]; then
  usage
  exit 0
fi
if [[ -z "$ACCOUNT" ]]; then
  die "PHPANEL_QUOTA_ACCOUNT is required"
fi

tenant_home="$(getent passwd "$ACCOUNT" | cut -d: -f6 || true)"
if [[ -z "$tenant_home" || ! -d "$tenant_home" ]]; then
  die "no home directory for $ACCOUNT"
fi
fstype="$(findmnt -n -o FSTYPE --target "$tenant_home")"
case "$fstype" in
  zfs) backend="zfs" ;;
  ext4|xfs) backend="vfsquota" ;;
  *) die "unsupported filesystem: $fstype" ;;
esac
printf 'disk-quota: %s home %s on %s\n' "$ACCOUNT" "$tenant_home" "$fstype"

# Never truncate an existing tenant file or follow a pre-existing symlink.
probe="$(sudo -u "$ACCOUNT" mktemp "$tenant_home/.phpanel-quota-probe.XXXXXXXXXX")"
cleanup() {
  sudo -u "$ACCOUNT" rm -f -- "$probe"
}
trap cleanup EXIT

# Random data, because zeros compress away on ZFS and never reach refquota.
if out="$(sudo -u "$ACCOUNT" env LC_ALL=C dd if=/dev/urandom of="$probe" bs=1M count="$PROBE_MIB" conv=fsync 2>&1)"; then
  die "wrote $PROBE_MIB MiB as $ACCOUNT without hitting the quota; give it a smaller plan disk limit"
fi
printf '%s\n' "$out"
if [[ "$out" != *"Disk quota exceeded"* ]]; then
  die "dd failed without a quota error"
fi
cleanup || die "could not remove quota probe: $probe"
trap - EXIT
# The matrix runner reads this line only after enforcement and cleanup pass.
printf 'quota_backend: %s\n' "$backend"
printf 'disk quota smoke passed\n'
