#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
tmp="$(mktemp -d)"
on_exit() {
  local rc=$?
  if [[ $rc -ne 0 ]]; then
    echo "--- diagnostic: test-collect-release-evidence failed (rc=$rc, line=${BASH_LINENO[0]}) ---" >&2
    for f in "$tmp"/missing.out "$tmp"/missing.err "$tmp"/complete.out "$tmp"/complete.err "$tmp"/failure.err "$tmp"/failure/summary.tsv "$tmp"/skip.err "$tmp"/skip/summary.tsv "$tmp"/live.err "$tmp"/live/summary.tsv; do
      if [[ -e $f ]]; then
        echo "--- ${f##*/} ---" >&2
        sed -n '1,200p' "$f" >&2
      fi
    done
    if [[ -d "$tmp/failure" ]]; then
      for log in "$tmp"/failure/*.log; do
        [[ -e $log ]] || continue
        echo "--- failure/${log##*/} ---" >&2
        sed -n '1,40p' "$log" >&2
      done
    fi
  fi
  rm -rf "$tmp"
}
trap on_exit EXIT

# fake_bin holds host tools and stays on PATH under sudo. fake_go_dir stands
# in for /usr/local/go/bin, which sudo's secure_path drops.
fake_bin="$tmp/bin"
fake_go_dir="$tmp/go/bin"
fake_agent="$tmp/agent"
mkdir -p "$fake_bin" "$fake_go_dir" "$fake_agent/scripts"
cat >"$fake_bin/sudo" <<SH
#!/usr/bin/env bash
if [[ "\$1" == -u ]]; then
  shift 2
fi
exec env PATH="$fake_bin:/usr/bin:/bin" "\$@"
SH
# The fake go prints -v results for the -run selection: a passing test, a
# passing test with a skipped subtest (FAKE_GO_SKIP_RUN), or no test at all
# (FAKE_GO_EMPTY_RUN). It always exits 0, as go test does for skips.
cat >"$fake_go_dir/go" <<'SH'
#!/usr/bin/env bash
run=""
while [[ $# -gt 0 ]]; do
  if [[ "$1" == -run ]]; then
    run="$2"
  fi
  shift
done
if [[ "$run" == "${FAKE_GO_SKIP_RUN:-}" ]]; then
  printf -- '=== RUN   %s\n=== RUN   %s/sub\n    --- SKIP: %s/sub (0.00s)\n--- PASS: %s (0.00s)\nPASS\n' "$run" "$run" "$run" "$run"
elif [[ "$run" == "${FAKE_GO_EMPTY_RUN:-}" ]]; then
  printf 'testing: warning: no tests to run\nPASS\n'
else
  printf -- '=== RUN   %s\n--- PASS: %s (0.00s)\nPASS\n' "$run" "$run"
fi
if [[ "$run" == "${FAKE_GO_PARTIAL_RUN:-}" ]]; then
  printf 'testing: warning: no tests to run\nPASS\nok\texample.com/empty\t0.001s [no tests to run]\n'
fi
if [[ "$run" == "${FAKE_GO_NO_FILES_RUN:-}" ]]; then
  printf '?\texample.com/empty\t[no test files]\n'
fi
exit 0
SH
cat >"$fake_bin/tee" <<'SH'
#!/usr/bin/env bash
/usr/bin/tee "$@" || exit $?
if [[ "${FAKE_TEE_FAIL:-0}" == 1 ]]; then
  exit 1
fi
SH
cat >"$fake_bin/systemctl" <<'SH'
#!/usr/bin/env bash
case "$1" in
  is-enabled|is-active) echo active ;;
esac
exit 0
SH
cat >"$fake_bin/curl" <<'SH'
#!/usr/bin/env bash
case "$*" in
  *phpanel_waf_probe=hello*) printf '200' ;;
  *phpanel_waf_probe=*) printf '403' ;;
  *http_code*) printf '200' ;;
  *) printf '{}\n' ;;
