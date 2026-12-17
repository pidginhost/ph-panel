# Developer access

Accounts have no SSH, SFTP or FTP login, and tenant users get a `nologin`
shell. Developers work through the panel and its HTTPS API instead. This
page lists what works today. Interactive access, such as a shell, a browser
terminal or SFTP, is not available; it is deferred work on the
[roadmap](https://github.com/pidginhost/ph-panel/blob/main/ROADMAP.md).

| Task | How |
|---|---|
| Upload a build from CI | Write an archive with an API token, then extract it. See below. |
| Publish a static site with versions and rollback | [Static sites](static-sites.md) deploys, with a token limited to one site. |
| Deploy from a git repository | **Git Version Control**: clone over HTTPS, pull, deploy. |
| Edit, upload and unpack files by hand | The file manager. |
| Work with databases | The database manager, or the `db:read` and `db:write` API scopes. |
| Run a command on a schedule | Cron jobs run as the account. |

Every route is listed in the [API Reference](api-reference.md) with the
token scopes it accepts.

## Deploy over HTTPS with an API token

On the account panel's **API tokens** page, create a token with only the
`files:write` scope, the CI runner's public addresses as its allowed IPs,
and an expiry. A request from any other address is refused. Store the
token in a masked CI secret named `FILES_TOKEN`. `files:write` can change
any file in the account's home, including scripts the web server runs, so
keep the allowed IPs as narrow as the runner allows.

The example uses Bash, curl, jq, od and tr. Set `PANEL` to the HTTPS account
origin, for example `https://panel.example.com`. File paths are relative
to the account's home directory. The script uploads the archive, extracts
it into the document root and deletes it even if extraction fails. Run
one deploy at a time per destination. Two extractions can overwrite each
other.

```bash
#!/usr/bin/env bash
set -euo pipefail
: "${PANEL:?}" "${FILES_TOKEN:?}"
[[ "$PANEL" =~ ^https://[a-zA-Z0-9.-]+(:[0-9]+)?$ ]]
archive="${1:?pass a .tar.gz, .tgz or .zip archive}"
target="${2:-public_html}"
# Give each job its own archive and preserve the format extension.
id=$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')
case "$archive" in
  *.zip) upload="deploy-$id.zip" ;;
  *.tar.gz|*.tgz) upload="deploy-$id.tar.gz" ;;
  *) echo 'unsupported archive type' >&2; exit 1 ;;
esac

request() {
  printf 'Authorization: Bearer %s\n' "$FILES_TOKEN" |
    curl -q -fsS --connect-timeout 10 --max-time 330 --header @- "$@" |
    jq -es 'length == 1 and .[0].data.success == true' >/dev/null
}
api="$PANEL/api/account/agent-files"
extract=$(jq -cn --arg path "$upload" --arg dest "$target" \
  '{archive_path: $path, destination: $dest}')
cleanup() {
  request -H 'Content-Type: application/json' \
    -d "{\"path\":\"$upload\"}" "$api/delete" || {
      echo "Could not delete $upload" >&2
      exit 1
    }
}
request -H 'Content-Type: application/octet-stream' --data-binary "@$archive" \
  "$api/write?path=$upload"
trap cleanup EXIT
request -H 'Content-Type: application/json' -d "$extract" "$api/extract"
```

Keep shell tracing off so the token does not reach the job log. Pass the
archive and, optionally, the folder to extract into, for example
`./deploy.sh build.tar.gz public_html`.

What to expect:

- Archives can be ZIP or gzip-compressed tar. Use relative entry names.
  The server rejects absolute paths, symbolic links and paths that resolve
  outside the destination or to the destination itself. List the contents
  of the build directory without a top-level `./` entry.
- Extraction writes over files with the same name and leaves every other
  file in place. Files removed from the build stay on the site until you
  delete them.
- Visitors can see a mix of old and new files while the archive extracts.
  A static site deploy switches versions at once.
- The panel must pass the upload to the server within 30 seconds, and the
  extraction within 5 minutes. Behind the documented HTTPS proxy a request
  body is capped at 100 MiB. Split larger uploads or deploy from git.
- Uploads count against the account's disk quota.

## Deploy from git

**Git Version Control** clones a repository over HTTPS, pulls it, and
deploys it by checking the files out into a folder of the account. It
runs as the account user. Credentials in the URL are refused, so only
public repositories work, and repository hooks do not run. There is no
build step: commit built files, or build in CI and use the HTTPS deploy
above. Through the API, pull and deploy need the `*` scope.

## Databases

The database manager browses tables, runs SQL and imports or exports dumps
in the browser. A token with `db:read` lists databases and exports dumps;
`db:write` also runs SQL, imports dumps and manages databases and users.

## Not available

- SSH, SFTP and FTP logins.
- An interactive shell or a browser terminal.
- Running composer, wp-cli or other tools on demand from the panel. A cron
  job can run them on a schedule as the account, without showing output in
  the panel.
