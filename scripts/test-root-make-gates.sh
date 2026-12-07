#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
TEMP_ROOT="${TMPDIR:-/tmp}"
TEMP_ROOT="${TEMP_ROOT%/}"

failures=0
fail() {
  printf '%s\n' "$1" >&2
  failures=$((failures + 1))
}

for target in fmt-check vet lint sec vuln test; do
  output="$(make --no-print-directory -C "$ROOT_DIR" -n "$target")"
  if [[ "$output" != *"deploy/combined"* ]]; then
    fail "$target does not cover deploy/combined"
  fi
done

# The desktop apps embed frontend/dist, so the Go tools cannot load their root
# package before a frontend build. `embed-stub` writes a placeholder, which is
# what lets sec and vuln analyse `./...` -- entry point included -- rather than
# skipping main.go.
for target in sec vuln; do
  output="$(make --no-print-directory -C "$ROOT_DIR" -n "$target")"
  if [[ "$output" != *"frontend/dist/index.html"* ]]; then
    fail "$target does not stub the embedded frontend before loading the desktop apps"
  fi
done

for app in db-manager dns-manager file-manager; do
  output="$(make --no-print-directory -C "$ROOT_DIR/apps/$app" -n vet)"
  if [[ "$output" != *"frontend/dist/index.html"* ]]; then
    fail "$app vet does not stub the embedded frontend"
  fi
done

output="$(make --no-print-directory -C "$ROOT_DIR" -n sec)"
if [[ "$output" != *"gosec\" -quiet -exclude=G104 -exclude-dir=frontend ./..."* ]]; then
  fail "sec does not analyze the embedded desktop entry points"
fi

output="$(make --no-print-directory -C "$ROOT_DIR" -n vuln)"
if [[ "$output" != *"govulncheck\" ./..."* ]]; then
  fail "vuln does not scan the whole embedded desktop packages"
fi

for app in db-manager dns-manager file-manager; do
  output="$(make --no-print-directory -C "$ROOT_DIR/apps/$app" -n vet)"
  if [[ "$output" != *"go vet ./..."* ]]; then
    fail "$app vet does not cover every package"
  fi

  output="$(make --no-print-directory -C "$ROOT_DIR/apps/$app" -n lint)"
  if [[ "$output" != *"./appinit"* ]]; then
    fail "$app lint does not cover appinit"
  fi

  output="$(make --no-print-directory -C "$ROOT_DIR/apps/$app" -n test)"
  if [[ "$output" != *"./appinit"* ]]; then
    fail "$app test does not cover appinit"
  fi
done

for app in db-manager dns-manager file-manager _template; do
  app_dir="$ROOT_DIR/apps/$app"
  module="$(awk '$1 == "module" {print $2}' "$app_dir/go.mod")"
  output="$(make --no-print-directory -C "$app_dir" -n build-web APP_NAME=custom-name VERSION=test-version)"
  if [[ "$output" != *"bin/custom-name"* || "$output" != *"$module/internal/api.Version=test-version"* ]]; then
    fail "$app changes its version symbol when the output binary is renamed"
  fi
done

for ci_file in \
  apps/db-manager/.gitlab-ci.yml \
  apps/dns-manager/.gitlab-ci.yml \
  apps/file-manager/.gitlab-ci.yml; do
  for expected in \
    "golangci-lint config verify" \
    "golangci-lint run ./appinit ./cmd/... ./internal/..." \
    "go test -v -race -short ./appinit ./cmd/... ./internal/..." \
    "gosec -exclude=G104 -exclude-dir=frontend ./..." \
    "govulncheck ./..." \
    "go vet ./..." \
    "test -e frontend/dist/index.html"; do
    if ! grep -Fq -- "$expected" "$ROOT_DIR/$ci_file"; then
      fail "$ci_file is missing: $expected"
    fi
  done
done

if ! grep -Fq -- "golangci-lint config verify" "$ROOT_DIR/.gitlab-ci.yml"; then
  fail "root pkg-check does not verify the golangci-lint config"
fi
for ci_file in \
  .gitlab-ci.yml \
  apps/db-manager/.gitlab-ci.yml \
  apps/dns-manager/.gitlab-ci.yml \
  apps/file-manager/.gitlab-ci.yml; do
  if grep -Fq -- 'test -z "$(gofmt -l .)"' "$ROOT_DIR/$ci_file"; then
    fail "$ci_file masks gofmt execution failures"
  fi
done