esac
exit 0
SH
mkdir -p "$tmp/home/phsmoke"
cat >"$fake_bin/getent" <<SH
#!/usr/bin/env bash
printf 'phsmoke:x:1001:1001::%s:/usr/sbin/nologin\n' "$tmp/home/phsmoke"
SH
cat >"$fake_bin/findmnt" <<'SH'
#!/usr/bin/env bash
printf 'zfs\n'
SH
cat >"$fake_bin/dd" <<'SH'
#!/usr/bin/env bash
printf 'dd: error writing: Disk quota exceeded\n' >&2
exit 1
SH
cat >"$fake_bin/apt-cache" <<'SH'
#!/usr/bin/env bash
printf 'phpanel-agent:\n  Candidate: 1.0.0\n'
exit 0
SH
cat >"$fake_agent/scripts/smoke-test-mail.sh" <<'SH'
#!/usr/bin/env bash
exit 0
SH
chmod +x "$fake_bin/sudo" "$fake_bin/tee" "$fake_go_dir/go" "$fake_bin/systemctl" "$fake_bin/curl" "$fake_bin/apt-cache" \
  "$fake_bin/getent" "$fake_bin/findmnt" "$fake_bin/dd" "$fake_agent/scripts/smoke-test-mail.sh"

# Every collector row must be one the matrix updater requires, in order.
plan_rows="$(PHPANEL_GO_BIN="$fake_go_dir/go" "$ROOT_DIR/scripts/collect-release-evidence.sh" --distro "Ubuntu 26.04" --print-plan |
  awk 'NF >= 2 && ($2 == "run" || $2 == "skip") { print $1 }')"
updater_rows="$(sed -n '/^EXPECTED_CHECKS=(/,/^)/p' "$ROOT_DIR/scripts/update-release-matrix.sh" | sed -e '1d' -e '$d' -e 's/^[[:space:]]*//')"
if [[ "$plan_rows" != "$updater_rows" ]]; then
  echo "collector rows differ from update-release-matrix.sh EXPECTED_CHECKS" >&2
  printf 'collector:\n%s\nupdater:\n%s\n' "$plan_rows" "$updater_rows" >&2
  exit 1
fi

if PHPANEL_GO_BIN="$tmp/missing/go" PHPANEL_TEST_NGINX='' "$ROOT_DIR/scripts/collect-release-evidence.sh" --distro "Ubuntu 26.04" --output "$tmp/no-output" --require-complete-inputs >"$tmp/missing.out" 2>"$tmp/missing.err"; then
  echo "expected incomplete release evidence inputs to fail" >&2
  exit 1
fi
grep -q "bootstrap-mtls: missing env: PHPANEL_BOOTSTRAP_NODE_TOKENS" "$tmp/missing.out"
grep -q "node-ops: missing env: PHPANEL_NODE_OPS_ADMIN_TOKEN PHPANEL_NODE_OPS_ACCOUNT_ID PHPANEL_NODE_OPS_ORPHAN_NODE_ID PHPANEL_NODE_OPS_ORPHAN_TENANT_ID PHPANEL_NODE_OPS_ORPHAN_RESOURCE_TYPE PHPANEL_NODE_OPS_ORPHAN_RESOURCE_ID PHPANEL_NODE_OPS_ADOPT_RESOURCE_TYPE PHPANEL_NODE_OPS_ADOPT_RESOURCE_ID PHPANEL_NODE_OPS_DATABASE_URL" "$tmp/missing.out"
grep -q "backup-s3: missing env: PHPANEL_BACKUP_S3_REPO PHPANEL_BACKUP_S3_RESTIC_PASSWORD PHPANEL_BACKUP_S3_ACCESS_KEY PHPANEL_BACKUP_S3_SECRET_KEY" "$tmp/missing.out"
grep -q "backup-db: missing env: PHPANEL_BACKUP_DB_E2E_ACCOUNT" "$tmp/missing.out"
grep -q "agent-e2e: go toolchain not found at $tmp/missing/go: set PHPANEL_GO_BIN" "$tmp/missing.out"
grep -q "nginx-serving: missing env: PHPANEL_TEST_NGINX" "$tmp/missing.out"
grep -q "waf: missing env: PHPANEL_WAF_URL" "$tmp/missing.out"
grep -q "disk-quota: missing env: PHPANEL_QUOTA_ACCOUNT" "$tmp/missing.out"
grep -q "postgres-provisioner: missing env: PHPANEL_TEST_POSTGRES_PORT PHPANEL_TEST_POSTGRES_PASSWORD" "$tmp/missing.out"
grep -q "cpanel-db-import: missing env: PHPANEL_DB_E2E_TENANT_UID PHPANEL_DB_E2E_TENANT_GID PHPANEL_DB_E2E_DATABASE PHPANEL_DB_E2E_USERNAME PHPANEL_DB_E2E_PASSWORD" "$tmp/missing.out"
test ! -e "$tmp/no-output"

