#!/usr/bin/env bash
# Updates the release-process supported-distro matrix from completed collector
# summaries. Refuses skipped, dry-run, failed, or partial evidence.

set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
RELEASE_DOC="$ROOT_DIR/docs/book/src/release-process.md"
OUTPUT=""

EXPECTED_CHECKS=(
  bare-install
  bootstrap-mtls
  tenant-lifecycle
  control-plane-events
  domain-dns-ssl
  dns-record-lifecycle
  dns-zone-lifecycle
  custom-ssl
  database-app
  file-app
  web-runtime
  runtime-catalog
  runtime-switch
  node-ops
  reconciler-drift
  bootstrap-validation
  migration
  mail-local
  mail-external
  mail-dns
  mailbox-usage
  webmail
  cron
  nsjail
  backup-s3
  backup-db
  io-throttle
  cgroup-live
  nginx-serving
  waf
  disk-quota
  postgres-provisioner
  cpanel-docroot
  cpanel-db-import
  cluster-import-account
  cluster-import
  runtime-update-readiness
  update-rollback
)

EXPECTED_SUMMARY_HEADER=$'timestamp\tname\tstatus\texit_code\tlog_file\tlabel\tdetail'

usage() {
  cat <<USAGE
usage: $0 [options] EVIDENCE_DIR...

Options:
  --release-doc PATH  release-process.md to update
                      (default: docs/book/src/release-process.md)
  --output PATH       write updated markdown to PATH instead of editing in place
  -h, --help          show this help

Each EVIDENCE_DIR must contain metadata.env and summary.tsv from
scripts/collect-release-evidence.sh. Every expected collector row must be
present with status=pass, otherwise the matrix is left unchanged.
USAGE
}

evidence_dirs=()
while [[ $# -gt 0 ]]; do
  case "$1" in
    --release-doc)
      RELEASE_DOC="$2"
      shift 2
      ;;
    --output)
      OUTPUT="$2"
      shift 2
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    --)
      shift
      while [[ $# -gt 0 ]]; do
        evidence_dirs+=("$1")
        shift
      done
      ;;
    -*)
      echo "unknown argument: $1" >&2
      usage >&2
      exit 2
      ;;
    *)
      evidence_dirs+=("$1")
      shift
      ;;
  esac
done

if [[ "${#evidence_dirs[@]}" -eq 0 ]]; then
  echo "at least one evidence directory is required" >&2
  usage >&2
  exit 2
fi

if [[ ! -f "$RELEASE_DOC" ]]; then
  echo "release doc not found: $RELEASE_DOC" >&2
  exit 1
fi

distro_from_metadata() {
  local metadata="$1"
  awk -F= '$1 == "distro" { sub(/^distro=/, ""); print; found=1; exit } END { if (!found) exit 1 }' "$metadata"
}

status_for_check() {
  local summary="$1"
  local check="$2"
  awk -F '\t' -v check="$check" '
    NR > 1 && $2 == check {
      count++
      status = $3
    }
    END {
      if (count == 0) exit 1
      if (count > 1) {
        print "duplicate"
        exit 0
      }
      print status
    }
  ' "$summary"
}

log_file_for_check() {
  local summary="$1"
  local check="$2"
  awk -F '\t' -v check="$check" '
    NR > 1 && $2 == check {
      count++
      log_file = $5
    }
    END {
      if (count != 1) exit 1
      print log_file
    }
  ' "$summary"
}

