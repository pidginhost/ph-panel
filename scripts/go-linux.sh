#!/usr/bin/env bash
# Run a Go command against this workspace inside a Linux container.
#
# Use this instead of hand-rolling a `container run` line. Ad-hoc invocations
# each pointed GOCACHE at a fresh directory under /tmp
# (`phpanel-ci.fGOmJa`, `phpanel-review-gocache`, `phpanel-43bfb85-gocache`, ...);
# none were ever reused or removed, so /private/tmp reached 283 GB of Go caches
# while every run still compiled the workspace from scratch. The cache path
# below is derived rather than invented, so runs share it -- across sessions and
# across all worktrees.
#
#   scripts/go-linux.sh go test ./core/...
#   scripts/go-linux.sh go build ./core/...
#
# Environment:
#   GO_LINUX_IMAGE     override the image (default: golang:<go.work toolchain>)
#   GO_LINUX_RUNTIME   override the runtime (default: container, else docker)
#   GO_LINUX_MODCACHE  override the writable Linux module cache
#   GO_LINUX_HOST_MODCACHE
#                      override the read-only host module cache seed; empty
#                      disables it (default: $(go env GOMODCACHE), when found)
#   GO_LINUX_MEMORY    memory limit (default: 12g)
#   GO_LINUX_DRY_RUN=1 print the invocation instead of running it
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd -P)"

if (($# == 0)); then
  printf 'usage: %s <command> [args...]\n' "${BASH_SOURCE[0]##*/}" >&2
  printf '  e.g. %s go test ./core/...\n' "${BASH_SOURCE[0]##*/}" >&2
  exit 2
fi

# Shared, stable cache root. Keyed by repo name rather than by worktree so the
# six worktrees under .claude/worktrees reuse one cache; kept outside the repo
# so it is never staged, linted, or scanned.
CACHE_ROOT="${XDG_CACHE_HOME:-$HOME/.cache}/phpanel-linux"
BUILD_CACHE="$CACHE_ROOT/go-build"
LINT_CACHE="$CACHE_ROOT/golangci-lint"
MOD_CACHE="${GO_LINUX_MODCACHE:-$CACHE_ROOT/go-mod}"

# A Linux process must not write into the host's module cache. Besides creating
# root-owned files, host and guest Go processes cannot rely on module-cache file
# locks coordinating across the macOS virtiofs boundary. Use the host download
# cache only as a read-only file proxy; extraction and downloads go to the
# stable Linux-only cache above.
host_modcache_explicit=0
HOST_MOD_CACHE=""
if [[ "${GO_LINUX_HOST_MODCACHE+x}" == x ]]; then
  host_modcache_explicit=1
  HOST_MOD_CACHE="$GO_LINUX_HOST_MODCACHE"
elif discovered_modcache="$(go env GOMODCACHE 2>/dev/null)" &&
  [[ -n "$discovered_modcache" ]]; then
  HOST_MOD_CACHE="$discovered_modcache"
fi

HOST_MODULE_PROXY=""
if [[ -n "$HOST_MOD_CACHE" ]]; then
  if [[ ! -d "$HOST_MOD_CACHE/cache/download" ]]; then
    if ((host_modcache_explicit)); then
      printf 'host module cache has no download cache: %s\n' \
        "$HOST_MOD_CACHE/cache/download" >&2
      exit 1
    fi
  else
    HOST_MODULE_PROXY="$(cd "$HOST_MOD_CACHE/cache/download" && pwd -P)"
  fi
fi

for cache_path in "$BUILD_CACHE" "$LINT_CACHE" "$MOD_CACHE"; do
  if [[ "$cache_path" != /* ]]; then
    printf 'cache path must be absolute: %s\n' "$cache_path" >&2
    exit 1
  fi
  if [[ -e "$cache_path" && ! -d "$cache_path" ]]; then
    printf 'cache path is not a directory: %s\n' "$cache_path" >&2
    exit 1
  fi
done

# Resolve the existing prefix physically, then normalize any missing suffix.
# This catches aliases through symlinks without creating cache directories in a
# dry run.
canonicalize_cache_path() {
  local path="${1%/}"
  local component parent
  local -a suffix

  [[ -n "$path" ]] || path=/
  suffix=()
  while [[ ! -e "$path" ]]; do
    component="${path##*/}"
    parent="${path%/*}"
    [[ -n "$parent" ]] || parent=/
    suffix=("$component" "${suffix[@]}")
    path="$parent"
  done
  [[ -d "$path" ]] || return 1
  path="$(cd "$path" && pwd -P)"

  for component in "${suffix[@]}"; do
    case "$component" in
      '' | '.') ;;
      '..')
        if [[ "$path" != / ]]; then
          path="${path%/*}"
          [[ -n "$path" ]] || path=/
        fi
        ;;
      *) path="${path%/}/$component" ;;
    esac
  done
  printf '%s\n' "$path"
}