env \
  PHPANEL_BOOTSTRAP_MTLS_CMD=: \
  PHPANEL_TENANT_LIFECYCLE_CMD=: \
  PHPANEL_CONTROL_PLANE_CMD=: \
  PHPANEL_DOMAIN_DNS_SSL_CMD=: \
  PHPANEL_DNS_RECORD_CMD=: \
  PHPANEL_DNS_ZONE_CMD=: \
  PHPANEL_CUSTOM_SSL_CMD=: \
  PHPANEL_DATABASE_APP_CMD=: \
  PHPANEL_FILE_APP_CMD=: \
  PHPANEL_WEB_RUNTIME_CMD=: \
  PHPANEL_RUNTIME_CATALOG_CMD=: \
  PHPANEL_RUNTIME_SWITCH_CMD=: \
  PHPANEL_NODE_OPS_CMD=: \
  PHPANEL_RECONCILER_DRIFT_CMD=: \
  PHPANEL_MIGRATION_ACCOUNT_ID=account-1 \
  PHPANEL_MIGRATION_DEST_NODE_ID=node-2 \
  PHPANEL_SMOKE_MAIL_HOST=mail.example.com \
  PHPANEL_SMOKE_MAILBOX=smoke@example.com \
  PHPANEL_SMOKE_MAIL_PASSWORD=password \
  PHPANEL_MAIL_DNS_DOMAIN=example.com \
  PHPANEL_MAILBOX_USAGE_NODE_ID=node-1 \
  PHPANEL_WEBMAIL_URL=https://webmail.example.com \
  PHPANEL_WEBMAIL_MAILBOX=smoke@example.com \
  PHPANEL_WEBMAIL_PASSWORD=password \
  PHPANEL_BACKUP_S3_REPO=s3:https://s3.example.com/bucket \
  PHPANEL_BACKUP_S3_RESTIC_PASSWORD=restic-password \
  PHPANEL_BACKUP_S3_ACCESS_KEY=access-key \
  PHPANEL_BACKUP_S3_SECRET_KEY=secret-key \
  PHPANEL_BACKUP_DB_E2E_ACCOUNT=phsmoke \
  PHPANEL_TEST_NGINX=/usr/sbin/nginx \
  PHPANEL_TEST_POSTGRES_PORT=55432 \
  PHPANEL_TEST_POSTGRES_PASSWORD=pg-password \
  PHPANEL_DB_E2E_TENANT_UID=1001 \
  PHPANEL_DB_E2E_TENANT_GID=1001 \
  PHPANEL_DB_E2E_DATABASE=bob_wp \
  PHPANEL_DB_E2E_USERNAME=bob_wp \
  PHPANEL_DB_E2E_PASSWORD=db-password \
  PHPANEL_WAF_URL=https://192.0.2.10 \
  PHPANEL_QUOTA_ACCOUNT=phsmoke \
  PHPANEL_UPDATE_ROLLBACK_CMD=: \
  PHPANEL_GO_BIN="$fake_go_dir/go" \
  "$ROOT_DIR/scripts/collect-release-evidence.sh" --distro "Ubuntu 26.04" --require-complete-inputs >"$tmp/complete.out"

grep -q "release evidence required inputs complete" "$tmp/complete.out"

