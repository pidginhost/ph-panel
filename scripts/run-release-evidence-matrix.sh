#!/usr/bin/env bash
# Runs release evidence collection across the supported distro matrix over SSH,
# fetches each host's collector output, failed hosts included, then updates the
# release matrix from the fetched summaries when every host passed.

set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
OUTPUT_ROOT=""
RELEASE_DOC="$ROOT_DIR/docs/book/src/release-process.md"
UPDATE_MATRIX=1
SSH_BIN="${PHPANEL_RELEASE_MATRIX_SSH:-ssh}"

# 1.0 ships the Debian family only. AlmaLinux 10 stays out until the RHEL
# gaps listed in docs/book/src/release-process.md close.
REQUIRED_DISTROS=(
  "Ubuntu 26.04"
  "Ubuntu 24.04"
  "Debian 13"
)

usage() {
  cat <<USAGE
usage: $0 [options] (--host 'DISTRO|SSH_TARGET|REMOTE_REPO|ENV_FILE' ... | --hosts-file PATH)

Options:
  --host SPEC        validation host spec. Repeat once for each supported distro.
                     SPEC format: DISTRO|SSH_TARGET|REMOTE_REPO|ENV_FILE
  --hosts-file PATH  read host specs from PATH, one SPEC per line. Blank lines
                     and lines starting with # are ignored.
  --output DIR      local output directory for fetched evidence
                    (default: dist/release-evidence/matrix-<timestamp>)
  --release-doc PATH release-process.md to update
                    (default: docs/book/src/release-process.md)
  --skip-update     fetch and validate summaries, but do not edit release docs
  -h, --help        show this help

Example:
  $0 \\
    --host 'Ubuntu 26.04|root@ubuntu|/srv/phpanel|/root/release-evidence.env' \\
    --host 'Ubuntu 24.04|root@ubuntu2404|/srv/phpanel|/root/release-evidence.env' \\
    --host 'Debian 13|root@debian|/srv/phpanel|/root/release-evidence.env'

Each remote host must run the panel and an enrolled agent, and have the panel
checkout, sibling agent checkout, a Go toolchain, and a filled
release-evidence.env file. The remote /etc/os-release must match
the requested distro label. The remote collector must pass every row; skipped,
dry-run, failed, or partial summaries are rejected by the updater. Evidence is
fetched from every host, failed ones included; when any host fails, the runner
prints a per-host result and exits non-zero without touching the release doc.
At least one host must keep tenant homes on ZFS and one on ext4 or XFS, so the
disk-quota rows prove both quota backends.
USAGE
}

host_specs=()
load_hosts_file() {
  local path="$1"
  local line
  if [[ ! -f "$path" ]]; then
    echo "hosts file not found: $path" >&2
    exit 2
  fi
  while IFS= read -r line || [[ -n "$line" ]]; do
    case "$line" in
      ""|\#*) continue ;;
      *) host_specs+=("$line") ;;
    esac
  done <"$path"
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --host)
      host_specs+=("$2")
      shift 2
      ;;
    --hosts-file)
      load_hosts_file "$2"
      shift 2
      ;;
    --output)
      OUTPUT_ROOT="$2"
      shift 2
      ;;
    --release-doc)
      RELEASE_DOC="$2"
      shift 2
      ;;
    --skip-update)
      UPDATE_MATRIX=0
      shift
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      echo "unknown argument: $1" >&2
      usage >&2
      exit 2
      ;;
  esac
done

if [[ "${#host_specs[@]}" -eq 0 ]]; then
  echo "at least one --host spec is required" >&2
  usage >&2
  exit 2
fi

timestamp() {
  date -u '+%Y%m%dT%H%M%SZ'
}

safe_name() {
  printf "%s" "$1" | tr ' /' '__' | tr -cd '[:alnum:]_.-'
}

shell_quote() {
  printf "%q" "$1"
}

