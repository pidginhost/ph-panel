#!/usr/bin/env bash
set -euo pipefail
. /fixture/lib.sh
# With the switch for earlier versions on, a version stays until five others
# replaced it. A node or a panel from before it keeps the version before.
if [[ "$PHCTL_TEST_SWITCH" == 1 ]]; then
    revisions GET
    expect 200 '.available and (.enabled | not) and .keep == 0'
    revisions PUT '{"enabled":true}'
    expect 200 '.enabled and .pending and .keep == 5'
    confirmed
    echo 'Turned on earlier versions before the first deployment.'
fi
if [[ "${PHCTL_TEST_CONCURRENT:-0}" == 1 ]]; then
    # Keep credentials, build directories, release IDs and probes independent.
    export -n SITE_TOKEN SECOND_TOKEN
    for folder in alice bob; do
        mkdir "$folder"
        printf 'spa = true\n' >"$folder/pidgin.toml"
        dd if=/dev/urandom of="$folder/blob" bs=1048576 count=9 status=none
    done
    for version in first delta; do
        printf 'alice-%s' "$version" >alice/index.html
        printf 'bob-%s' "$version" >bob/index.html
        (export SITE_TOKEN; site deploy alice --note "$version" >"alice-$version.json") &
        a=$!
        (export SITE_TOKEN="$SECOND_TOKEN" DEPLOY_URL="$SECOND_URL"; site deploy bob --note "$version" >"bob-$version.json") &
        b=$!
        wait "$a"
        wait "$b"
        for folder in alice bob; do
            host=demo.example.test
            if [[ "$folder" == bob ]]; then host=other.example.test; fi
            jq -e '.state == "active"' "$folder-$version.json" >/dev/null
            for _ in {1..100}; do
                if curl -fsS -H "Host: $host" http://127.0.0.1/ | cmp -s - "$folder/index.html"; then break; fi
                sleep .1
            done
            curl -fsS -H "Host: $host" http://127.0.0.1/ | cmp - "$folder/index.html"
            curl -fsS -H "Host: $host" http://127.0.0.1/blob | cmp - "$folder/blob"
        done
    done
    echo 'PASS: concurrent initial and incremental publishes for two customers'
    exit 0
fi
if [[ "$PHCTL_TEST_STATIC_NODE" == 1 ]]; then
    curl -sS -H 'Host: demo.example.test' -o placeholder.html -w '%{http_code}' http://127.0.0.1/ | grep -qx 404
    grep -q 'Nothing has been published' placeholder.html
    echo 'Verified the placeholder before the first deployment.'
fi
mkdir dist
printf 'first' > dist/index.html
printf 'spa = true\n' > dist/pidgin.toml
printf 'asset' > dist/app.js
mib=9
if [[ "${PHCTL_TEST_LARGE:-0}" == 1 ]]; then
    mib=1024
    if [[ "${PHCTL_TEST_MANAGED:-0}" == 1 ]]; then mib=990; fi
fi
dd if=/dev/urandom of=dist/blob bs=1048576 count="$mib" status=none
site deploy dist --note first > first.json
first="$(jq -er 'select(.state=="active") | .id' first.json)"
site status "$first" | jq -e --arg v "$first" '.state=="active" and .id==$v'
check '' first
check app.js asset
if [[ "$PHCTL_TEST_STATIC_NODE" == 1 ]]; then
    curl -sS -H 'Host: www.demo.example.test' -o /dev/null -w '%{http_code} %{redirect_url}' 'http://127.0.0.1/a?b=1' |
        grep -Fxq '301 http://demo.example.test/a?b=1'
    echo 'Verified the canonical redirect with its path and query.'
fi
curl -fsS -H 'Host: demo.example.test' http://127.0.0.1/blob | cmp - dist/blob
echo "The served $mib MiB asset matches the build."
check deep/link first
printf 'second' > dist/index.html
tar czf next.tar.gz -C dist index.html app.js
site deploy next.tar.gz --note second > second.json
second="$(jq -er 'select(.state=="active") | .id' second.json)"
[[ "$first" != "$second" ]]
check '' second
site releases | jq -e --arg v "$second" 'length==2 and any(.[]; .live and .id==$v)'
site activate "$first" | jq -e --arg v "$first" '.live and .id==$v'
check '' first
check deep/link first
printf 'delta' > dist/index.html
mv dist/app.js /tmp/old-app.js
if [[ "${PHCTL_TEST_MANAGED:-0}" == 1 ]]; then
    (
        requests=0
        while [[ ! -e /tmp/delta-complete ]]; do
            page="$(curl -fsS --max-time 4 -H 'Host: demo.example.test' http://127.0.0.1/)"
            [[ "$page" == first || "$page" == delta ]] || exit 1
            requests=$((requests+1))
            # Leave room under the static zone's 30 requests/s per IP.
            sleep 0.05
        done
        [[ "$requests" -gt 0 ]]
        echo "$requests requests during managed update returned old or new content."
    ) &
    monitor=$!