output="$(make --no-print-directory -C "$ROOT_DIR" -n lint)"
if [[ "$output" != *"golangci-lint\" run ./..."* && "$output" != *"golangci-lint run ./..."* ]]; then
  fail "core lint does not cover every package"
fi

# The lint budget lives in .golangci.yml alone. A hardcoded --timeout on a
# call site drifts from it silently, which is how a clean `core` lint came to
# fail on main with "Timeout exceeded" after printing "0 issues".
while IFS= read -r offender; do
  fail "hardcoded golangci-lint --timeout in $offender; set run.timeout in .golangci.yml"
done < <(cd "$ROOT_DIR" && git grep -l -- 'golangci-lint.*run.*--timeout' -- '*Makefile' '*.gitlab-ci.yml' || true)

if ! grep -Eq '^[[:space:]]+timeout: [0-9]+m' "$ROOT_DIR/.golangci.yml"; then
  fail ".golangci.yml does not set run.timeout"
fi

output="$(make --no-print-directory -C "$ROOT_DIR" -n test)"
if [[ "$output" != *"cd core && go test -v -race -short ./..."* ]]; then
  fail "core test does not cover every package"
fi

# `make lint/sec/vuln` must run the linter versions CI runs.
ci_pins=()
for tool in GOLANGCI_LINT GOSEC GOVULNCHECK; do
  want="$(sed -n "s/.*${tool}_VERSION=\([^ ]*\).*/\1/p" "$ROOT_DIR/ci/images/ci-go/Dockerfile")"
  ci_pins+=("$want")
  for makefile in Makefile core/Makefile; do
    got="$(sed -n "s/^${tool}_VERSION *:= *\([^ ]*\).*/\1/p" "$ROOT_DIR/$makefile")"
    if [[ -z "$want" || "$got" != "$want" ]]; then
      fail "$makefile pins $tool ${got:-nothing}, the ci-go image pins ${want:-nothing}"
    fi
  done
done

# The two checks below drive the real toolchain. scripts-test runs on an image
# with make and bash but no Go, so they announce a skip there instead of
# failing; every developer machine and every ci-go job still runs them.
if ! command -v gofmt >/dev/null 2>&1; then
  printf 'skipping the gofmt-failure check: no Go toolchain on PATH\n'
else
missing_file="$TEMP_ROOT/phpanel-missing-gofmt-input-$$.go"
if output="$(make --no-print-directory -C "$ROOT_DIR" -s fmt-check GO_MODULES="$missing_file" 2>&1)"; then
  fail "fmt-check succeeds when gofmt fails"
elif [[ "$output" != *"$missing_file"* ]]; then
  fail "fmt-check hides the gofmt failure"
fi
fi

custom_go_bin="$TEMP_ROOT/phpanel custom go bin $$"
output="$(GOBIN="$custom_go_bin" make --no-print-directory -C "$ROOT_DIR" -n sec vuln)"
for tool in gosec govulncheck; do
  if [[ "$output" != *"\"$custom_go_bin/$tool\""* ]]; then
    fail "$tool does not safely honor go env GOBIN"
  fi
done

if ! command -v go >/dev/null 2>&1; then
  printf 'skipping the GOPATH-fallback check: no Go toolchain on PATH\n'
else

output="$(GOBIN="$custom_go_bin" make --no-print-directory -C "$ROOT_DIR" -n lint)"
while IFS= read -r line; do
  if [[ ("$line" == *"config verify"* || "$line" == *"golangci-lint run"* || "$line" == *"golangci-lint\" run"*) && \
        "$line" == *"golangci-lint"* && "$line" != *"$custom_go_bin/golangci-lint"* ]]; then
    fail "lint does not consistently use go env GOBIN"
    break
  fi
done <<<"$output"

output="$(make --no-print-directory -C "$ROOT_DIR" -n tools)"
for version in "${ci_pins[@]}"; do
  if [[ "$output" != *"@$version"* ]]; then
    fail "tools does not install pinned version $version"
  fi
done

first_go_path="$TEMP_ROOT/phpanel first gopath $$"
second_go_path="$TEMP_ROOT/phpanel-second-gopath-$$"
output="$(GOBIN= GOPATH="$first_go_path:$second_go_path" make --no-print-directory -C "$ROOT_DIR" -n sec)"
if [[ "$output" != *"\"$first_go_path/bin/gosec\""* ]]; then
  fail "gosec does not use the first GOPATH entry when GOBIN is empty"
fi
fi

if ((failures > 0)); then
  exit 1
fi

printf 'root Make gate tests passed\n'
