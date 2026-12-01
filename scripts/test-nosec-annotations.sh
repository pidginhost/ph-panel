#!/usr/bin/env bash
set -euo pipefail

# A gosec suppression is a claim that a finding is safe. AGENTS.md requires
# that claim to be written next to the code as `// #nosec GNNN -- <reason>`,
# so a reviewer can check it without reconstructing the argument. This
# baseline fails the build on a suppression that carries no reason.

if (($# > 1)); then
  printf 'usage: %s [root-directory]\n' "$0" >&2
  exit 2
fi
ROOT_DIR="$(cd "${1:-$(dirname "${BASH_SOURCE[0]}")/..}" && pwd)"

# Assembled at runtime so this script does not match itself.
marker="#nosec"

# find plus a plain grep per file, because the CI image ships BusyBox grep,
# which has no --include or --exclude-dir. With those flags the recursive grep
# exited non-zero, matched nothing, and this baseline silently passed every
# file in the repository. Kept in a function because bash 3.2 will not parse a
# comment inside a process substitution.
nosec_hits() {
  cd "$ROOT_DIR" || exit
  find . \
    \( -name .git -o -name .cache -o -name vendor -o -name node_modules \
       -o -name dist -o -name bin \) -prune -o \
    -type f -name '*.go' -print0 |
    while IFS= read -r -d '' gofile; do
      grep -n -F "$marker" "$gofile" /dev/null || true
    done
}

failures=0
while IFS= read -r hit; do
  # hit is path:line:content
  content="${hit#*:*:}"
  suffix="${content#*"$marker"}"
  if [[ "$suffix" =~ ^[[:space:]]+G[0-9]{3}([[:space:]]*,[[:space:]]*G[0-9]{3}|[[:space:]]+G[0-9]{3})*[[:space:]]+--[[:space:]]+[^[:space:]].*$ ]]; then
    continue
  fi
  location="$(cut -d: -f1,2 <<<"$hit")"
  printf '%s: malformed %s; want `#nosec GNNN[,GNNN ...] -- <reason>`\n' "$location" "$marker" >&2
  failures=$((failures + 1))
done < <(nosec_hits)

if ((failures > 0)); then
  exit 1
fi

printf 'gosec annotation baseline tests passed\n'