fi
site deploy dist --note delta > delta.json
if [[ -n "${monitor:-}" ]]; then
    touch /tmp/delta-complete
    if ! wait "$monitor"; then
        find /tmp -path '*/domlogs/alice/*error.log' -exec tail -8 {} \; >&2
        exit 1
    fi
fi
delta="$(jq -er 'select(.state=="active") | .id' delta.json)"
[[ "$delta" != "$first" ]]
check '' delta
check deep/link delta
verify_pair() {
    local want=2
    if [[ "$PHCTL_TEST_SWITCH" == 1 ]]; then want=3; fi
    site releases | jq -e --arg active "$1" --arg previous "$2" --argjson want "$want" \
        'length == $want and any(.[]; .live and .id == $active) and any(.[]; .live == false and .id == $previous) and all(.[]; .incomplete == false)'
}
verify_pair "$delta" "$first"
if [[ "$PHCTL_TEST_SWITCH" == 1 ]]; then
    site releases | jq -e --arg v "$second" 'any(.[]; .id == $v and (.live | not) and .stored_bytes > 0)'
else
    site status "$second" | jq -e '.state == "removed"'
fi
site deploy dist --note identical | jq -e --arg v "$delta" '.unchanged == true and .id == $v and .state == "active"'
verify_pair "$delta" "$first"
echo 'Repeated build kept the live ID and the original rollback.'
code="$(curl -sS -H 'Host: demo.example.test' -o omitted.out -w '%{http_code}' http://127.0.0.1/app.js)"
[[ "$code" == 404 || ( "$code" == 200 && "$(cat omitted.out)" == delta ) ]]
curl -fsS -H 'Host: demo.example.test' http://127.0.0.1/blob | cmp - dist/blob
echo "The incremental release preserved the $mib MiB asset."
site activate "$first" | jq -e --arg v "$first" '.live and .id==$v'
check '' first
check app.js asset
if [[ "${PHCTL_TEST_MANAGED:-0}" == 1 && "$mib" == 990 ]]; then
    dd if=/dev/urandom of=dist/extra bs=1048576 count=40 status=none
    if site deploy dist --note oversize >oversize.json 2>oversize.log; then
        echo 'an oversized build was accepted' >&2
        exit 1
    fi
    grep -q 'quota_exceeded' oversize.log || { cat oversize.log; exit 1; }
    mv dist/extra /tmp/rejected-extra
    check '' first
    verify_pair "$first" "$delta"
    echo 'Rejected 1030 MiB and preserved both releases.'
fi
printf 'spa = [\n' > dist/pidgin.toml
if site deploy dist >bad.json 2>bad.log; then
    echo 'invalid configuration was accepted' >&2
    exit 1
fi
grep -q 'config_invalid' bad.log
check '' first
verify_pair "$first" "$delta"
if [[ "$PHCTL_TEST_SWITCH" != 1 ]]; then
    # An older panel does not have the call, a newer one asks its node.
    revisions GET
    if [[ "$code" != 404 ]]; then
        expect 200 '. == {available:false,enabled:false,keep:0,pending:false,versions:null,bytes:null}'
        revisions PUT '{"enabled":true}'
        expect 409 '.code == "node_unsupported"'
        [[ "$(sql 'SELECT count(*) FROM static_revisions')" == 0 ]]
    else
        expect 404 '.code == "not_found"'
    fi
    account revisions | grep -Eq 'Earlier versions: +not available for this service'
    if account revisions on 2>on.log; then fail 'the switch was turned on'; fi
    grep -q 'its hosting server does not support them' on.log
    if [[ -d /fixture/python ]]; then
        python /fixture/client_check.py unavailable
    fi
    site releases | jq -c '.[] | {live, stored_bytes, incomplete}'
    [[ ! -e "$folder/revisions" && ! -e "$folder/assets" ]]
    echo "The switch is not offered (GET answered $code) and nothing is stored."
fi
echo 'PASS: deploy, update, rollback and rejected version'
