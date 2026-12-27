#!/usr/bin/env bash
# An account from before the switch: published on an agent that does not know
# it, which is then replaced by one that does.
set -euo pipefail
. /fixture/lib.sh
site_off="$PHCTL_TEST_SITE_OFF"
managed="${PHCTL_TEST_MANAGED:-0}"
publish() {
    printf 'page %s' "$1" >dist/index.html
    head -c 5000 /dev/urandom >dist/changes.bin
    cp -a dist "build-$1"
    site deploy dist --note "$1" | jq -er 'select(.state == "active") | .id'
}
volume_files() { find /test-store -type f -printf '%s %P\n' 2>/dev/null; }
capacity() {
    service POST /capacity '{"limits":{"sites":1,"disk_mb":1024,"bandwidth_mb":1024}}'
}
# The node reports its homes with room for one more plan, and a release volume
# that has 1 GiB left.
storage() {
    sql "UPDATE node_health SET received_at=now(), storage_observed_at=now(), static_storage='[
        {\"roles\":[\"system\",\"homes\",\"uploads\"],\"used_bytes\":1073741824,\"available_bytes\":3221225472,\"used_inodes\":10,\"free_inodes\":1000000},
        {\"roles\":[\"releases\"],\"used_bytes\":3221225472,\"available_bytes\":1073741824,\"used_inodes\":10,\"free_inodes\":1000000}]'"
}

echo '=== Before the upgrade'
mkdir dist
printf 'about us' >dist/about.html
head -c 3000000 /dev/urandom >dist/blob
v1="$(publish v1)"
v2="$(publish v2)"
serves build-v2
site releases | jq -c '.[] | {id, live, stored_bytes, incomplete}'
site releases | jq -e 'length == 2' >/dev/null
revisions GET
expect 200 '.available == false and .enabled == false'
revisions PUT '{"enabled":true}'
expect 409 '.code == "node_unsupported"'
[[ "$(sql 'SELECT count(*) FROM static_revisions')" == 0 ]] || fail 'a choice was stored'
[[ ! -e "$folder/revisions" ]]
ls -l "$folder"
if [[ "$managed" == 1 ]]; then
    echo "Files on the volume: $(volume_files | wc -l), $(volume_files | awk '{s += $1} END {print s}') bytes."
    [[ "$(volume_files | wc -l)" -gt 0 ]] || fail 'nothing is on the volume'
    storage
    capacity
    echo "Capacity with a nearly full release volume: $code $answer"
    expect 503 '.code == "no_capacity"'
fi
if [[ "$site_off" == 1 ]]; then
    call "$FULL_TOKEN" DELETE "$SITE_URL"
    echo "Turned the site off: $code $answer"
    expect 200 '.data.releases_deleted == false'
    [[ "$(sql 'SELECT count(*) FROM static_sites')" == 0 ]] || fail 'the site is still on'
fi

echo '=== The upgrade'
node_stop
node_start worker.test
if [[ "$site_off" == 0 ]]; then serves build-v2; fi
sleep 1
[[ "$(sql 'SELECT count(*) FROM static_revisions')" == 0 ]] || fail 'a choice was made before the node reported the capability'
sql "UPDATE node_health SET received_at=now(), capabilities=array_append(capabilities, 'static_revisions_v1')"
for _ in {1..100}; do
    if [[ "$(sql 'SELECT count(*) FROM static_revisions')" == 1 ]]; then break; fi
    sleep 0.1
done
echo "First choice: $(sql "SELECT 'enabled ' || enabled || ', version ' || version FROM static_revisions WHERE account_id='$ACCOUNT_ID'")"
confirmed
echo "Confirmed: $answer"
expect 200 '.available and .enabled and .keep == 5 and .versions == 1'
if [[ "$site_off" == 1 ]]; then
    call "$FULL_TOKEN" PUT "$SITE_URL" '{}'
    echo "Turned the site on again: $code $answer"
    [[ "$code" == 200 ]] || fail 'the site cannot be turned on'
else
    serves build-v2
fi
if [[ "$managed" == 1 ]]; then
    [[ -z "$(volume_files)" ]] || fail "left on the volume: $(volume_files)"
    echo 'The release volume holds no file of the account.'
    storage
    capacity
    echo "Capacity with the same volumes: $code $answer"
    expect 200 '.available'
    sql "UPDATE node_health SET static_storage=static_storage - 1, storage_observed_at=now()"
    capacity
    echo "Capacity without a release volume: $code $answer"
    expect 200 '.available'
fi
site releases | jq -c '.[] | {id, live, stored_bytes, incomplete}'
site releases | jq -e --arg v "$v1" 'length == 2 and all(.[]; .incomplete == false) and any(.[]; .id == $v and (.live | not))' >/dev/null || fail 'the rollback is gone'
site activate "$v1" | jq -ce --arg v "$v1" 'select(.live and .id == $v)'
serves build-v1
site activate "$v2" >/dev/null
serves build-v2
v3="$(publish v3)"
serves build-v3
site releases | jq -e --arg v "$v3" 'length == 3 and any(.[]; .live and .id == $v) and all(.[]; .incomplete == false)' >/dev/null || fail 'not three versions'
site activate "$v1" >/dev/null
serves build-v1
if [[ "$managed" == 1 ]]; then [[ -z "$(volume_files)" ]] || fail 'something went to the volume again'; fi
echo 'PASS: an account from before the switch keeps its rollback'
