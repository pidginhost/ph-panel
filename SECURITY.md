# Security Policy

## Supported Versions

| Version | Supported |
|---------|-----------|
| Latest release | Yes |
| Older releases | No — please upgrade |

The panel holds CA private keys and mints mTLS certs for the fleet. Security bugs are high-priority; expect fast turnaround.

## Reporting a Vulnerability

**Do not open a public GitHub issue for security vulnerabilities.**

Report security issues by email to `support@pidginhost.com` with the subject line `[PHPANEL SECURITY]`, or through GitHub private vulnerability reporting on this repository.

Please include:
- A description of the vulnerability and its potential impact.
- Steps to reproduce or a proof-of-concept (if safe to share).
- Affected version(s).
- Any suggested mitigations you are aware of.

## Responsible Disclosure

- Acknowledgement within **2 business days**.
- Assessment and confirmation within **5 business days**.
- Target fix window: **14 days** for critical issues, **30 days** for others.
- Reporters are credited in the release notes unless they request otherwise.
- Please do not publicly disclose the issue until a fix has shipped.

## Scope

**In scope:** the panel (core) backend, the admin and account frontends, the `phpanelctl` CLI, the PKI/bootstrap flow, the `ControlService` gRPC surface, the write-gate middleware, all `apps/*` servers (db-manager, dns-manager, file-manager, webmail).

**Out of scope:**
- Third-party dependencies — report those upstream.
- Deployments of the panel that you do not own or have explicit permission to test.
- Issues in the `phpanel-server-agent` repo — use that repo's SECURITY.md.

## Cryptographic Assumptions

- The root CA private key and the panel's own leaf private key are stored in `pki_material`, AES-256-GCM encrypted with the hex-encoded `ENCRYPTION_KEY` environment variable. Losing `ENCRYPTION_KEY` is equivalent to losing the CA; plan backups accordingly.
- The root CA is generated once at first panel boot under a Postgres advisory-locked transaction so two concurrent boots cannot race to generate two different CAs.
- Bootstrap tokens are stored as SHA-256 hashes, are single-use, and expire 15 minutes after issue. The plaintext token exists only in the admin's terminal and the agent's pre-bootstrap config.
- The panel's outbound mTLS dial (`agentclient.Dial` with `TLSConfig`) refuses to mix `Insecure: true` with a TLS config. The `ControlService` server (`grpcsrv.NewServer`) refuses TLS configs that don't require + verify client certs.
- Session cookies and JWTs use `JWT_SECRET`. Rotating it invalidates all live sessions — that is intended.
