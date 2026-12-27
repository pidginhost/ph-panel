# Service API

Use this API from the billing backend. Customers use the portal or phctl. See the [operator guide](operator-guide.md#connect-a-billing-system) to register a client. Only the accounts created by that client are visible to it.

## Examples

Use a disposable installation. The last examples revoke credentials and permanently remove data. Set `PH_SERVICE_KEY` from your secret store, disable shell tracing, and keep it out of build logs. Use opaque customer and service identifiers of 1 to 64 ASCII letters, digits, underscores or hyphens. Substitute the corresponding IDs from earlier responses for `DEPLOY`, `RELEASE` and `TOKEN_ID`.

```bash
base=https://panel.example.org/api/service/v1
billing() {
    printf 'Authorization: Bearer %s\n' "$PH_SERVICE_KEY" |
        curl --silent --show-error --fail-with-body -H @- \
          -H 'Content-Type: application/json' -H 'X-On-Behalf-Of: user42' "$@"
}
```

Successful reads return JSON. A 201 response contains a newly issued credential or ticket. A 204 response has no body. After a 202 account response, poll the account until `operation` is null. The worker retries until the node confirms. A new request can supersede an earlier one, except a removal. States are `provisioning`, `active`, `suspended`, `removing` and `removed`.

### `GET /plans`

Direct integrations receive the default plan followed by the additional static plans their owner granted. Each entry contains `id`, `name`, `default` and `limits` (sites, disk_mb and bandwidth_mb). Reseller integrations receive an empty array.

### `POST /capacity`

Check availability before issuing an invoice and again before payment.
Send the same `limits` and optional `plan_id` as account creation.
For an upgrade also send the existing account's `ref`. The client must
have a single allocated Static node. A new subscription needs a spare
account slot. An upgrade reuses its own slot on that node.

```bash
billing -X POST "$base/capacity" -d '{"limits":{"sites":5,"disk_mb":512,"bandwidth_mb":10240}}'
```

At 95% or more of usable bytes or inodes on any node volume, new orders
and new account creation return 503 with `no_capacity`. Existing account
references remain usable. Manual expansion takes effect on the next
healthy storage reading without waiting for alert evaluation.

Only HTTP 200 with `{"available":true}` confirms availability. The node
must report current storage for homes, uploads and system. Leave 1 GiB
free per volume and space for one live tree on homes. A node whose agent
does not report `static_revisions_v1` also needs a dedicated release volume
with space for three trees. Other nodes need none, and one that is still
configured is ignored, also when orders are paused. Missing or stale telemetry and insufficient
space return 503. An unknown reference returns 404. Invalid limits or
ungranted plans return 422. This check creates no account and reserves
no capacity. Keep the final placement and agent checks in place.

### `GET /nodes`

List the integration's static nodes. A direct provider has one configured node. A reseller uses its current allocation. Use only `addresses` for new DNS records. `former_addresses` lists addresses retired in the last 365 days, including those of removed nodes.

```bash
billing -X GET "$base/nodes"
```

### `PUT /accounts/{ref}`

Create a static account. Direct clients may send a top-level `plan_id` from `GET /plans` alongside `owner` and `limits`. Omit it to use the default. The chosen plan sets the ceiling. Repeating the same owner returns the existing account and keeps its limits. A different owner gives `owner_mismatch`. Keep the same reference on timeout.

Starting in 1.7.0, an integration may include a private top-level `contact` object when creating an account or transferring it to a new owner. For example, use `{"email":"ana@example.org","first_name":"Ana","last_name":"Pop"}`. Supply a single email address (up to 254 bytes). Both names are optional and accept up to 100 characters each. Use opaque IDs for `owner`, `ref` and the audit actor even when sending contacts. A repeated request for the same owner leaves the original contact intact.

Only the managing provider and panel owner can see these details in the account list. They are separate from sign-in, password recovery and the service API response. Multiple accounts may share an address. Older panels reject the new field. Upgrade the receiver before enabling it.

```bash
billing -X PUT "$base/accounts/order-42" --data '{"owner":"user42","limits":{"sites":2,"disk_mb":512,"bandwidth_mb":10240}}'
```

### `GET /accounts/{ref}`

Direct clients also receive `plan_id` on live accounts and `default_plan_id` for their integration. Read `ref`, `state`, `operation`, `suspension`, `limits`, `usage` and `node`. An absent IP is null. A request can still be pending while the account reports active.

The optional `traffic` array contains up to 12 UTC calendar months, newest first.
For example, one entry might be `{"month":"2026-12","bytes":123,"sites":{"app.example":90}}`.
Only the current month can have a `sites` object. Its keys are active site
domains, with attached aliases grouped under their primary site. The total
also covers removed domains, older two-column logs and other unattributed
traffic. Missing history means no exact snapshot is available. Use the
integer MiB usage field for legacy accounts.

```bash
billing -X GET "$base/accounts/order-42"
```

### `PUT /accounts/{ref}/limits`

Pass a direct `plan_id` alongside the three numbers to switch the plan and its limits together. Omitting it keeps the current plan. Replace all three positive limits within the direct provider's static plan limits or the reseller's allocation. A zero ceiling on the panel means unlimited. Lowering a cap preserves existing data. The account cannot add sites or open deployments while over quota. Raising bandwidth may lift a traffic suspension.

```bash
billing -X PUT "$base/accounts/order-42/limits" --data '{"sites":3,"disk_mb":1024,"bandwidth_mb":20480}'
```

### `POST /accounts/{ref}/suspend`

Apply the billing hold. Repeat safely.

```bash
billing -X POST "$base/accounts/order-42/suspend"
```

### `POST /accounts/{ref}/activate`

Release the billing hold. A separate owner, reseller, bandwidth or maintenance suspension still takes precedence.

```bash
billing -X POST "$base/accounts/order-42/activate"
```

### `GET /accounts/{ref}/revisions`

Read whether the account keeps earlier versions of its sites. The setting covers all of them.

```bash
billing -X GET "$base/accounts/order-42/revisions"
```

The answer has these fields:

| Field | Meaning |
| --- | --- |
| `available` | The account's node supports the setting. When false, nothing can be changed. |
| `enabled` | The stored choice |
| `keep` | Versions kept per site: 5 when enabled, otherwise 0 |
| `pending` | The node has not confirmed the choice yet. After turning it off, versions are still being removed. |
| `versions`, `bytes` | Number and size of the earlier versions of all sites. Null when the node does not answer. |

### `PUT /accounts/{ref}/revisions`

Send `{"enabled":true}` to keep earlier versions. They use the account's disk limit. Turning this off deletes them and requires `"delete_versions":true`. Without it the answer is 422 `confirmation_required` and nothing changes. Repeating the stored choice is safe. The answer has the same fields as the read and does not wait for the node. A node that is down applies the choice once it is back.

```bash
billing -X PUT "$base/accounts/order-42/revisions" --data '{"enabled":false,"delete_versions":true}'
```

### `GET /accounts/{ref}/sites`

List sites, aliases and available release and certificate information.

```bash
billing -X GET "$base/accounts/order-42/sites"
```

### `PUT /accounts/{ref}/sites/{domain}`

Create or update a site. Send `{}` to keep existing settings. `spa` accepts `auto`, `on` or `off`. Select the domain or a registered alias in `canonical`. An empty string clears the selection.

```bash
billing -X PUT "$base/accounts/order-42/sites/demo.example.org" --data '{"spa":"auto","canonical":"demo.example.org"}'
```

### `GET /accounts/{ref}/sites/{domain}`

Read one site by its primary domain.

```bash
billing -X GET "$base/accounts/order-42/sites/demo.example.org"
```

### `PUT /accounts/{ref}/sites/{domain}/names/{name}`

Add an alias. Repeating the same alias on this site is safe.

```bash
billing -X PUT "$base/accounts/order-42/sites/demo.example.org/names/www.demo.example.org"
```

### `POST /accounts/{ref}/sites/{domain}/inventory`

Request the current build inventory with an empty body before an incremental
publish. Requires an active account and a compatible node. The response is
private to this site. Never cache or log it. The `phd1` format uses a
`base` release UUID and `hashes`, a base64 string containing concatenated
32-byte SHA-256 digests of each relative path, a NUL byte and the file bytes.
Both strings are empty before the first publish. When `complete` is true,
the digest list covers all files, including `pidgin.toml` if present.
Clients must treat an incomplete inventory as a hint for individual files
and proceed with the normal deployment. This call leaves the live site
unchanged and issues no upload ticket.

```sh
billing -X POST "$base/accounts/order-42/sites/demo.example.org/inventory"
```

### `POST /accounts/{ref}/sites/{domain}/deploys`

Open a single deployment. Use the actual archive size and lowercase SHA-256. Store the returned ticket privately and upload to `upload_url` following the [upload protocol](static-sites.md#deploy-with-curl-or-ci). Each POST creates a new ticket.

```bash
billing -X POST "$base/accounts/order-42/sites/demo.example.org/deploys" --data '{"size":123,"sha256":"0000000000000000000000000000000000000000000000000000000000000000","note":"Preview"}'
```

### `GET /accounts/{ref}/sites/{domain}/deploys`

List deployments before retrying an ambiguous POST.

```bash
billing -X GET "$base/accounts/order-42/sites/demo.example.org/deploys"
```

### `GET /accounts/{ref}/sites/{domain}/deploys/{id}`

Read the state, bytes received, notices and error for one deployment.

```bash
billing -X GET "$base/accounts/order-42/sites/demo.example.org/deploys/$DEPLOY"
```

### `GET /accounts/{ref}/sites/{domain}/releases`

List versions and identify the live one. `stored_bytes` is the space an earlier version takes by itself. `incomplete` marks one that lacks some of its files.

```bash
billing -X GET "$base/accounts/order-42/sites/demo.example.org/releases"
```

### `POST /accounts/{ref}/sites/{domain}/releases/{id}/activate`

Activate an existing version. Poll the list after 202 or a lost response. A version that lacks files is refused with 422 `revision_incomplete`, the number of files in `count` and up to 20 of them in `paths`. Nothing changes. `count` can be 0 and `paths` empty. Repeat the call with `{"accept_incomplete":true}` to activate it anyway. Changed files then stay as they are now and missing files stay out.

```bash
billing -X POST "$base/accounts/order-42/sites/demo.example.org/releases/$RELEASE/activate"
```

### `POST /accounts/{ref}/sites/{domain}/tokens`

Create a token scoped to this site, with a future RFC3339 expiry. Record `token` and `deploy_url` privately. The value is returned once. Each call issues a separate token.

```bash
billing -X POST "$base/accounts/order-42/sites/demo.example.org/tokens" --data '{"name":"build","expires_at":"2030-01-01T00:00:00Z"}'
```

### `GET /accounts/{ref}/sites/{domain}/tokens`

List token metadata.

```bash
billing -X GET "$base/accounts/order-42/sites/demo.example.org/tokens"
```

### `DELETE /accounts/{ref}/sites/{domain}/tokens/{id}`

Revoke a token. If `token_not_found` is returned, check that the correct site was selected.

```bash
billing -X DELETE "$base/accounts/order-42/sites/demo.example.org/tokens/$TOKEN_ID"
```

### `DELETE /accounts/{ref}/sites/{domain}/releases/{id}`

Remove an unused version. Confirm that it is absent in the list after a lost response.

```bash
billing -X DELETE "$base/accounts/order-42/sites/demo.example.org/releases/$RELEASE"
```

### `DELETE /accounts/{ref}/sites/{domain}/names/{name}`

Detach the alias. Read the site to confirm its remaining names.

```bash
billing -X DELETE "$base/accounts/order-42/sites/demo.example.org/names/www.demo.example.org"
```

### `POST /accounts/{ref}/transfer`

Move the account to a different customer. This revokes all CI tokens and cancels open tickets. An unchanged owner leaves both intact. On an ownership change, send the recipient's contact alongside the new owner or omit it to clear the old contact. Wait for active deployments and resolve conflicting parent or child names first.

```bash
billing -X POST "$base/accounts/order-42/transfer" --data '{"owner":"user84"}'
```

### `DELETE /accounts/{ref}/sites/{domain}`

Remove the site. Repeating a removal of a missing site returns 204.

```bash
billing -X DELETE "$base/accounts/order-42/sites/demo.example.org"
```

### `DELETE /accounts/{ref}`

Permanently remove the account and its data. Poll until `removed`. The record stays readable for 30 days. The reference stays reserved forever.

```bash
billing -X DELETE "$base/accounts/order-42"
```

## Errors and retries

Errors include `code` and `message`. Preserve the reference across retries. A 404 `account_not_found` on a known route means this client cannot see that account. A 404 `not_found` means the path is unknown. Never close a service on that response.

| HTTP | Codes and action |
| --- | --- |
| 400, 405 | Fix `invalid_json` or `method_not_allowed`. Send a single JSON object up to 64 KiB. |
| 401, 403 | Check the source IP, credential and expiry for `invalid_credential`. Resolve `client_paused` or `account_suspended` before writing. |
| 404 | Check identifiers for `domain_not_found`, `site_name_not_found`, `deploy_not_found`, `release_missing` or `token_not_found`. |
| 409 | Resolve `ref_used`, `owner_mismatch`, `domain_taken`, `domain_overlap`, `site_limit`, `node_unsupported`, `static_site_disabled`, `release_live` or `release_linked`. Wait and re-read on `deploy_running`, `activation_running` or `too_many_open_deploys`. |
| 413, 422 | Correct `invalid_contact`, `plan_not_assignable`, `archive_too_large`, `invalid_size`, `invalid_sha256`, `invalid_note`, `invalid_name`, `invalid_expiry`, `invalid_on_behalf_of`, `invalid_limits`, `invalid_identifier`, `invalid_domain_name`, `reserved_domain_name`, `public_suffix`, `domain_name_too_long`, `invalid_spa_mode`, `invalid_canonical_name`, `too_many_names` or `domain_not_eligible`. Confirm the change on `confirmation_required` or `revision_incomplete`. Inspect the file and line when a version is refused. |
| 429 | Honor Retry-After for `rate_limit` and `removal_limit`. Defaults are 1,200 requests per minute per client, 30 authentication failures per minute per address, and 20 account or 100 site removals per rolling hour. |
| 500, 502, 503 | Read state before retrying `internal_error`, `vhost_not_confirmed`, `auth_unavailable`, `busy`, `no_capacity`, `node_unavailable`, `reseller_unavailable` or `account_url_unavailable`. Check the panel and agent logs and the public account URL. |

A pending operation can report `busy`, `node_unavailable`, `removal_pending`, `push_failed` or `not_confirmed` in `last_error`. Check node health, outstanding restores and the last confirmed state before intervening.
