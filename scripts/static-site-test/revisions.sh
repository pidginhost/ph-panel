#!/usr/bin/env bash
# The switch for earlier versions on a new account: off, on, going back, an
# incomplete version, and off again.
set -euo pipefail
. /fixture/lib.sh
[[ "$PHCTL_TEST_SWITCH" == 1 ]] || fail 'this scenario needs a node and a panel with the switch'
odd=$'odd <b>\'na\xc3\xafve\'.html'
# build NAME makes the next build: the start page, a script with a hash in its
# name and the page "changes" differ from the build before, nothing else does.
build() {
    rm -rf dist/assets
    mkdir -p dist/assets
    { printf '%s ' "$1"; head -c 15000 /dev/urandom | base64 -w0; } >dist/index.html
    printf 'script %s' "$1" >"dist/assets/app-$(printf '%s' "$1" | sha256sum | cut -c1-8).js"
    head -c 6000 /dev/urandom >dist/changes.bin
    cp -a dist "build-$1"
}
publish() {
    build "$1"
    site deploy dist --note "$1" >"$1.json"
    jq -er 'select(.state == "active") | .id' "$1.json"
}
releases_of() { site releases | jq -c "$@"; }
is_live() { releases_of --arg v "$1" 'any(.[]; .live and .id == $v)' | grep -qx true || fail "$1 is not live"; }

mkdir dist
printf 'about us' >dist/about.html
printf 'to be deleted' >dist/gone.html
printf 'odd' >"dist/$odd"
head -c 3000000 /dev/urandom >dist/blob