node_a="00000000-0000-0000-0000-000000000101"
node_b="00000000-0000-0000-0000-000000000102"
redaction_out="$tmp/redacted"
env \
  PHPANEL_BOOTSTRAP_NODE_TOKENS="$node_a=token-a $node_b=token-b" \
  PHPANEL_SMOKE_MAIL_HOST=mail.example.com \
  PHPANEL_SMOKE_MAILBOX=smoke@example.com \
  PHPANEL_SMOKE_MAIL_PASSWORD=mail-secret \
  PHPANEL_NODE_OPS_ADMIN_TOKEN=node-token \
  PHPANEL_NODE_OPS_ACCOUNT_ID=00000000-0000-0000-0000-000000000201 \
  PHPANEL_NODE_OPS_ORPHAN_NODE_ID=00000000-0000-0000-0000-000000000202 \
  PHPANEL_NODE_OPS_ORPHAN_TENANT_ID=00000000-0000-0000-0000-000000000203 \
  PHPANEL_NODE_OPS_ORPHAN_RESOURCE_TYPE=domain \
  PHPANEL_NODE_OPS_ORPHAN_RESOURCE_ID=delete.example.com \
  PHPANEL_NODE_OPS_ADOPT_RESOURCE_TYPE=domain \
  PHPANEL_NODE_OPS_ADOPT_RESOURCE_ID=adopt.example.com \
  PHPANEL_NODE_OPS_DATABASE_URL=postgres://secret@example.com/db \
  PHPANEL_MIGRATION_ACCOUNT_ID=00000000-0000-0000-0000-000000000301 \
  PHPANEL_MIGRATION_DEST_NODE_ID=00000000-0000-0000-0000-000000000302 \
  PHPANEL_BACKUP_DB_E2E_ACCOUNT=phsmoke \
  "$ROOT_DIR/scripts/collect-release-evidence.sh" \
    --distro "Ubuntu 26.04" \
    --output "$redaction_out" \
    --dry-run >"$tmp/redacted.out"

grep -q "PHPANEL_BOOTSTRAP_NODE_TOKENS=.*redacted" "$redaction_out/bootstrap-mtls.log"
grep -q "PHPANEL_SMOKE_MAIL_PASSWORD=.*redacted" "$redaction_out/mail-external.log"
grep -q "PHPANEL_NODE_OPS_ADMIN_TOKEN=.*redacted" "$redaction_out/node-ops.log"
grep -q "PHPANEL_NODE_OPS_DATABASE_URL=.*redacted" "$redaction_out/node-ops.log"
grep -q "migrate-account --to-node 00000000-0000-0000-0000-000000000302 --yes 00000000-0000-0000-0000-000000000301" "$redaction_out/migration.log"
grep -q "PHPANEL_BACKUP_DB_E2E=1 PHPANEL_BACKUP_DB_E2E_ACCOUNT=phsmoke" "$redaction_out/backup-db.log"
if grep -R "token-a\\|token-b\\|mail-secret\\|node-token\\|postgres://secret@example.com/db" "$redaction_out"; then
  echo "release evidence logs exposed secret command inputs" >&2
  exit 1
fi

failure_out="$tmp/failure"
if env \
  PATH="$fake_go_dir:$fake_bin:$PATH" \
  AGENT_REPO="$fake_agent" \
  PHPANEL_AGENT_BIN=true \
  PHPANELCTL_BIN=true \
  PHPANEL_BARE_INSTALL_CMD=: \
  PHPANEL_BOOTSTRAP_MTLS_CMD=: \
  PHPANEL_TENANT_LIFECYCLE_CMD=: \
  PHPANEL_CONTROL_PLANE_CMD=: \
  PHPANEL_DOMAIN_DNS_SSL_CMD=: \
  PHPANEL_DNS_RECORD_CMD=: \
  PHPANEL_DNS_ZONE_CMD=: \
  PHPANEL_CUSTOM_SSL_CMD=: \
  PHPANEL_DATABASE_APP_CMD=false \
  PHPANEL_FILE_APP_CMD=: \
  PHPANEL_WEB_RUNTIME_CMD=: \
  PHPANEL_RUNTIME_CATALOG_CMD=: \
  PHPANEL_RUNTIME_SWITCH_CMD=: \
  PHPANEL_NODE_OPS_CMD=: \
  PHPANEL_RECONCILER_DRIFT_CMD=: \
  "$ROOT_DIR/scripts/collect-release-evidence.sh" \
    --distro "Ubuntu 26.04" \
    --output "$failure_out" >"$tmp/failure.out" 2>"$tmp/failure.err"; then
  echo "expected release evidence collector to fail when a row command fails" >&2
  exit 1
fi
grep -q $'\tdatabase-app\tfail\t1\t' "$failure_out/summary.tsv"
grep -q "release evidence completed with 1 failing checks" "$tmp/failure.err"
grep -q "exit_code: 1" "$failure_out/database-app.log"
for check in mail-local cron nsjail io-throttle cgroup-live cpanel-docroot cluster-import-account cluster-import; do
  grep -q $'\t'"$check"$'\tpass\t0\t.*\ttests pass=1 fail=0 skip=0$' "$failure_out/summary.tsv"
  grep -q "PATH=$fake_go_dir:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin .*$fake_go_dir/go test" "$failure_out/$check.log"
