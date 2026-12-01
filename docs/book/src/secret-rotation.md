# Secret rotation runbook

Two long-lived secrets sit at the centre of the panel's security model:

| Secret           | What it protects                                                     |
|------------------|----------------------------------------------------------------------|
| `JWT_SECRET`     | Signs every access + refresh token. Compromise lets an attacker mint sessions for any user. |
| `ENCRYPTION_KEY` | AES-256-GCM key for panel-managed ciphertext such as PKI private keys, provider credentials, webhook secrets, custom SSL keys, backup credentials, CSM HMAC secrets, database cluster credentials, cPanel import secrets, TOTP two-factor secrets, DNS transfer keys, and webmail sealed state. Compromise lets an attacker decrypt everything protected by the panel master key. |

`JWT_SECRET` supports a dual-key rotation window (`JWT_SECRET_PREVIOUS`) so it can be rotated with no forced logout. `ENCRYPTION_KEY` supports the same dual-key window (`ENCRYPTION_KEY_PREVIOUS`): the running panel encrypts new data with the primary key and decrypts with the primary then the previous key, so the key can be swapped with no downtime and no upfront re-encrypt. The offline `phpanelctl rotate-encryption-key` tool still exists for the cases where you want every column physically rewritten under the new key (a confirmed compromise, or before dropping the previous key for good).

The two procedures below are independent. Rotate `JWT_SECRET` more often (quarterly is fine) and `ENCRYPTION_KEY` only when there is a real reason — a suspected compromise, an operator who has left, or a hardware migration. There is no benefit to scheduled `ENCRYPTION_KEY` rotation; the cryptographic primitive does not weaken with time.

---

## Rotating `JWT_SECRET`

### No-downtime procedure (recommended)

The panel signs new tokens with `JWT_SECRET` and verifies incoming tokens against both `JWT_SECRET` and `JWT_SECRET_PREVIOUS`. Setting the old secret as `JWT_SECRET_PREVIOUS` keeps already-issued tokens valid until they expire, so no one is logged out.

1. Generate a new secret (32+ random bytes, base64 or hex):

   ```sh
   openssl rand -base64 48
   ```

2. Edit the panel's environment file (`/etc/phpanel/env` on bare-VM installs). Move the current value to `JWT_SECRET_PREVIOUS` and put the new value in `JWT_SECRET`:

   ```
   JWT_SECRET=<new value>
   JWT_SECRET_PREVIOUS=<old value>
   ```

   `JWT_SECRET_PREVIOUS` must differ from `JWT_SECRET`; the panel refuses to start otherwise.

   On bare-VM installs, also update `JWT_SECRET` in `/etc/phpanel/secrets.env`. Otherwise, rerunning `install.sh` restores the old key. Keep that file mode 0600.

3. Restart the panel. New logins sign with the new secret; existing sessions keep working because their tokens still verify against the previous secret.

   ```sh
   systemctl restart phpanel
   ```

   Update and restart the bare-VM apps as described below so they accept new launch tokens.

4. Wait out the rotation window: at least `JWT_REFRESH_TTL` (default 168h / 7 days), after which every token minted under the old secret has expired.

5. Remove the `JWT_SECRET_PREVIOUS=` line and restart again. The old secret is now fully retired.

### Forced-logout procedure (reactive)

If the old secret has leaked, do **not** keep it valid. Remove `JWT_SECRET_PREVIOUS` if set. Replace `JWT_SECRET` with the new value in the panel environment and, on bare-VM installs, `/etc/phpanel/secrets.env`. Restart the panel, then update and restart the apps as described below. This rejects tokens signed under the leaked secret and logs every operator and account user out. Account users re-enter credentials on their next request.

After a reactive rotation, also expire the suspect operator's session in the panel and force a password reset.

### Update bare-VM apps after either rotation

The file, database and DNS managers read their launch-token signing key from `/etc/phpanel/apps.env`. From a complete deploy bundle, rerun `deploy/bare-vm/install-apps.sh <public-host> [<mail-agent-host>]` with the same hosts and TLS settings as the installation. It copies `JWT_SECRET` from `/etc/phpanel/env` and restarts the apps. Missing binaries or assets for an installed app stop the installer before any changes; restore the bundle and rerun.

If the units already use `EnvironmentFile=/etc/phpanel/apps.env`, you can instead update `JWT_SECRET` in that file and restart `phpanel-file-manager`, `phpanel-db-manager` and `phpanel-dns-manager`. Keep the file owned by root:phpanel with mode 0640. Older units need the installer rerun described below. Webmail does not use this signing key.

### Verify

