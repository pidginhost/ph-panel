#!/usr/bin/env bash
# Run the published example against the file proxy's response contract.
set -euo pipefail
cd "$(dirname "$0")/.."
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
awk '/^```bash$/ {code=1; next} /^```$/ {code=0} code' docs/book/src/developer-access.md > "$tmp/deploy"
cd "$tmp"
export PATH="$tmp:$PATH" PANEL=https://panel.example.com FILES_TOKEN=unused
target='public_html/a "quoted" folder'
touch build.zip
cat > date <<'STUB'
#!/usr/bin/env bash
echo 123
STUB
cat > curl <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
cat >/dev/null
while [[ $# -gt 1 ]]; do
  if [[ "$1" == -d ]]; then payload="$2"; shift; fi
  shift
done
case "$1" in
  "$PANEL/api/account/agent-files/write?path="*.zip)
    echo "${1##*=}" >> uploads
    if [[ "${fail:-}" == write ]]; then echo '{}'; exit 0; fi ;;
  "$PANEL/api/account/agent-files/extract")
    printf '%s\n' "$payload" >> extracts
    if [[ "${fail:-}" == extract ]]; then exit 22; fi ;;
  "$PANEL/api/account/agent-files/delete")
    jq -er .path <<<"$payload" >> deletes
    if [[ "${fail:-}" == delete ]]; then exit 22; fi ;;
  *) exit 1 ;;
esac
echo '{"data":{"success":true}}'
STUB
chmod +x curl date
bash deploy build.zip "$target"
bash deploy build.zip "$target"
[[ "$(sort -u uploads | wc -l)" -eq 2 ]]
jq -es --arg dest "$target" 'length == 2 and all(.destination == $dest)' extracts >/dev/null
jq -r .archive_path extracts | cmp - uploads
if fail=extract bash deploy build.zip "$target"; then exit 1; fi
cmp uploads deletes
if fail=delete bash deploy build.zip "$target" 2> cleanup-error; then exit 1; fi
grep -Fxq "Could not delete $(tail -1 uploads)" cleanup-error
cmp uploads deletes
if fail=write bash deploy build.zip "$target"; then exit 1; fi
[[ "$(wc -l < extracts)" -eq 4 ]]