done
grep -q "PHPANEL_MIGRATION_E2E=1 .*go test -v ./internal/files -run .*TestExtractCpanelDocrootLandsTenantOwnedE2E" "$failure_out/cpanel-docroot.log"
grep -q "PHPANEL_CLUSTER_IMPORT_E2E=1 .*go test -v ./internal/host " "$failure_out/cluster-import-account.log"
grep -q "PHPANEL_CLUSTER_IMPORT_E2E=1 .*go test -v ./internal/databases " "$failure_out/cluster-import.log"
grep -q "go test -v ./cmd/cgexec ./internal/provisioner/system " "$failure_out/cgroup-live.log"
for check in waf disk-quota postgres-provisioner cpanel-db-import; do
  grep -q $'\t'"$check"$'\tskip\t0\t.*\tmissing env: ' "$failure_out/summary.tsv"
done

skip_out="$tmp/skip"
if env \
  PATH="$fake_go_dir:$fake_bin:$PATH" \
  AGENT_REPO="$fake_agent" \
  PHPANEL_AGENT_BIN=true \
  PHPANELCTL_BIN=true \
  PHPANEL_BARE_INSTALL_CMD=: \
  PHPANEL_BOOTSTRAP_MTLS_CMD=: \
  PHPANEL_TENANT_LIFECYCLE_CMD=: \
  PHPANEL_CONTROL_PLANE_CMD=: \
  PHPANEL_DOMAIN_DNS_SSL_CMD=: \
  PHPANEL_DNS_RECORD_CMD=: \
  PHPANEL_DNS_ZONE_CMD=: \
  PHPANEL_CUSTOM_SSL_CMD=: \
  PHPANEL_DATABASE_APP_CMD=: \
  PHPANEL_FILE_APP_CMD=: \
  PHPANEL_WEB_RUNTIME_CMD=: \
  PHPANEL_RUNTIME_CATALOG_CMD=: \
  PHPANEL_RUNTIME_SWITCH_CMD=: \
  PHPANEL_NODE_OPS_CMD=: \
  PHPANEL_RECONCILER_DRIFT_CMD=: \
  FAKE_GO_SKIP_RUN=TestCronProvisionerLiveE2E \
  FAKE_GO_EMPTY_RUN=TestNsjailIsolationE2E \
  "$ROOT_DIR/scripts/collect-release-evidence.sh" \
    --distro "Ubuntu 26.04" \
    --output "$skip_out" >"$tmp/skip.out" 2>"$tmp/skip.err"; then
  echo "expected a skipped or empty agent e2e run to fail its row" >&2
  exit 1
fi
grep -q "release evidence completed with 2 failing checks" "$tmp/skip.err"
grep -q $'\tcron\tfail\t1\t.*\ttests pass=1 fail=0 skip=1$' "$skip_out/summary.tsv"
grep -q "evidence: 1 skipped" "$skip_out/cron.log"
grep -q $'\tnsjail\tfail\t1\t.*\ttests pass=0 fail=0 skip=0$' "$skip_out/summary.tsv"
grep -q "evidence: no test ran" "$skip_out/nsjail.log"
grep -q $'\tmail-local\tpass\t0\t' "$skip_out/summary.tsv"