- Confirm the `WARNING: using default JWT secret` line is **not** in the panel logs (would mean the new value didn't load).
- Sign in once to confirm authentication still works.

### Hosts installed before the apps env file

Earlier `install-apps.sh` releases wrote `JWT_SECRET` inline into `/etc/systemd/system/phpanel-{file-manager,db-manager,dns-manager,webmail}.service`. Those files are world-readable and `systemctl show` prints the value, so any local user on such a host could read the key. Treat that key as exposed. Follow the forced-logout procedure above, including the installer rerun with a complete bundle, to replace the key and remove it from the units. Check that no unit still carries it:

```sh
grep -l JWT_SECRET /etc/systemd/system/phpanel-*.service
```

The command prints nothing on a fixed host.

### When to rotate

- **Routine:** every 90 days is a reasonable cadence for a hosting panel. Add it to a calendar reminder rather than a cron job — an operator still needs to restart the panel, wait out `JWT_REFRESH_TTL`, and remove `JWT_SECRET_PREVIOUS`.
- **Reactive:** immediately if `JWT_SECRET` has plausibly leaked (committed to git, shared in chat, copied to a compromised laptop). After rotation, also expire the suspect operator's user session in the panel and force a password reset.

---

## Rotating `ENCRYPTION_KEY`

### No-downtime procedure (recommended)

The panel accepts a previous key alongside the primary, exactly like `JWT_SECRET`. New data is always encrypted with the primary `ENCRYPTION_KEY`; data written under the previous key is decrypted via the fallback until it is rewritten. This rotates the key with no downtime and no forced re-encrypt.

1. **Generate a new key** (exactly 32 bytes, hex-encoded):

   ```sh
   openssl rand -hex 32
   ```

2. **Set the new key as primary and the current key as previous.** In `/etc/phpanel/panel.env`:

   ```sh
   ENCRYPTION_KEY=<new key from step 1>
   ENCRYPTION_KEY_PREVIOUS=<the key that was ENCRYPTION_KEY until now>
   ```

   The two must differ; the panel refuses to start if they are equal or if either is not valid 32-byte hex.

3. **Restart the panel** (and the webmail service, which reads the same
   `ENCRYPTION_KEY` / `ENCRYPTION_KEY_PREVIOUS` to decrypt IMAP passwords and
   S/MIME key material). From this point new writes use the new key and
   existing rows still decrypt via the previous key.

   ```sh
   systemctl restart phpanel
   ```

4. **Migrate existing rows under the new key.** Either let them rewrite naturally (most encrypted columns are rewritten on the next update), or force a full rewrite with the offline tool below so nothing depends on the previous key. PKI private keys in particular are written only at CA/cert generation, and TOTP secrets only when a user enrols in two-factor auth again, so plan to run the offline tool if you want to drop the previous key promptly.

5. **Drop the previous key** once every row has been rewritten. Remove `ENCRYPTION_KEY_PREVIOUS` from the env and restart. Any row still sealed under the old key becomes unreadable after this point, so do not skip step 4 for columns that are not rewritten on their own.

The offline re-encrypt tool below remains the way to physically rewrite every column — use it in step 4 when you want to retire the previous key without waiting for organic rewrites.

#### Verify

- The panel starts cleanly. A malformed primary or previous key (not 32-byte hex, or the two equal) is rejected at startup, so a clean boot confirms both keys parsed.
- Exercise a feature that reads an encrypted column written before the swap — for example open a provider's node wizard (decrypts `providers.credentials_enc`) or load an alert channel. A successful read confirms the previous-key fallback path.
- Before dropping `ENCRYPTION_KEY_PREVIOUS`, confirm no column still depends on it: run the offline `phpanelctl rotate-encryption-key` (step 4) or otherwise rewrite every row, then remove the previous key and restart.

### Effect

Every column that stores AES-256-GCM ciphertext must be re-encrypted under the new key. The panel ships a `phpanelctl rotate-encryption-key` subcommand that walks every protected column inside a single serializable transaction.

The columns covered are:

| Table             | Column                  | Holds                                   |
|-------------------|-------------------------|------------------------------------------|
| `pki_material`    | `private_key_encrypted` | Root CA + panel-leaf private keys        |
| `providers`       | `credentials_enc`       | Cloud-provider API tokens                |
| `alert_channels`  | `config_enc`            | Webhook URLs + secrets                   |
| `app_connections` | `credentials_enc`       | Per-account app-level credentials        |
| `domains`         | `custom_cert_encrypted` | Tenant-uploaded custom SSL certificate bundles |
| `domains`         | `custom_key_encrypted`  | Tenant-uploaded custom SSL private keys  |
| `csm_agent_secrets` | `webhook_hmac_enc`    | CSM finding webhook HMAC secrets         |
| `csm_agent_secrets` | `verdict_hmac_enc`    | CSM verdict HMAC secrets                 |
| `backup_configs`  | `s3_access_key_enc`     | Backup repository S3 access keys         |
| `backup_configs`  | `s3_secret_key_enc`     | Backup repository S3 secret keys         |
| `backup_configs`  | `repo_passphrase_enc`   | Backup repository passphrases            |
| `webhook_endpoints` | `secret_enc`          | Event webhook signing secrets            |
| `webmail_session` | `imap_password_enc`     | Webmail IMAP session passwords           |
| `webmail_user_smime_cert` | `key_material_ciphertext` | Webmail S/MIME private key material |
| `webmail_scheduled_send` | `mime_body_ciphertext` | Queued webmail message bodies       |
| `webmail_scheduled_send` | `rcpt_envelope_ciphertext` | Queued webmail recipient envelopes |
| `db_clusters`     | `credentials_enc`       | Database cluster replication and superuser credentials |
| `cpanel_migrations` | `source_token_enc`    | Source cPanel API tokens for pending imports |
| `cpanel_migrations` | `credentials_enc`     | Passwords a cPanel import generated, until revealed |
| `users`           | `totp_secret_enc`       | TOTP two-factor secrets                  |
| `dns_cluster_tsig_keys` | `secret_enc`      | DNS primary zone transfer (TSIG) keys    |

If a future migration adds a new encrypted column, it MUST be added to `crypto.RotationPlan()` in the same patch. The rotation tool has no way to discover encrypted columns at runtime; an integration test fails when a `bytea` column named `*_enc`, `*_encrypted`, or `*_ciphertext` is missing from the plan.

### Pre-flight

1. **Take a backup.** This is the one rotation where a botched run is irreversible — losing the old key after a partial rotation makes those rows unreadable forever.

   ```sh
   pg_dump --format=custom --file=phpanel-pre-rotate.dump phpanel
   ```

2. **Stop the panel.** Concurrent panel writes during rotation will be encrypted with the *old* key and will be unreadable after cutover. The rotation tool does not signal the panel — that is the operator's job.

   ```sh
   systemctl stop phpanel
   ```

3. **Generate a new key** (exactly 32 bytes, hex-encoded):

   ```sh
   openssl rand -hex 32
   ```

   Save the new key in your secret store *before* running the rotation. If the rotation succeeds and you then lose the new key, the database is unreadable.

### Procedure

```sh
phpanelctl rotate-encryption-key \
  --old-key "$(awk -F= '/^ENCRYPTION_KEY=/{print $2}' /etc/phpanel/panel.env)" \
  --new-key "<new key from step 3>"
```

The tool will:

- Validate both keys are 64 hex chars.
- Refuse to proceed if `--old-key` does not match the `ENCRYPTION_KEY` env var (defence against accidentally rotating against the wrong database).
- Prompt for confirmation, then open a serializable transaction with `FOR UPDATE` on every protected row.
- Decrypt with the old key, re-encrypt with the new key, write back.
- Print row counts per table, then commit.

If any single decrypt or write fails, the entire transaction rolls back and the database is unchanged.

### Post-rotation

1. **Update the panel's environment file** (`/etc/phpanel/panel.env`):

   ```
   ENCRYPTION_KEY=<new key>
   ```

2. **Start the panel:**

   ```sh
   systemctl start phpanel
   ```

3. **Smoke-test:**

   - Log into the admin UI.
   - Open the Providers list — every provider must load without "decrypt failed" errors.
   - Open Alert Channels — same check for webhook configs.
   - Check the panel's own mTLS — if the CA private key did not rotate cleanly, `phpanelctl info` will fail to load the CA.

4. **Securely destroy the old key** (shred the file or overwrite the secret-store entry). Until you do, both keys could be used to read the database, which defeats the point of rotation.

### Re-running

The rotation is *not* idempotent. Running it twice with the same `(old, new)` pair will fail on the first row because the ciphertext is now encrypted under `new`, not `old`. This is a deliberate "loud failure" — silent re-runs would mask partial-rotation states.

If a rotation fails partway, the transaction rolls back and you can simply re-run with the same arguments. If it succeeded but you forgot to update the env file, the panel will fail to start (every encrypted column will fail to decrypt) — restore the env file with the new key and try again.

### When to rotate

- **Reactive only:** when the key has leaked or an operator with key access has left. There is no time-based reason to rotate this key.
- **Hardware migration:** if you are moving the database to a new host and want to be certain the disk image of the old host carries no useful key.

### What happens if you lose the new key mid-rotation

The transaction either commits (every row uses the new key) or rolls back (every row uses the old key). If the tool reported "Rotation complete" and you then lost the new key, the database is **permanently unreadable**. This is why step 3 ("save the new key first") is non-negotiable. Restore from the pre-rotate backup if it happens.
