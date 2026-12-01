#!/usr/bin/env bash
# GitLab evaluates `rules:changes` with Ruby File.fnmatch? under
# FNM_PATHNAME, where a trailing `**` NOT followed by `/` behaves like a
# single `*` and matches one path segment only. So `apps/webmail/**` matches
# apps/webmail/README.md but not apps/webmail/cmd/server/main.go, and a job
# gated that way silently stops running for ordinary nested changes.
#
# That is not hypothetical: every component child pipeline in this repo was
# dead from 2026-09-02 until it was found, because each trigger gated on
# `apps/<name>/**`. The root pipeline stayed green the whole time.
#
# Write `apps/webmail/**/*` instead. It matches direct children and nested
# files both.
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT_DIR"

offenders="$(
  find . -name '.gitlab-ci.yml' -not -path './node_modules/*' -print0 |
    xargs -0 awk '
      # A YAML sequence item whose value ends in ** with nothing after it.
      /^[[:space:]]*-[[:space:]]*"?[^"[:space:]][^"]*\*\*"?[[:space:]]*$/ {
        line = $0
        # `**/` forms are correct; only a bare trailing ** is broken.
        if (line !~ /\*\*\//) {
          printf "%s:%d:%s\n", FILENAME, FNR, line
        }
      }
    '
)"

if [ -n "$offenders" ]; then
  printf 'rules:changes patterns that match only one path segment:\n%s\n\n' "$offenders" >&2
  printf 'A trailing ** under FNM_PATHNAME matches a single segment. Use **/* instead.\n' >&2
  exit 1
fi

printf 'ci changes-glob tests passed\n'