live_out="$tmp/live"
env \
  PATH="$fake_go_dir:$fake_bin:$PATH" \
  AGENT_REPO="$fake_agent" \
  PHPANEL_AGENT_BIN=true \
  PHPANELCTL_BIN=true \
  PHPANEL_BARE_INSTALL_CMD=: \
  PHPANEL_BOOTSTRAP_MTLS_CMD=: \
  PHPANEL_TENANT_LIFECYCLE_CMD=: \
  PHPANEL_CONTROL_PLANE_CMD=: \
  PHPANEL_DOMAIN_DNS_SSL_CMD=: \
  PHPANEL_DNS_RECORD_CMD=: \
  PHPANEL_DNS_ZONE_CMD=: \
  PHPANEL_CUSTOM_SSL_CMD=: \
  PHPANEL_DATABASE_APP_CMD=: \
  PHPANEL_FILE_APP_CMD=: \
  PHPANEL_WEB_RUNTIME_CMD=: \
  PHPANEL_RUNTIME_CATALOG_CMD=: \
  PHPANEL_RUNTIME_SWITCH_CMD=: \
  PHPANEL_NODE_OPS_CMD=: \
  PHPANEL_RECONCILER_DRIFT_CMD=: \
  PHPANEL_TEST_NGINX=/usr/sbin/nginx \
  PHPANEL_TEST_POSTGRES_PORT=55432 \
  PHPANEL_TEST_POSTGRES_PASSWORD=pg-secret \
  PHPANEL_DB_E2E_TENANT_UID=1001 \
  PHPANEL_DB_E2E_TENANT_GID=1001 \
  PHPANEL_DB_E2E_DATABASE=bob_wp \
  PHPANEL_DB_E2E_USERNAME=bob_wp \
  PHPANEL_DB_E2E_PASSWORD=db-secret \
  PHPANEL_WAF_URL=https://192.0.2.10 \
  PHPANEL_WAF_HOST_HEADER=waf.example.com \
  PHPANEL_QUOTA_ACCOUNT=phsmoke \
  "$ROOT_DIR/scripts/collect-release-evidence.sh" \
    --distro "Ubuntu 26.04" \
    --output "$live_out" >"$tmp/live.out" 2>"$tmp/live.err"
for check in nginx-serving postgres-provisioner cpanel-db-import; do
  grep -q $'\t'"$check"$'\tpass\t0\t.*\ttests pass=1 fail=0 skip=0$' "$live_out/summary.tsv"
done
grep -q "PHPANEL_TEST_NGINX=/usr/sbin/nginx .*go test -v ./internal/provisioner/web/nginx ./internal/provisioner/ssl " "$live_out/nginx-serving.log"
grep -q "PHPANEL_TEST_POSTGRES_PORT=55432 PHPANEL_TEST_POSTGRES_PASSWORD=.*redacted" "$live_out/postgres-provisioner.log"
grep -q "PHPANEL_DB_E2E=1 PHPANEL_DB_E2E_TENANT_UID=1001 .*PHPANEL_DB_E2E_PASSWORD=.*redacted" "$live_out/cpanel-db-import.log"
grep -q $'\twaf\tpass\t0\t' "$live_out/summary.tsv"
grep -q "waf: attack request returned 403" "$live_out/waf.log"
grep -q $'\tdisk-quota\tpass\t0\t' "$live_out/summary.tsv"
grep -qx "quota_backend: zfs" "$live_out/disk-quota.log"
if grep -R "pg-secret\|db-secret" "$live_out"; then
  echo "release evidence logs exposed e2e database passwords" >&2
  exit 1
fi

run_mock_collector() {
  env PATH="$fake_go_dir:$fake_bin:$PATH" AGENT_REPO="$fake_agent" \
    PHPANEL_AGENT_BIN=true PHPANELCTL_BIN=true PHPANEL_BARE_INSTALL_CMD=: \
    "$@" "$ROOT_DIR/scripts/collect-release-evidence.sh" --distro 'Ubuntu 26.04' \
    --output "$tmp/regression"
}

if run_mock_collector \
  PHPANEL_TEST_NGINX=/usr/sbin/nginx \
  FAKE_GO_PARTIAL_RUN='^(TestAttachCgroupLive|TestDeprovisionKillsCgroupProcessesBeforeTeardown)$' \
  FAKE_GO_NO_FILES_RUN='^(TestSymlinkGuardWithLiveNginx|TestTLSProtectedDirectoriesWithLiveNginx)$' \
  >"$tmp/partial.out" 2>"$tmp/partial.err"; then
  echo 'expected partially empty e2e suites to fail their rows' >&2
  exit 1
fi
for check in cgroup-live nginx-serving; do
  grep -q $'\t'"$check"$'\tfail\t' "$tmp/regression/summary.tsv"
done

if run_mock_collector FAKE_TEE_FAIL=1 >"$tmp/tee.out" 2>"$tmp/tee.err"; then
  echo 'expected evidence capture failure to fail the collector' >&2
  exit 1
fi
grep -q $'\tmail-local\tfail\t' "$tmp/regression/summary.tsv"

printf 'release evidence collector tests passed\n'