parse_host_spec() {
  local spec="$1"
  local __distro="$2"
  local __target="$3"
  local __repo="$4"
  local __env_file="$5"
  local parsed_distro parsed_target parsed_repo parsed_env_file parsed_extra
  IFS='|' read -r parsed_distro parsed_target parsed_repo parsed_env_file parsed_extra <<<"$spec"
  if [[ -z "${parsed_distro:-}" || -z "${parsed_target:-}" || -z "${parsed_repo:-}" || -z "${parsed_env_file:-}" || -n "${parsed_extra:-}" ]]; then
    echo "invalid --host spec: $spec" >&2
    echo "expected: DISTRO|SSH_TARGET|REMOTE_REPO|ENV_FILE" >&2
    exit 2
  fi
  printf -v "$__distro" "%s" "$parsed_distro"
  printf -v "$__target" "%s" "$parsed_target"
  printf -v "$__repo" "%s" "$parsed_repo"
  printf -v "$__env_file" "%s" "$parsed_env_file"
}

require_supported_distros() {
  local required spec distro target repo env_file found supported
  for spec in "${host_specs[@]}"; do
    parse_host_spec "$spec" distro target repo env_file
    supported=0
    for required in "${REQUIRED_DISTROS[@]}"; do
      if [[ "$distro" == "$required" ]]; then
        supported=1
        break
      fi
    done
    if [[ "$supported" -ne 1 ]]; then
      echo "unsupported --host distro: $distro" >&2
      exit 2
    fi
  done

  for required in "${REQUIRED_DISTROS[@]}"; do
    found=0
    for spec in "${host_specs[@]}"; do
      parse_host_spec "$spec" distro target repo env_file
      if [[ "$distro" == "$required" ]]; then
        found=$((found + 1))
      fi
    done
    if [[ "$found" -ne 1 ]]; then
      echo "expected exactly one --host for $required, found $found" >&2
      exit 2
    fi
  done
}

run_remote_collector() {
  local distro="$1"
  local target="$2"
  local repo="$3"
  local env_file="$4"
  local local_dir="$5"
  local remote_cmd archive="$local_dir.tar.gz" ssh_code=0 fetched=0

  remote_cmd="DISTRO=$(shell_quote "$distro") REMOTE_REPO=$(shell_quote "$repo") ENV_FILE=$(shell_quote "$env_file") bash -s"
  mkdir -p "$local_dir"

  echo "collecting $distro from $target" >&2
  "$SSH_BIN" "$target" "$remote_cmd" >"$archive" <<'REMOTE' || ssh_code=$?
set -euo pipefail
cd "$REMOTE_REPO"

version_matches() {
  local actual="$1"
  local expected="$2"
  case "$actual" in
    "$expected"|"$expected".*) return 0 ;;
    *) return 1 ;;
  esac
}

validate_remote_distro() {
  local os_release="${PHPANEL_RELEASE_MATRIX_OS_RELEASE:-/etc/os-release}"
  local ID="" VERSION_ID="" PRETTY_NAME=""
  local expected_id="" expected_version=""
  if [[ ! -r "$os_release" ]]; then
    echo "remote os-release not readable: $os_release" >&2
    exit 1
  fi
  # shellcheck disable=SC1090
  . "$os_release"
  case "$DISTRO" in
    "Ubuntu 26.04")
      expected_id="ubuntu"
      expected_version="26.04"
      ;;
    "Ubuntu 24.04")
      expected_id="ubuntu"
      expected_version="24.04"
      ;;
    "Debian 13")
      expected_id="debian"
      expected_version="13"
      ;;
    *)
      echo "unsupported remote distro request: $DISTRO" >&2
      exit 1
      ;;
  esac
  if [[ "${ID:-}" != "$expected_id" ]] || ! version_matches "${VERSION_ID:-}" "$expected_version"; then
    echo "host distro mismatch for $DISTRO: got ${PRETTY_NAME:-unknown} (ID=${ID:-unknown}, VERSION_ID=${VERSION_ID:-unknown})" >&2
    exit 1
  fi
}

validate_remote_distro

if [[ ! -f "$ENV_FILE" ]]; then
  echo "release evidence env file not found: $ENV_FILE" >&2
  exit 1
