#!/usr/bin/env bash
set -euo pipefail

# The shared API client shows t("errors.<code>") and falls back to the raw
# code, so a backend error code without a key in en.json reaches the user as
# snake_case text. This baseline fails on such a code. A vitest guard in
# core/admin keeps ro.json in step with en.json.
#
# shortcut: reads only a literal code on the same line as RespondError,
# RespondErrorDetail or a {"error":"..."} body. A code passed through a
# variable, a wrapper or a call split over lines is not seen; move to a Go AST
# walk in a core test if those start to slip through.

if (($# > 1)); then
  printf 'usage: %s [root-directory]\n' "$0" >&2
  exit 2
fi
ROOT_DIR="$(cd "${1:-$(dirname "${BASH_SOURCE[0]}")/..}" && pwd)"
LOCALE="core/shared/src/i18n/en.json"

call='RespondError(Detail)?\([^,]+,[^,]+, *"[^"]*" *[,)+]'
body='\{"error":"[^"]*"\}'

# find plus a plain grep per file, because the CI image ships BusyBox grep,
# which has no --include. Kept in a function because bash 3.2 will not parse a
# comment inside a process substitution.
code_hits() {
  cd "$ROOT_DIR" || exit
  find core -name node_modules -prune -o \
    -type f -name '*.go' ! -name '*_test.go' -print0 |
    while IFS= read -r -d '' gofile; do
      grep -n -o -E "$call|$body" "$gofile" /dev/null || true
    done
}

newline=$'\n'
keys="$newline$(grep -o -E '^  "errors\.[^"]*"' "$ROOT_DIR/$LOCALE" |
  sed -E 's/^  "errors\.//; s/"$//')$newline"

has_key() {
  [[ "$keys" == *"$newline$1$newline"* ]]
}

sites=0
failures=0
while IFS= read -r hit; do
  # hit is path:line:match
  match="${hit#*:*:}"
  literal="${match%\"*}"
  literal="${literal##*\"}"
  if [[ -z "$literal" ]]; then
    continue
  fi
  sites=$((sites + 1))
  # The client translates the part before the first colon when the whole
  # code has no key, which is how "code: " + runtime text is shown.
  prefix="${literal%%:*}"
  if [[ "$match" == *+ ]]; then
    if [[ "$literal" != *:* ]] || has_key "$prefix"; then
      continue
    fi
  elif has_key "$literal" || { [[ "$literal" == *:* ]] && has_key "$prefix"; }; then
    continue
  fi
  location="$(cut -d: -f1,2 <<<"$hit")"
  printf '%s: error code "%s" has no "errors.%s" key in %s\n' "$location" "$prefix" "$prefix" "$LOCALE" >&2
  failures=$((failures + 1))
done < <(code_hits)

# A pattern that stops matching the sources must not pass as "nothing missing".
if ((sites < 500)); then
  printf 'only %d literal error codes found under core; the patterns no longer match the sources\n' "$sites" >&2
  exit 1
fi
if ((failures > 0)); then
  printf 'add the missing keys to en.json and ro.json in core/shared/src/i18n\n' >&2
  exit 1
fi

printf 'error code translation baseline tests passed (%d call sites)\n' "$sites"
