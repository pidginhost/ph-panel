#!/usr/bin/env bash
# The combined binary links the three proxy apps, core and the app SDK.
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT_DIR"

job() {
  awk -v key="$2:" '$0 == key {found=1; next} found && /^[^ #]/ {exit} found' "$1"
}

# Check the commands that run after entering the module. Each core job
# also runs the same tool in other modules.
check_command() {
  local file="$1" name="$2" directory="$3" command="$4"
  if ! job "$file" "$name" | awk -v directory="$directory" -v command="$command" '
    /^  [^ ]/ {script = ($0 == "  script:"); active = 0}
    script && /^    - cd / {active = ($0 == "    - cd " directory)}
    active && $0 == "    - " command {found=1}
    END {exit !found}
  '; then
    echo "$name must run $command in $directory" >&2
    exit 1
  fi
}

core=core/.gitlab-ci.yml
module=../../deploy/combined
check_command "$core" lint-backend "$module" 'golangci-lint run ./...'
check_command "$core" sec-backend "$module" 'gosec -exclude=G104 ./...'
check_command "$core" vuln-backend "$module" 'govulncheck ./...'
check_command "$core" test-backend "$module" 'go vet ./...'
check_command "$core" test-backend "$module" 'go test -v -race -short ./...'
check_command apps/webmail/.gitlab-ci.yml govulncheck "apps/\${APP_NAME}" 'govulncheck ./cmd/server ./internal/... ./test/...'

root_changes="$(job .gitlab-ci.yml core | sed -n 's/^        - //p')"
go_changes="$(awk '/^\.go_changes: &go_changes$/{found=1; next} found && !/^  - /{exit} found' "$core" | sed 's/^  - "//; s/"$//')"
require_path() {
  if ! grep -Fxq -- "$2" <<<"$1"; then
    echo "$3 does not cover $2" >&2
    exit 1
  fi
}

require_path "$root_changes" 'deploy/combined/**/*' 'core trigger'
for path in 'deploy/combined/**/*.go' 'deploy/combined/go.mod' 'deploy/combined/go.sum'; do
  require_path "$go_changes" "$path" 'core Go jobs'
done
for path in 'apps/{db-manager,dns-manager,file-manager}/**/*.go' 'apps/*/go.{mod,sum}' 'pkg/*/go.{mod,sum}' 'go.work.sum'; do
  require_path "$root_changes" "$path" 'core trigger'
  require_path "$go_changes" "$path" 'core Go jobs'
done
require_path "$root_changes" 'pkg/appsdk/**/*' 'core trigger'
require_path "$go_changes" 'pkg/appsdk/**/*.go' 'core Go jobs'

printf 'ci module gates tests passed\n'