echo '=== A. A new account: off'
revisions GET
echo "GET: $answer"
expect 200 '.available and (.enabled | not) and .keep == 0'
v1="$(publish v1)"
v2="$(publish v2)"
confirmed
serves build-v2
echo "Confirmed: $answer"
# With no version kept, bytes has only the script held an hour for open pages.
assets_of() { find "$folder/assets" -type f -printf '%s\n' 2>/dev/null | awk '{s += $1} END {print s + 0}'; }
expect 200 '(.enabled | not) and .versions == 0 and .bytes == $assets' --argjson assets "$(assets_of)"
releases_of --arg v "$v2" 'length == 1 and .[0].live and .[0].id == $v' | grep -qx true || fail 'the version before is still offered'
site_text releases | tee releases.txt
[[ "$(wc -l <releases.txt)" == 2 ]] && head -1 releases.txt | grep -Eq '^RELEASE +LIVE +CREATED +SPACE +NOTE$'
if site activate "$v1" >back.json 2>back.log; then fail 'went back to a version that is not kept'; fi
cat back.log
serves build-v2
old_script="$(basename build-v1/assets/*)"
[[ "$(get "assets/$old_script")" == 'script v1' ]] || fail 'an open page lost its script'
hourly_round
[[ -e "$folder/assets" ]] || fail 'the script went before its hour'
touch -d '61 minutes ago' "$folder"/assets/*
hourly_round
if get "assets/$old_script" 2>/dev/null; then fail 'the script stays for ever'; fi
serves build-v2
[[ -z "$(find "$folder/assets" "$folder/revisions" -type f 2>/dev/null)" ]] || fail 'something is left of the version before'
echo "On disk after the hour: $(bytes "$folder") bytes, the build has $(bytes build-v2)."
[[ $(($(bytes "$folder") - $(bytes build-v2))) -lt 100000 ]] || fail 'more than one version on disk'
account revisions | tee state.txt
grep -Eq 'Earlier versions: +off$' state.txt && grep -Eq 'Versions: +0$' state.txt && grep -Eq 'Space: +0 B$' state.txt
site_text deploy dist <<<n 2>&1 | tee question.txt
grep -q 'Replace the live site at' question.txt
if grep -qi rollback question.txt; then fail 'the question still speaks of a rollback'; fi
if site_text revisions 2>refused.txt; then fail 'a site token reads the switch'; fi
cat refused.txt
grep -q "a site token with --deploy-url cannot do this" refused.txt
call "$SITE_TOKEN" PUT "$PANEL_URL/api/account/static-revisions" '{"enabled":true}'
[[ "$code" == 403 ]] || fail "a site token turned it on: $code $answer"
echo 'PASS: A'

echo '=== B. On, three small publishes, back'
revisions PUT '{"enabled":true}'
echo "PUT on: $answer"
expect 200 '.enabled and .keep == 5 and .pending'
confirmed
echo "Confirmed: $answer"
expect 200 '.enabled and .versions == 0'
[[ "$(sql "SELECT count(*) FROM audit_logs WHERE action='service.revisions.on'")" == 1 ]] || fail 'no audit entry'
v3="$(publish v3)"
v4="$(publish v4)"
v5="$(publish v5)"
serves build-v5
site_text releases
releases_of --arg v5 "$v5" --arg v4 "$v4" --arg v3 "$v3" --arg v2 "$v2" \
    'length == 4 and all(.[]; .incomplete == false) and ([.[] | select(.live).id] == [$v5]) and ([.[] | select(.live | not).id] | sort == ([$v4, $v3, $v2] | sort))' | grep -qx true || fail 'the list is not v5, v4, v3 and v2'
for v in v4 v3 v2; do
    changed="$(cat "build-$v/index.html" "build-$v/changes.bin" "build-$v"/assets/* | wc -c)"
    stored="$(site releases | jq --arg v "${!v}" '.[] | select(.id == $v).stored_bytes')"
    echo "$v: $changed bytes changed, stored_bytes $stored"
    [[ "$stored" -ge "$changed" && "$stored" -lt $((changed + 20000)) ]] || fail "$v takes $stored bytes for $changed changed ones"
done
service GET "/accounts/$SERVICE_REF/sites/demo.example.test/releases"
echo "Service API: $answer"
expect 200 'length == 4 and all(.[]; .incomplete == false and (.stored_bytes | type == "number"))'
revisions GET
echo "GET: $answer"
expect 200 '.versions == 3 and .bytes > 60000 and .bytes < 200000'
echo "On disk: $(bytes "$folder") bytes for a build of $(bytes build-v5)."
site activate "$v2" | jq -ce --arg v "$v2" 'select(.live and .id == $v)'
serves build-v2
if get "assets/$(basename build-v3/assets/*)" 2>/dev/null; then fail 'a script of another version than the one before is served'; fi
get "assets/$(basename build-v5/assets/*)" | grep -qx 'script v5' || fail 'an open page of v5 lost its script'
site activate "$v4" | jq -ce --arg v "$v4" 'select(.live and .id == $v)'
serves build-v4
site activate "$v5" >/dev/null
serves build-v5
for n in 6 7 8 9; do declare "v$n=$(publish "v$n")"; done
serves build-v9
releases_of 'length == 6 and all(.[]; .incomplete == false)' | grep -qx true || fail 'not five earlier versions'
releases_of --arg v "$v2" --arg w "$v3" 'any(.[]; .id == $v or .id == $w)' | grep -qx false || fail 'the oldest are still there'
v9_live="$v9"
is_live "$v9_live"
echo 'PASS: B'

echo '=== C. An earlier version whose shared files were changed on the live site'
printf ', edited' >>"$folder/current/about.html"
printf 'edited too' >"$folder/current/$odd"
rm "$folder/current/gone.html"
cp -a "$folder/current/." edited
snapshot() { (cd "$folder/current/" && find . -type f -print0 | sort -z | xargs -0 sha256sum); }
snapshot >before.sum
call "$SITE_TOKEN" POST "$SITE_URL/releases/$v7/activate"
echo "Panel: $code $answer"
expect 422 '.error == "revision_incomplete" and .data.count == 3 and (.data.paths | sort == ["about.html", "gone.html", $odd])' --arg odd "$odd"
service POST "/accounts/$SERVICE_REF/sites/demo.example.test/releases/$v7/activate"
echo "Service API: $code $answer"
expect 422 '.code == "revision_incomplete" and .count == 3 and (.paths | length == 3)'
if site activate "$v7" >c.json 2>c.txt; then fail 'phctl accepted it by itself'; fi
cat c.txt
grep -q "Release $v7 is incomplete: 3 files cannot be brought back as they were." c.txt
grep -Fq '  "about.html"' c.txt && grep -Fq '  "gone.html"' c.txt && grep -Fq '  "odd <b>' c.txt
grep -q 'add --accept-incomplete to accept it' c.txt
snapshot | cmp - before.sum || fail 'the refusal changed the live site'
serves edited
is_live "$v9_live"
site activate "$v7" --accept-incomplete 2>accepted.txt | jq -ce --arg v "$v7" 'select(.live and .id == $v)'
cat accepted.txt
cp -a build-v7 mixed
cp -a edited/about.html "edited/$odd" mixed/
rm mixed/gone.html
serves mixed
if get gone.html 2>/dev/null; then fail 'a missing file is back'; fi
[[ "$(sql "SELECT count(*) FROM audit_logs WHERE details::text LIKE '%accept_incomplete%'")" == 1 ]] || fail 'no audit entry of the acceptance'
site_text releases | tee marked.txt
[[ "$(grep -c '(incomplete)' marked.txt)" -ge 1 ]] || fail 'no version is marked'
# The one that was live when the files were edited has them as they were then.
site activate "$v9_live" >/dev/null 2>v9.txt || { cat v9.txt; fail 'the edited version cannot come back'; }
serves edited
echo 'PASS: C'

if [[ -d /fixture/python ]]; then
    echo '=== H. The client of phclient'
    python /fixture/client_check.py revisions "$v6"
    is_live "$v6"
    # It turned the switch off and on again: no version is left.
    confirmed
    expect 200 '.enabled and .versions == 0'
    echo 'PASS: H'
fi

echo '=== D. Off'
rm -rf build-w?
for n in 1 2 3; do declare "w$n=$(publish "w$n")"; done
revisions GET
expect 200 '.enabled and .versions >= 3 and .bytes > 0'
echo "Before: $answer"
stored="$(jq .bytes <<<"$answer")"
kept="$(site releases | jq -Sc .)"
row="$(sql "SELECT enabled, version, confirmed_version, changed_at FROM static_revisions WHERE account_id='$ACCOUNT_ID'")"
usage="$(bytes "$folder")"
for body in '{"enabled":false}' '{"enabled":false,"delete_versions":false}'; do
    revisions PUT "$body"
    echo "PUT $body: $code $answer"
    expect 422 '.code == "confirmation_required"'
done
call "$FULL_TOKEN" PUT "$PANEL_URL/api/account/static-revisions" '{"enabled":false}'
expect 422 '.error == "confirmation_required"'
sleep 1
[[ "$(site releases | jq -Sc .)" == "$kept" && "$(sql "SELECT enabled, version, confirmed_version, changed_at FROM static_revisions WHERE account_id='$ACCOUNT_ID'")" == "$row" && "$(bytes "$folder")" == "$usage" ]] || fail 'an unconfirmed change did something'
snapshot >before.sum
revisions PUT '{"enabled":false,"delete_versions":true}'
echo "PUT off: $answer"
expect 200 '(.enabled | not) and .keep == 0 and .pending'
confirmed
echo "Confirmed: $answer"
expect 200 '(.enabled | not) and .versions == 0 and .bytes == $assets' --argjson assets "$(assets_of)"
releases_of --arg v "$w3" 'length == 1 and .[0].live and .[0].id == $v' | grep -qx true || fail 'versions are left in the list'
[[ -z "$(find "$folder/revisions" -type f 2>/dev/null)" ]] || fail 'versions are left on disk'
freed=$((usage - $(bytes "$folder")))
echo "Freed $freed bytes on disk, the versions took $stored."
[[ "$freed" -ge $((stored * 9 / 10)) ]] || fail 'their space is not free'
snapshot | cmp - before.sum || fail 'the live site changed'
serves build-w3
if site activate "$w2" 2>/dev/null; then fail 'a deleted version came back'; fi
serves build-w3

echo '--- The same with phctl, while the node is down'
account revisions on | tee on.txt
grep -q "Earlier versions are on for service $SERVICE_ID, up to 5 per site." on.txt
confirmed
w4="$(publish w4)"
w5="$(publish w5)"
account revisions
node_stop
account revisions off <<<n 2>&1 | tee off.txt
revisions GET
expect 200 '.enabled and .versions == null and .bytes == null'
account revisions off --force | tee off.txt
grep -q "Earlier versions are off for service $SERVICE_ID." off.txt
grep -q 'The hosting server has not confirmed this yet. Any kept versions are removed once it does.' off.txt
account revisions | tee down.txt
grep -Eq 'Versions: +unknown' down.txt && grep -q 'choice not confirmed yet' down.txt
[[ -n "$(find "$folder/revisions" -name '*.manifest')" ]] || fail 'nothing was there to remove'
node_start worker.test
confirmed
[[ -z "$(find "$folder/revisions" -type f 2>/dev/null)" ]] || fail 'versions are left on disk'
account revisions
serves build-w5
is_live "$w5"
echo 'PASS: D'
echo "PASS: earlier versions off, on, back, incomplete and off again (last versions $w4 $w5)"