fi
set -a
# shellcheck disable=SC1090
. "$ENV_FILE"
set +a
scripts/collect-release-evidence.sh --distro "$DISTRO" --require-complete-inputs >&2
safe_distro="$(printf "%s" "$DISTRO" | tr ' /' '__' | tr -cd '[:alnum:]_.-')"
remote_out="dist/release-evidence/$(date -u '+%Y%m%dT%H%M%SZ')-$safe_distro"
collector_code=0
scripts/collect-release-evidence.sh --distro "$DISTRO" --output "$remote_out" >&2 || collector_code=$?
# Ship the logs of a failed run too: they are what the operator debugs from.
if [[ -d "$remote_out" ]]; then
  tar -C "$remote_out" -czf - .
fi
exit "$collector_code"
REMOTE
  if [[ -s "$archive" ]] && tar -xzf "$archive" -C "$local_dir"; then
    fetched=1
  fi
  rm -f "$archive"

  if [[ "$ssh_code" -eq 0 && "$fetched" -eq 1 ]]; then
    echo "fetched $distro evidence into $local_dir" >&2
    return 0
  fi
  if [[ "$fetched" -eq 1 ]]; then
    echo "fetched failed $distro evidence into $local_dir (remote exit $ssh_code)" >&2
  else
    echo "failed to collect $distro evidence from $target (remote exit $ssh_code)" >&2
  fi
  return 1
}

# host_failure prints why a host failed: its non-pass collector rows, or that
# nothing came back.
host_failure() {
  local dir="$1"
  local rows=""
  if [[ -f "$dir/summary.tsv" ]]; then
    rows="$(awk -F '\t' 'NR > 1 && $3 != "pass" { printf "%s%s=%s", sep, $2, $3; sep = " " }' "$dir/summary.tsv")"
    printf "%s" "${rows:-collector failed with no failing row}"
    return
  fi
  printf "no evidence fetched"
}

# A host proves only the quota backend its tenant homes live on, so the matrix
# needs one ZFS host and one ext4/XFS host to cover both backends.
require_quota_backends() {
  local backend dir found
  for backend in vfsquota zfs; do
    found=0
    for dir in "${evidence_dirs[@]}"; do
      if grep -qx "quota_backend: $backend" "$dir/disk-quota.log" 2>/dev/null; then
        found=1
        break
      fi
    done
    if [[ "$found" -eq 0 ]]; then
      echo "no matrix host proved the $backend disk quota backend; release doc not updated" >&2
      return 1
    fi
  done
}

require_supported_distros

if [[ -z "$OUTPUT_ROOT" ]]; then
  OUTPUT_ROOT="$ROOT_DIR/dist/release-evidence/matrix-$(timestamp)"
fi
mkdir -p "$OUTPUT_ROOT"

evidence_dirs=()
host_results=()
failed_hosts=0
for spec in "${host_specs[@]}"; do
  parse_host_spec "$spec" distro target repo env_file
  local_dir="$OUTPUT_ROOT/$(safe_name "$distro")"
  if run_remote_collector "$distro" "$target" "$repo" "$env_file" "$local_dir"; then
    host_results+=("$distro: pass")
  else
    failed_hosts=$((failed_hosts + 1))
    host_results+=("$distro: fail: $(host_failure "$local_dir")")
  fi
  evidence_dirs+=("$local_dir")
done

echo "release evidence matrix hosts:" >&2
for result in "${host_results[@]}"; do
  echo "  $result" >&2
done
if [[ "$failed_hosts" -gt 0 ]]; then
  echo "$failed_hosts of ${#host_specs[@]} hosts failed; release doc not updated. Evidence: $OUTPUT_ROOT" >&2
  exit 1
fi
require_quota_backends

if [[ "$UPDATE_MATRIX" -eq 1 ]]; then
  "$ROOT_DIR/scripts/update-release-matrix.sh" --release-doc "$RELEASE_DOC" "${evidence_dirs[@]}"
else
  "$ROOT_DIR/scripts/update-release-matrix.sh" --release-doc "$RELEASE_DOC" --output "$OUTPUT_ROOT/release-process.updated.md" "${evidence_dirs[@]}"
  echo "matrix preview written to $OUTPUT_ROOT/release-process.updated.md"
fi

echo "release evidence matrix collected into $OUTPUT_ROOT"
