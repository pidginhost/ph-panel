# Static sites

Build your site on your computer or in CI. Upload the finished pages,
stylesheets, scripts and images as a ZIP or tar.gz archive.
Keep secrets, source code and local configuration out of the archive.

## On a static plan

Each domain starts with an unpublished page. To add another site, add a
domain. To serve the same site under another name, open **Names**. You
can add up to ten names per site. Only sites count against the domain
limit. Choose the canonical name to redirect the others, or serve every
name directly. Removing the canonical alias restores the original domain.

You can add a domain to a static plan while its node is offline. The panel
saves the site and sends its placeholder when the node reconnects. Wait
for the node to come back before publishing.

Set the A and, when available, AAAA records at your DNS provider. Use the
addresses shown on the site, or the addresses your operator supplies for
a load balancer. Check every name before requesting a certificate. If
the site has a **DNS** tab, see [DNS on our servers](#dns-on-our-servers).

Static hosting is already on. Start at step 3 below. To publish from CI,
create a site-scoped token, save it as a masked `SITE_TOKEN` environment
variable and copy the site's deploy URL into `DEPLOY_URL`. Use the URL
from your trusted panel.

```sh
phctl static deploy dist --deploy-url "$DEPLOY_URL" --note "First build"
phctl static releases --deploy-url "$DEPLOY_URL"
phctl static activate "$RELEASE_ID" --deploy-url "$DEPLOY_URL"
```

Set `RELEASE_ID` to a version from the list. Add `--force` for unattended
publishing only after confirming the destination.

## DNS on our servers

Your operator can turn on DNS for a site. The site's page then has a **DNS**
tab, where you edit its records, and names the nameservers to set at your
registrar. Sites without the tab keep their records at your DNS provider.

- The zone starts with the addresses of the domain and of its names inside it.
- A name you add later under **Names** gets no record. Add it in the **DNS**
  tab. A name you remove keeps its records until you delete them.
- The site has no IPv6 (AAAA) record unless your account has a dedicated IPv6
  address.
- No mail records are created.
- You cannot change the records of the panel's own nameserver names, or delete
  a domain whose zone holds them.

## Publish from the panel

1. Open **Domains** and choose a main or addon domain. **Static hosting**
   appears only when the server supports it. Remove installed applications
   and WordPress from this domain first. An installation in a subfolder
   also blocks the switch.
2. Select **Turn on static hosting**. Visitors still see your original site.
   Check the listed parked domains. For each one that should follow the
   site, open **Change website folder** on that domain and select the target
   under **Website to show**.
3. Put `index.html` at the top of the published files. Add an optional version
   note and drop the archive on **Publish a version**. Choosing a file starts
   the upload immediately. Keep this tab open until publishing finishes.
4. Check the live URL. The first successful version moves the domain and
   its linked parked domains to `sites/<domain>/current`. A failed first
   switch restores the previous folder. Later deploys replace the live
   version in the order their uploads finish.

Under **Versions**, choose **Make live** and confirm to roll back both files
and rules. Check the result before deleting another version. Which versions
there are depends on [Keep earlier versions](#earlier-versions).
**Turn off static hosting** restores the original folder. Versions stay in
your account unless you select **Delete all versions**.

## Earlier versions

**Keep earlier versions** is below the list of versions. It is one setting for
all sites of the account, although each site shows it. It is off for a new
account. An account that already had versions when its server began to support
the setting starts with it on.

- **On:** each publish keeps the version it replaces, at most five per site.
  They use the account's disk space. Only the files that changed or were
  deleted since are stored, so the list shows how much each version takes by
  itself. When space runs out during a publish, the oldest are removed first,
  and then those of the account's other sites.
- **Off:** a publish keeps nothing to go back to. Turning the setting off
  deletes the earlier versions of all sites, after a confirmation with their
  number and the space they free. The live versions stay online.

The setting is stored at once. The page shows that it is not confirmed until the
server confirms it. After turning it off, versions are still being deleted
during that time. The API and your billing provider can change the setting also
while the server is down. The page cannot, as **Static hosting** is hidden while the server does not
answer. A suspended account cannot change the setting, and a deletion that was
not finished waits until the account is active again.

When static hosting is off for a site, its page shows neither the versions nor
the setting. Versions you did not delete still use space. Turn on static hosting
to see or delete them.

A version is marked **Incomplete** when files it needs were edited or deleted
outside a publish. **Make live** then changes nothing and lists what is
affected. If you confirm once more, changed files stay as they are now and
missing files are left out. A version without the mark can be refused in the
same way, as the files are only checked when you go back.

Earlier versions are on the same disk as the site and do not replace a backup.

Where the versions are shown without the setting, the server does not support it
yet. It then keeps the live version and one previous version per site.

## Publish changes with phctl

Run `phctl static deploy dist --site docs.example.com` with a complete
build directory. Directory uploads are incremental by default. Use a
scoped CI token and `--deploy-url` for
automated deployments. The first upload to an empty site is a full ZIP.
Later deployments reuse files that match the same path and content on
the live site. A missing file is absent from the next release. A change
to one large file uploads that whole file. Use `--full` to skip the
inventory and upload the entire directory. Archives always upload in full.

When phctl can verify the entire directory matches the live release,
it skips the upload and leaves the versions as they are. Changing only the
note does not create a release. Use `--full` to publish a new copy.

The site stays live during reconstruction. Check the current version before
retrying if the site changed while you uploaded. The complete result must
fit the extraction limits and available disk quota. On a server without
[earlier versions](#earlier-versions) a small upload can still require a full
copy. Keep your own backup.

## Deploy with curl or CI

Turn hosting on first. Under **API tokens**, select **Only one site**, choose
the domain and save the token in a masked CI secret named `SITE_TOKEN`.
The scope is `sites:domain:<id>`. Set `DOMAIN_ID` to the domain UUID from
the domain page URL and `PANEL` to the HTTPS account origin, for example
`https://panel.example.com`. Keep shell tracing off. Use the same origin
throughout and never send the account credential to the upload routes.

Save this as `deploy.sh`. It takes an archive name and requires Bash, curl,
jq and GNU coreutils. It uses 8 MiB slices. Allow space for a temporary copy
of the archive. A successful finish means the server accepted the work.
The script waits for `active` before reporting success.

```bash
#!/usr/bin/env bash
set -euo pipefail
: "${PANEL:?}" "${DOMAIN_ID:?}" "${SITE_TOKEN:?}"
[[ "$PANEL" =~ ^https://[a-zA-Z0-9.-]+(:[0-9]+)?$ ]]
[[ "$DOMAIN_ID" =~ ^[0-9a-f-]{36}$ ]]
archive="${1:?pass the site archive}"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
total="$(wc -c <"$archive" | tr -d ' ')"
((total > 0))
sum="$(sha256sum <"$archive" | cut -d' ' -f1)"
split -b 8388608 "$archive" "$tmp/part-"

request() {
  local credential="$1"
  shift
  printf 'Authorization: Bearer %s\n' "$credential" |
    curl -q -fsS --connect-timeout 10 --max-time 600 --header @- "$@"
}
site="$PANEL/api/account/domains/$DOMAIN_ID/static-site"
opened="$(request "$SITE_TOKEN" -H 'Content-Type: application/json' \
  -d '{"note":"CI build"}' "$site/deploys")"
ticket="$(jq -er '.data.ticket' <<<"$opened")"
path="$(jq -er '.data.upload_url' <<<"$opened")"
[[ "$path" =~ ^/api/static-deploys/[0-9a-f-]{36}$ ]]
upload="$PANEL$path"
jq -e --argjson n "$total" '.data.limits.archive_bytes >= $n' <<<"$opened" >/dev/null

offset=0
for part in "$tmp"/part-*; do
  n="$(wc -c <"$part")"
  end=$((offset+n-1))
  request "$ticket" -X PUT -H 'Content-Type: application/octet-stream' \
    -H "Content-Range: bytes $offset-$end/$total" --data-binary "@$part" \
    "$upload/archive" | jq -e --argjson next "$((end+1))" \
    '.data.received_bytes == $next' >/dev/null
  offset=$((end+1))
done
request "$ticket" -H 'Content-Type: application/json' \
  -d "{\"sha256\":\"$sum\"}" "$upload/finish" >/dev/null
for ((i=0;i<600;i++)); do
  state="$(request "$ticket" "$upload" | jq -e '.data')"
  case "$(jq -r '.state' <<<"$state")" in
    active) jq '{id, state, skipped, notices}' <<<"$state"; exit 0 ;;
    applying) sleep 2 ;;
    *) jq '{id, state, error}' <<<"$state" >&2; exit 1 ;;
  esac
done
echo 'Timed out. Check the domain page before deploying again.' >&2
exit 1
```

For example, after a CI build that writes to `dist/`, run these commands
from the project root. Add `pidgin.toml` to the archive alongside `dist`
if it sets `publish = "dist"`.

```sh
tar -czf site.tar.gz -C dist .
bash deploy.sh site.tar.gz
```

The account API returns the ticket only once. It writes for one hour and
reads status for 24 hours after opening. To recover a lost reply, use
`GET` on the upload URL with the same ticket. Resume at `data.received_bytes`
with the same archive and total. Send the original archive's SHA-256 to
`POST /finish` again if its reply was lost. On HTTP 429 wait for
`Retry-After`. The example above exits on HTTP errors. Start a fresh deploy
if you no longer have the ticket.

The account routes below are relative to
`/api/account/domains/{domainID}/static-site`. With a session or `*` token
you can also set `spa` with `PUT`, switch off with
`DELETE ?delete_releases=false` and delete a kept version with
`DELETE /releases/{id}`.

| Method and path | Result |
|---|---|
| `GET` | Availability, enabled state, settings, limits, live version |
| `POST /deploys` | Ticket and upload URL, optional `note` up to 200 characters |
| `GET /deploys/{id}` | State, notices and error after ticket access ends |
| `GET /releases` | Versions still present on the server |
| `POST /releases/{id}/activate` | Make live. If pending, poll versions until activation ends |

In the list of versions, `stored_bytes` is the space an earlier version takes by
itself, and `incomplete` marks one that lacks files. Making such a version live
answers 422 `revision_incomplete`, with the number of files in `data.count` and
up to 20 names in `data.paths`. Nothing changes. Both can be empty. Send
`{"accept_incomplete": true}` to make it live anyway. The names come from the
site's files: escape them before you show them.

A session or a `*` token can read and change the setting for earlier versions
at `/api/account/static-revisions`. A token for one site cannot. `PUT` takes
`{"enabled": true}` or `{"enabled": false, "delete_versions": true}`. Without
`delete_versions`, turning it off answers 422 `confirmation_required`. A
suspended account gets 403 `account_suspended`, and an account whose server does
not support the setting 409 `node_unsupported`. In the
answer, `pending` is true until the server confirmed the setting, `versions` and
`bytes` are null when the server does not answer, and `available` is false when
it does not support the setting.

A deploy goes from `pending` through `uploading` and `applying` to `active`.
An unused upload can become `expired`. A `failed` deploy reports
`error.code`, `error.message` and, for configuration errors, `error.line`.
Replaced versions become `kept` and deleted ones become `removed`.

## Archive and routing

On dedicated Static nodes, allow 1 GiB plus the account disk limit on the
home volume. A node that supports [earlier versions](#earlier-versions)
needs no other volume. On older agents with managed releases, the release
volume also needs 1 GiB
plus twice the account disk limit and one incoming site, capped at the
smaller of the account limit and 2.25 GiB. This includes 256 MiB for
allocation overhead above the 2 GiB extraction limit. A 15 GiB plan
requires 16 GiB and 33.25 GiB available respectively. Free space is
checked again during deployment. A successful check reserves no space
for concurrent customers. Upgrade the agent before enabling this check
in the panel. Older agents may still require three full account copies.

The defaults are 512 MiB compressed, 2 GiB extracted, 50,000 entries and
16 MiB per slice. Installations can lower these first three limits or allow archives up to 1,100 MiB.
An account can have ten open uploads. See [upload limits](security.md#static-site-deploy-tickets)
for concurrency, timeouts and allowed browser origins.

A single wrapping directory containing `index.html` or `pidgin.toml` is
unwrapped. Hidden entries except `.well-known` and the `__MACOSX` folder
are skipped. Use unique relative paths in UTF-8. Each name can be up to 255 bytes
and a complete path up to 1,024 bytes. Absolute paths, parent traversal,
devices, hard links and symlinks that dangle or escape the version are refused.
PHP files are never served.

Requests try the file, the corresponding `.html` file and the directory.
For a single-page app, turn **Client-side routing** on. Otherwise **Automatic**
falls back to `index.html` when exactly one HTML file was published.
A missing asset still returns 404. Content-hashed assets can also be found
in the preceding version so a page loaded during a deploy can finish loading.
Without routing, the configured 404 page takes priority over the domain error
page and then `404.html`.

## pidgin.toml

Put this optional UTF-8 file at the top of the archive. Every key is optional.
Unknown keys and invalid values stop the deploy. A setting in the file
overrides the panel and stays with the version. The file itself is private.
Top-level `_headers` and `_redirects` files are skipped with a notice.

```toml
publish = "dist"
spa = false
not_found = "404.html"
exclude = ["*.map", "drafts/**"]

[[redirects]]
from = "/old/*"
to = "/articles/:splat"
status = 301

[[headers]]
for = "/*"
values = { X-Frame-Options = "DENY" }
```

- `publish` selects a relative folder. The default is the archive root.
  Keep a single configuration file. A second one inside the selected
  folder fails the deploy. `not_found` names a file relative to that folder.
  Both paths allow letters, digits and `._-~+@` in each segment, up to 512
  characters overall.
- `spa` is a boolean. Omit it to use the panel choice.
- `exclude` accepts up to 100 patterns. A pattern without a slash matches a
  name at any depth. `*` stays within a folder and `**` crosses folders.
- `from` and `for` are case-sensitive paths beginning with `/`. The only
  wildcard is a trailing `/*`, which also matches the parent path.
- The first matching redirect wins before files and panel redirects. Use
  a path or HTTP(S) URL for `to`. Place `:splat` after the host to insert
  the wildcard match. The original query stays unless the target specifies
  one. Avoid self-matches. `status` defaults to 301, with 302, 307 and 308
  also allowed. HTTPS enforcement and ACME challenges take precedence.
- All matching header rules apply, including on errors. Later values replace
  earlier values of the same name. Use printable ASCII. A dollar sign is
  literal. Reserved names are `Connection`, `Content-Encoding`, `Content-Length`,
  `Content-Range`, `Content-Type`, `Date`, `ETag`, `Last-Modified`, `Location`,
  `Server`, `Set-Cookie`, `Trailer`, `Transfer-Encoding`, `Upgrade` and `Vary`.

The file limit is 64 KiB, with up to 500 redirects and 100 header rules,
20 headers per rule and 50 distinct names overall. Allow 512 characters
for `from` or `for` and 2,000 for `to` or a header value. URL lengths count
after percent-encoding. An escaped rule must fit a 4 KiB server line.

## Troubleshooting

| Code | What to check |
|---|---|
| `domain_not_eligible`, `domain_not_found` | Choose an existing main or addon domain in your account. |
| `domain_has_app`, `static_site_enabled` | Remove the installed application before enabling hosting, or turn hosting off before installing an app or changing the folder. |
| `static_site_disabled`, `site_removed` | Check the domain and enable static hosting before opening another deploy. |
| `invalid_spa_mode`, `invalid_note` | Use `auto`, `on` or `off` and keep notes within 200 characters. |
| `invalid_request_body`, `request_body_too_large` | Send a small JSON object with the expected keys. |
| `account_suspended`, `cancelled` | Check account status and whether the opening token was revoked. |
| `invalid_ticket`, `ticket_expired`, `deploy_not_found` | Verify the deploy ID and credential. Open another deploy if necessary. |
| `too_many_open_deploys` | Finish outstanding uploads or wait for expiry. |
| `upload_busy`, `too_many_uploads`, `rate limit exceeded` | Wait before retrying. Keep slices sequential. |
| `invalid_content_range`, `archive_range_length_mismatch`, `archive_range_gap`, `archive_total_mismatch`, `upload_incomplete` | Check the accepted offset, inclusive end, body length and total. |
| `archive_too_large`, `slice_too_large`, `slice_too_slow`, `limit_exceeded` | Check current limits. Try smaller slices on slow connections. |
| `upload_lost`, `archive_upload_failed` | Check status. Open a new deploy if the server lost the upload. |
| `invalid_sha256`, `checksum_mismatch`, `already_finished` | Send the 64 hexadecimal digits of the complete archive's hash. Never change it after finish. |
| `bad_archive`, `missing_index` | Check format, paths, links and published `index.html`. |
| `config_invalid`, `rules_rejected` | Inspect the line and message. Correct the settings and deploy again. |
| `quota_exceeded`, `path_conflict` | Free disk space or check for conflicting files under `sites/<domain>`. Earlier versions are removed by themselves when space is short. |
| `revision_incomplete` | Check the listed files. Make the version live anyway or publish the site again. |
| `confirmation_required` | Confirm that the earlier versions of all sites are deleted. |
| `deploy_running`, `activation_running` | Wait for the operation to finish. |
| `release_live`, `release_linked`, `release_missing` | Refresh versions. Switch to another version before deleting the one in use. |
| `node_unsupported`, `node_unavailable`, `node_unreachable`, `vhost_not_confirmed` | Check server support and availability with the operator. Verify the live version before retrying. |
| `deploy_refused`, `static_site_lookup_failed`, `static_site_update_failed`, `internal_error` | Check the message. Give the operator the domain and deploy ID, keeping the ticket private. |