paths_overlap() {
  local first="$1"
  local second="$2"

  if [[ "$first" == / || "$second" == / ]]; then
    return 0
  fi
  [[ "$first" == "$second" || "$first" == "$second/"* ||
    "$second" == "$first/"* ]]
}

if ! canonical_build_cache="$(canonicalize_cache_path "$BUILD_CACHE")" ||
  ! canonical_lint_cache="$(canonicalize_cache_path "$LINT_CACHE")" ||
  ! canonical_mod_cache="$(canonicalize_cache_path "$MOD_CACHE")"; then
  printf 'cache path has a non-directory parent\n' >&2
  exit 1
fi

cache_paths=(
  "$canonical_build_cache"
  "$canonical_lint_cache"
  "$canonical_mod_cache"
)
for cache_path in "${cache_paths[@]}"; do
  if paths_overlap "$cache_path" "$ROOT_DIR"; then
    printf 'cache path overlaps repository: %s\n' "$cache_path" >&2
    exit 1
  fi
done
for ((first = 0; first < ${#cache_paths[@]}; first++)); do
  for ((second = first + 1; second < ${#cache_paths[@]}; second++)); do
    if paths_overlap "${cache_paths[$first]}" "${cache_paths[$second]}"; then
      printf 'cache paths overlap: %s and %s\n' \
        "${cache_paths[$first]}" "${cache_paths[$second]}" >&2
      exit 1
    fi
  done
done

if [[ -n "$HOST_MODULE_PROXY" ]]; then
  host_modcache_root="$(cd "$HOST_MODULE_PROXY/../.." && pwd -P)"
  if paths_overlap "$canonical_mod_cache" "$host_modcache_root"; then
    printf 'writable module cache overlaps host module cache: %s\n' \
      "$MOD_CACHE" >&2
    exit 1
  fi
fi

# Pin the image to the toolchain go.work declares, so a container run cannot
# quietly compile against a different Go than CI does.
go_version="$(awk '$1 == "go" {print $2; exit}' \
  "$ROOT_DIR/go.work")"
if [[ ! "$go_version" =~ ^[0-9]+\.[0-9]+(\.[0-9]+)?$ ]]; then
  printf 'could not read the go directive from %s/go.work\n' "$ROOT_DIR" >&2
  exit 1
fi
IMAGE="${GO_LINUX_IMAGE:-golang:$go_version}"

# Apple's container CLI is preferred on macOS; Docker is the fallback.
if [[ -n "${GO_LINUX_RUNTIME:-}" ]]; then
  runtime="$GO_LINUX_RUNTIME"
elif command -v container >/dev/null 2>&1; then
  runtime=container
elif command -v docker >/dev/null 2>&1; then
  runtime=docker
elif [[ "${GO_LINUX_DRY_RUN:-}" == 1 ]]; then
  runtime=container
else
  printf 'no container runtime found; install apple/container or docker\n' >&2
  exit 1
fi

cmd=(
  "$runtime" run --rm
  -m "${GO_LINUX_MEMORY:-12g}"
  -v "$ROOT_DIR:/src"
  -v "$BUILD_CACHE:/gocache"
  -v "$MOD_CACHE:/gomodcache"
  -v "$LINT_CACHE:/golangci-cache"
  -e GOCACHE=/gocache
  -e GOMODCACHE=/gomodcache
  -e GOLANGCI_LINT_CACHE=/golangci-cache
)

if [[ -n "$HOST_MODULE_PROXY" ]]; then
  cmd+=(
    -v "$HOST_MODULE_PROXY:/host-goproxy:ro"
    -e GOPROXY=file:///host-goproxy,https://proxy.golang.org,direct
  )
fi

# Parse go.work without requiring Go on the host. The scripts-test CI image has
# no Go toolchain, so using `go work edit -json` here would break dry-run tests.
parse_workspace_uses() {
  awk '
    function die(message) {
      print FILENAME ": " message > "/dev/stderr"
      failed = 1
      exit 1
    }

    function trim(value) {
      sub(/^[[:space:]]+/, "", value)
      sub(/[[:space:]]+$/, "", value)
      return value
    }

    function strip_comment(value,    i, char, following, quote, escaped) {
      for (i = 1; i <= length(value); i++) {
        char = substr(value, i, 1)
        following = substr(value, i + 1, 1)
        if (quote == "\"") {
          if (escaped) {
            escaped = 0
          } else if (char == "\\") {
            escaped = 1
          } else if (char == "\"") {
            quote = ""
          }
        } else if (quote == "`") {
          if (char == "`") {
            quote = ""
          }
        } else if (char == "\"" || char == "`") {
          quote = char
        } else if (char == "/" && following == "/") {
          return substr(value, 1, i - 1)
        }
      }
      return value
    }

    function emit_path(value,    first, last, inner, output, i, char, escaped) {
      value = trim(value)
      if (value == "") {
        die("empty use path")
      }

      first = substr(value, 1, 1)
      last = substr(value, length(value), 1)
      if (first == "`" || first == "\"") {
        if (last != first || length(value) < 2) {
          die("unterminated quoted use path")
        }
        inner = substr(value, 2, length(value) - 2)
        if (first == "`") {
          if (index(inner, "`") != 0) {
            die("invalid raw-quoted use path")
          }
          print inner
          return
        }

        output = ""
        escaped = 0
        for (i = 1; i <= length(inner); i++) {
          char = substr(inner, i, 1)
          if (escaped) {
            if (char != "\\" && char != "\"") {
              die("unsupported escape in quoted use path")
            }
            output = output char
            escaped = 0
          } else if (char == "\\") {
            escaped = 1
          } else {
            output = output char
          }
        }
        if (escaped) {
          die("unterminated escape in quoted use path")
        }
        print output
        return
      }

      if (value ~ /[[:space:]]/) {
        die("use path containing spaces must be quoted")
      }
      print value
    }

    {
      line = trim(strip_comment($0))
      if (line == "") {
        next
      }
      if (in_use_block) {
        if (line == ")") {
          in_use_block = 0
          next
        }
        emit_path(line)
        next
      }
      if (line ~ /^use[[:space:]]*\($/) {
        in_use_block = 1
        next
      }
      if (line ~ /^use[[:space:]]+/) {
        sub(/^use[[:space:]]+/, "", line)
        emit_path(line)
      }
    }

    END {
      if (in_use_block && !failed) {
        die("unterminated use block")
      }
    }
  ' "$ROOT_DIR/go.work"
}

normalize_absolute_path() {
  local path="$1"
  local part result count
  local -a parts stack

  IFS='/' read -r -a parts <<<"$path"
  stack=()
  for part in "${parts[@]}"; do
    case "$part" in
      '' | '.') ;;
      '..')
        count="${#stack[@]}"
        if ((count > 0)); then
          unset "stack[$((count - 1))]"
        fi
        ;;
      *) stack+=("$part") ;;
    esac
  done

  result=""
  for part in "${stack[@]}"; do
    result="$result/$part"
  done
  printf '%s\n' "${result:-/}"
}

normalize_container_path() {
  local path="$1"

  if [[ "$path" != /* ]]; then
    path="/src/$path"
  fi
  normalize_absolute_path "$path"
}

mount_conflicts_with_wrapper() {
  local target="$1"
  local reserved

  [[ "$target" != / ]] || return 0
  for reserved in /src /gocache /gomodcache /golangci-cache /host-goproxy; do
    if [[ "$target" == "$reserved" || "$target" == "$reserved/"* ||
      "$reserved" == "$target/"* ]]; then
      return 0
    fi
  done
  return 1
}

if ! workspace_uses="$(parse_workspace_uses)"; then
  exit 1
fi

workspace_mount_sources=()
workspace_mount_targets=()
while IFS= read -r workspace_path; do
  [[ -n "$workspace_path" ]] || continue
  if [[ "$workspace_path" == /* ]]; then
    host_candidate="$workspace_path"
  else
    host_candidate="$ROOT_DIR/$workspace_path"
  fi
  if host_path="$(cd "$host_candidate" 2>/dev/null && pwd -P)"; then
    :
  elif [[ "${GO_LINUX_DRY_RUN:-}" == 1 ]]; then
    host_path="$(normalize_absolute_path "$host_candidate")"
  else
    printf 'go.work use path does not exist: %s\n' "$workspace_path" >&2
    exit 1
  fi

  container_target="$(normalize_container_path "$workspace_path")"
  if [[ "$host_path" == "$ROOT_DIR" ]]; then
    in_root_target=/src
  elif [[ "$host_path" == "$ROOT_DIR/"* ]]; then
    in_root_target="/src/${host_path#"$ROOT_DIR/"}"
  else
    in_root_target=""
  fi
  if [[ -n "$in_root_target" && "$container_target" == "$in_root_target" ]]; then
    continue
  fi

  if mount_conflicts_with_wrapper "$container_target"; then
    printf 'go.work use path conflicts with wrapper mount %s: %s\n' \
      "$container_target" "$workspace_path" >&2
    exit 1
  fi

  for index in "${!workspace_mount_targets[@]}"; do
    if [[ "${workspace_mount_targets[$index]}" == "$container_target" ]]; then
      if [[ "${workspace_mount_sources[$index]}" == "$host_path" ]]; then
        continue 2
      fi
      printf 'go.work use paths resolve to conflicting mount %s\n' \
        "$container_target" >&2
      exit 1
    fi
  done
  workspace_mount_sources+=("$host_path")
  workspace_mount_targets+=("$container_target")
  cmd+=(-v "$host_path:$container_target")
done <<<"$workspace_uses"

cmd+=(-w /src "$IMAGE" "$@")

if [[ "${GO_LINUX_DRY_RUN:-}" == 1 ]]; then
  printf '%q ' "${cmd[@]}"
  printf '\n'
  exit 0
fi

mkdir -p "$BUILD_CACHE" "$MOD_CACHE" "$LINT_CACHE"
exec "${cmd[@]}"
