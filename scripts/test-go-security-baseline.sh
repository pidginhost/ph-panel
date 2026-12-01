#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

version_at_least() {
  local actual="${1#v}"
  local minimum="${2#v}"
  local actual_major actual_minor actual_patch
  local minimum_major minimum_minor minimum_patch

  IFS=. read -r actual_major actual_minor actual_patch <<<"${actual%%-*}"
  IFS=. read -r minimum_major minimum_minor minimum_patch <<<"${minimum%%-*}"

  if ((10#$actual_major != 10#$minimum_major)); then
    ((10#$actual_major > 10#$minimum_major))
    return
  fi
  if ((10#$actual_minor != 10#$minimum_minor)); then
    ((10#$actual_minor > 10#$minimum_minor))
    return
  fi
  ((10#$actual_patch >= 10#$minimum_patch))
}

check_dependency_floor() {
  local dependency="$1"
  local minimum="$2"
  local found=0
  local failed=0
  local module_file actual

  while IFS= read -r module_file; do
    actual="$(awk -v dependency="$dependency" '$1 == dependency { print $2; exit }' "$module_file")"
    if [[ -z "$actual" ]]; then
      continue
    fi

    found=1
    if ! version_at_least "$actual" "$minimum"; then
      printf '%s pins %s at %s; minimum is %s\n' "${module_file#"$ROOT_DIR/"}" "$dependency" "$actual" "$minimum" >&2
      failed=1
    fi
  done < <(
    find "$ROOT_DIR" \
      \( -name .cache -o -name .git -o -name node_modules -o -name vendor \) -prune -o \
      -name go.mod -type f -print | sort
  )

  if ((found == 0)); then
    printf 'dependency baseline is stale: %s is not used by any module\n' "$dependency" >&2
    return 1
  fi
  ((failed == 0))
}

failures=0
check_dependency_floor "github.com/cloudflare/circl" "v1.6.4" || failures=$((failures + 1))
check_dependency_floor "github.com/jackc/pgx/v5" "v5.10.0" || failures=$((failures + 1))
check_dependency_floor "golang.org/x/crypto" "v0.54.0" || failures=$((failures + 1))
check_dependency_floor "golang.org/x/text" "v0.40.0" || failures=$((failures + 1))
check_dependency_floor "google.golang.org/grpc" "v1.82.1" || failures=$((failures + 1))
check_dependency_floor "software.sslmate.com/src/go-pkcs12" "v0.7.2" || failures=$((failures + 1))

if ((failures > 0)); then
  exit 1
fi

printf 'Go security dependency baseline tests passed\n'
