# Helpers shared by the scripts that run inside the container.
export PHCTL_NO_UPDATE_CHECK=1 HOME=/tmp/no-home
folder=/home/alice/sites/demo.example.test
fail() {
    echo "FAIL: $*" >&2
    exit 1
}
site() {
    /fixture/phctl static --deploy-url "$DEPLOY_URL" --ca-file /tmp/test-ca.pem -o json --timeout 8m --force "$@"
}
# As site, without --force and with phctl's texts.
site_text() {
    /fixture/phctl static --deploy-url "$DEPLOY_URL" --ca-file /tmp/test-ca.pem "$@"
}
# phctl signed in to the client area, which the fixture stands in for.
account() {
    PIDGINHOST_API_URL="$PANEL_URL" PIDGINHOST_API_TOKEN=client-area /fixture/phctl static --ca-file /tmp/test-ca.pem --service "$SERVICE_ID" "$@"
}
check() {
    for _ in {1..30}; do
        if [[ "$(curl -fsS -H 'Host: demo.example.test' "http://127.0.0.1/$1")" == "$2" ]]; then
            echo "nginx /$1 returned $2"
            return
        fi
        sleep 0.1
    done
    fail "expected /$1 to return $2"
}
# call TOKEN METHOD URL [BODY] sets $code and $answer.
call() {
    local body=()
    if [[ $# == 4 ]]; then body=(-H 'Content-Type: application/json' -d "$4"); fi
    code="$(curl -sS --cacert /tmp/test-ca.pem -H "Authorization: Bearer $1" -X "$2" "${body[@]}" -o /tmp/answer -w '%{http_code}' "$3")"
    answer="$(cat /tmp/answer)"
}
# The service API, as the client area calls it.
service() {
    call "$SERVICE_TOKEN" "$1" "$PANEL_URL/api/service/v1$2" "${@:3}"
}
revisions() {
    service "$1" "/accounts/$SERVICE_REF/revisions" "${@:2}"
}
# expect CODE FILTER [jq options] looks at the last answer.
expect() {
    [[ "$code" == "$1" ]] && jq -e "${@:3}" "$2" <<<"$answer" >/dev/null || fail "expected $1 and $2, got $code $answer"
}
# The runner asks the node by itself. Its second try comes after 15 seconds.
confirmed() {
    for _ in {1..600}; do
        revisions GET
        if [[ "$code" == 200 ]] && jq -e '.pending == false' <<<"$answer" >/dev/null; then return; fi
        sleep 0.1
    done
    fail "the node did not confirm the choice: $code $answer"
}
sql() {
    psql -X -q -A -t -v ON_ERROR_STOP=1 static_test -c "$1"
}
# get PATH writes what a visitor receives, also of a name with odd characters.
get() {
    sleep 0.04 # the zone allows 30 requests a second from one address
    curl -fsS --max-time 5 -H 'Host: demo.example.test' "http://127.0.0.1/$(jq -rn --arg p "$1" '$p | split("/") | map(@uri) | join("/")')"
}
# serves DIR: every file of a build is served as it is there.
serves() {
    local path n=0
    for _ in {1..30}; do
        if get '' | cmp -s - "$1/index.html"; then break; fi
        sleep 0.1
    done
    while IFS= read -r -d '' path; do
        path="${path#"$1"/}"
        if [[ "$path" == pidgin.toml ]]; then continue; fi
        get "$path" | cmp - "$1/$path" || fail "/$path is not as in $1"
        n=$((n + 1))
    done < <(find "$1" -type f -print0)
    # As on disk, with nothing beside them.
    diff -r "$1" "$folder/current/" >&2 || fail "the live folder is not $1"
    echo "The served site is exactly $1 ($n files)."
}
bytes() {
    du -s --block-size=1 "$1" | cut -f1
}
ask() {
    rm -f "$2"
    touch "$1"
    for _ in {1..600}; do
        if [[ -e "$2" ]]; then return; fi
        sleep 0.1
    done
    fail "no answer to $1"
}
node_stop() { rm -f /tmp/node-ready; ask /tmp/node-stop /tmp/node-stopped; }
node_start() {
    echo "/usr/local/bin/$1" >/tmp/node-start.new
    mv /tmp/node-start.new /tmp/node-start
    for _ in {1..300}; do
        if [[ -e /tmp/node-ready ]]; then return; fi
        sleep 0.1
    done
    fail 'the node did not start'
}
hourly_round() { ask /tmp/node-prune /tmp/node-pruned; }
python() { PYTHONPATH=/fixture/python/client PYTHONDONTWRITEBYTECODE=1 /fixture/python/bin/python3 "$@"; }