resolve_log_file() {
  local dir="$1"
  local log_file="$2"
  local base
  base="$(basename "$log_file")"
  case "$log_file" in
    /*)
      case "$log_file" in
        "$dir"/*)
          printf "%s" "$log_file"
          ;;
        *)
          printf "%s/%s" "$dir" "$base"
          ;;
      esac
      ;;
    "$dir"/*)
      printf "%s" "$log_file"
      ;;
    *)
      if [[ -f "$dir/$log_file" ]]; then
        printf "%s/%s" "$dir" "$log_file"
      else
        printf "%s/%s" "$dir" "$base"
      fi
      ;;
  esac
}

log_reports_pass() {
  local log_file="$1"
  grep -Eq '^status:[[:space:]]*pass$' "$log_file"
}

validate_summary_header() {
  local summary="$1"
  local header=""
  if ! IFS= read -r header <"$summary"; then
    echo "$summary: missing summary.tsv header" >&2
    return 1
  fi
  if [[ "$header" != "$EXPECTED_SUMMARY_HEADER" ]]; then
    echo "$summary: invalid summary.tsv header" >&2
    return 1
  fi
}

summary_link() {
  local summary="$1"
  local rel="$summary"
  case "$summary" in
    "$ROOT_DIR"/*)
      rel="${summary#"$ROOT_DIR"/}"
      ;;
  esac
  if [[ "$RELEASE_DOC" == "$ROOT_DIR/docs/book/src/release-process.md" ]]; then
    printf "../../../%s" "$rel"
  else
    printf "%s" "$rel"
  fi
}

validate_evidence_dir() {
  local dir="$1"
  local summary="$dir/summary.tsv"
  local metadata="$dir/metadata.env"
  local check status log_file resolved_log_file
  local bad=()

  if [[ ! -f "$metadata" ]]; then
    echo "$dir: missing metadata.env" >&2
    return 1
  fi
  if [[ ! -f "$summary" ]]; then
    echo "$dir: missing summary.tsv" >&2
    return 1
  fi
  if ! validate_summary_header "$summary"; then
    return 1
  fi

  for check in "${EXPECTED_CHECKS[@]}"; do
    if ! status="$(status_for_check "$summary" "$check")"; then
      bad+=("$check=missing")
      continue
    fi
    if [[ "$status" != "pass" ]]; then
      bad+=("$check=$status")
      continue
    fi
    if ! log_file="$(log_file_for_check "$summary" "$check")" || [[ -z "$log_file" ]]; then
      bad+=("$check=missing-log")
      continue
    fi
    if [[ "$(basename "$log_file")" != "$check.log" ]]; then
      bad+=("$check=missing-log")
      continue
    fi
    resolved_log_file="$(resolve_log_file "$dir" "$log_file")"
    if [[ ! -f "$resolved_log_file" ]]; then
      bad+=("$check=missing-log")
      continue
    fi
    if ! log_reports_pass "$resolved_log_file"; then
      bad+=("$check=log-not-pass")
    fi
  done

  if [[ "${#bad[@]}" -gt 0 ]]; then
    echo "$dir: incomplete release evidence: ${bad[*]}" >&2
    return 1
  fi
}

# Every area column of the doc's matrix gets the same evidence link.
matrix_row_for() {
  local distro="$1"
  local link="$2"
  awk -F '|' -v distro="$distro" -v cell="[pass]($link)" '
    index($0, "| Distro |") == 1 {
      row = "| " distro " |"
      for (i = 3; i < NF; i++) row = row " " cell " |"
      print row
      found = 1
      exit
    }
    END { if (!found) exit 1 }
  ' "$RELEASE_DOC"
}

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
replacements="$tmp/replacements.tsv"
: >"$replacements"
seen_distros="$tmp/seen-distros.txt"
: >"$seen_distros"

for dir in "${evidence_dirs[@]}"; do
  validate_evidence_dir "$dir"
  distro="$(distro_from_metadata "$dir/metadata.env")"
  if grep -Fxq "$distro" "$seen_distros"; then
    echo "$dir: duplicate evidence for distro: $distro" >&2
    exit 1
  fi
  printf "%s\n" "$distro" >>"$seen_distros"
  if ! grep -Fq "| $distro |" "$RELEASE_DOC"; then
    echo "$dir: release matrix has no row for distro: $distro" >&2
    exit 1
  fi
  if ! row="$(matrix_row_for "$distro" "$(summary_link "$dir/summary.tsv")")"; then
    echo "$RELEASE_DOC: release matrix has no | Distro | header row" >&2
    exit 1
  fi
  printf "%s\t%s\n" "$distro" "$row" >>"$replacements"
done

updated="$tmp/release-process.md"
awk -F '\t' '
  NR == FNR {
    repl[$1] = $2
    next
  }
  {
    for (distro in repl) {
      if (index($0, "| " distro " |") == 1) {
        print repl[distro]
        next
      }
    }
    print
  }
' "$replacements" "$RELEASE_DOC" >"$updated"

if [[ -n "$OUTPUT" ]]; then
  cp "$updated" "$OUTPUT"
else
  cp "$updated" "$RELEASE_DOC"
fi

echo "updated release matrix from ${#evidence_dirs[@]} evidence director$(if [[ "${#evidence_dirs[@]}" -eq 1 ]]; then printf "y"; else printf "ies"; fi)"
