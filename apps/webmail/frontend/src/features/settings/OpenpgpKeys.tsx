// OpenPGP key manager.
//
// Phase 7-D1. Lists, generates, imports, and revokes per-mailbox
// OpenPGP keypairs. The browser:
//   - generates the key with openpgpjs (ed25519);
//   - derives an AES-256-GCM wrapping key from the user's passphrase
//     via Argon2id;
//   - encrypts the OpenPGP private armor with that key and uploads
//     only ciphertext + nonce + KDF parameters to the panel.
// The panel never sees the plaintext private key.

import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { type FormEvent, useState } from "react";

import { call, RpcError } from "@/lib/rpc";
import {
  generateAndWrapKey,
  importAndWrapKey,
  type NewKeyOutput,
} from "@/lib/openpgpCrypto";
import type {
  OpenpgpKeyListOut,
  OpenpgpKeyUploadOut,
  OpenpgpKeyWirePayload,
} from "@/lib/types";

interface GenerateDraft {
  name: string;
  email: string;
  passphrase: string;
}

const EMPTY_GENERATE: GenerateDraft = {
  name: "",
  email: "",
  passphrase: "",
};

interface ImportDraft {
  armored: string;
  passphrase: string;
}

const EMPTY_IMPORT: ImportDraft = { armored: "", passphrase: "" };

function formatDate(iso: string | undefined): string {
  if (!iso) return "";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return d.toLocaleDateString();
}

async function uploadKey(payload: NewKeyOutput) {
  return call<OpenpgpKeyUploadOut>("Openpgp/key/upload", {
    key_id: payload.keyID,
    fingerprint_hex: payload.fingerprintHex,
    pubkey_armored: payload.pubkeyArmored,
    private_key_ciphertext_b64: payload.privateKeyCiphertextB64,
    private_key_nonce_b64: payload.privateKeyNonceB64,
    kdf_params: payload.kdfParams,
  });
}

function statusFor(k: OpenpgpKeyWirePayload): {
  label: string;
  tone: "ok" | "bad";
} {
  if (k.revoked_at) return { label: "revoked", tone: "bad" };
  return { label: "active", tone: "ok" };
}

export function OpenpgpKeys() {
  const qc = useQueryClient();
  const keys = useQuery({
    queryKey: ["openpgp-keys"],
    queryFn: async () => {
      const res = await call<OpenpgpKeyListOut>("Openpgp/key/list");
      return res?.keys ?? [];
    },
  });

  const [generateDraft, setGenerateDraft] =
    useState<GenerateDraft>(EMPTY_GENERATE);
  const [importDraft, setImportDraft] = useState<ImportDraft>(EMPTY_IMPORT);
  const [error, setError] = useState<string | null>(null);
  const [uploadPending, setUploadPending] = useState(false);

  const deleteMut = useMutation({
    mutationFn: (id: string) => call("Openpgp/key/delete", { id }),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["openpgp-keys"] }),
  });

  async function onGenerate(e: FormEvent<HTMLFormElement>) {
    e.preventDefault();
    setError(null);
    if (!generateDraft.email || !generateDraft.passphrase) {
      setError("Email and passphrase are required");
      return;
    }
    const draft = { ...generateDraft };
    setGenerateDraft({ ...EMPTY_GENERATE });
    setUploadPending(true);
    try {
      const wrapped = await generateAndWrapKey({
        name: draft.name,
        email: draft.email,
        passphrase: draft.passphrase,
      });
      draft.passphrase = "";
      await uploadKey(wrapped);
      setError(null);
      qc.invalidateQueries({ queryKey: ["openpgp-keys"] });
    } catch (err) {
      setError(errorMessage(err, "Key generation failed"));
    } finally {
      draft.passphrase = "";
      setUploadPending(false);
    }
  }

  async function onImport(e: FormEvent<HTMLFormElement>) {
    e.preventDefault();
    setError(null);
    if (!importDraft.armored || !importDraft.passphrase) {
      setError("Paste the armored private key and enter its passphrase");
      return;
    }
    const draft = { ...importDraft };
    setImportDraft({ ...EMPTY_IMPORT });
    setUploadPending(true);
    try {
      const wrapped = await importAndWrapKey(draft.armored, draft.passphrase);
      draft.passphrase = "";
      await uploadKey(wrapped);
      setError(null);
      qc.invalidateQueries({ queryKey: ["openpgp-keys"] });
    } catch (err) {
      setError(errorMessage(err, "Import failed"));
    } finally {
      draft.passphrase = "";
      setUploadPending(false);
    }
  }

  return (
    <section className="space-y-6">
      <h2 className="text-lg font-semibold">OpenPGP keys</h2>
      <p className="max-w-2xl text-sm text-muted-foreground">
        OpenPGP keys are generated and unlocked entirely in your browser. The
        server only stores the encrypted private bundle plus the
        Argon2id-derived parameters; it cannot decrypt the key without your
        passphrase.
      </p>

      {keys.isLoading && (
        <p className="text-sm text-muted-foreground">Loading keys…</p>
      )}
      {keys.error && (
        <p className="text-sm text-destructive">Failed to load keys.</p>
      )}

      {!!keys.data?.length && (
        <ul className="space-y-2">
          {keys.data.map((k) => {
            const s = statusFor(k);
            return (
              <li
                key={k.id}
                className="flex items-start justify-between gap-3 rounded-lg border border-border bg-card p-3 text-sm"
              >
                <div className="min-w-0">
                  <div className="font-medium">
                    Key ID {k.key_id.toUpperCase()}
                  </div>
                  <div className="break-all text-xs text-muted-foreground">
                    fp: <code>{k.fingerprint_hex}</code>
                  </div>
                  <div className="text-xs text-muted-foreground">
                    Created {formatDate(k.created_at)}
                  </div>
                </div>
                <div className="flex shrink-0 flex-col items-end gap-2">
                  <span
                    className={
                      s.tone === "ok"
                        ? "rounded bg-emerald-100 px-2 py-0.5 text-xs text-emerald-900 dark:bg-emerald-900/40 dark:text-emerald-200"
                        : "rounded bg-red-100 px-2 py-0.5 text-xs text-red-900 dark:bg-red-900/40 dark:text-red-200"
                    }
                  >
                    {s.label}
                  </span>
                  {!k.revoked_at && (
                    <button
                      type="button"
                      className="rounded-md border border-border px-2 py-0.5 text-xs transition hover:bg-muted"
                      disabled={deleteMut.isPending}
                      onClick={() => {
                        if (
                          window.confirm(
                            "Revoke this OpenPGP key? You cannot decrypt past messages with it after revocation.",
                          )
                        ) {
                          deleteMut.mutate(k.id);
                        }
                      }}
                    >
                      Revoke
                    </button>
                  )}
                </div>
              </li>
            );
          })}
        </ul>
      )}

      {keys.data?.length === 0 && !keys.isLoading && (
        <p className="text-sm text-muted-foreground">No keys yet.</p>
      )}

      {error && <p className="text-sm text-destructive">{error}</p>}

      <form
        onSubmit={onGenerate}
        className="max-w-md space-y-2 rounded-lg border border-border bg-card p-3"
      >
        <h3 className="text-sm font-semibold">Generate new key</h3>
        <input
          placeholder="Display name"
          value={generateDraft.name}
          onChange={(e) =>
            setGenerateDraft((d) => ({ ...d, name: e.target.value }))
          }
          className="block w-full rounded-lg border border-input bg-background px-3 py-2 text-sm outline-none transition focus:border-ring focus:ring-2 focus:ring-ring/30"
        />
        <input
          placeholder="email@example.org"
          value={generateDraft.email}
          onChange={(e) =>
            setGenerateDraft((d) => ({ ...d, email: e.target.value }))
          }
          className="block w-full rounded-lg border border-input bg-background px-3 py-2 text-sm outline-none transition focus:border-ring focus:ring-2 focus:ring-ring/30"
        />
        <input
          type="password"
          autoComplete="new-password"
          placeholder="Passphrase"
          value={generateDraft.passphrase}
          onChange={(e) =>
            setGenerateDraft((d) => ({ ...d, passphrase: e.target.value }))
          }
          className="block w-full rounded-lg border border-input bg-background px-3 py-2 text-sm outline-none transition focus:border-ring focus:ring-2 focus:ring-ring/30"
        />
        <button
          type="submit"
          disabled={uploadPending}
          className="rounded-lg bg-primary px-4 py-2 text-sm font-medium text-primary-foreground shadow-sm transition hover:bg-primary/90 disabled:opacity-50"
        >
          {uploadPending ? "Generating…" : "Generate"}
        </button>
      </form>

      <form
        onSubmit={onImport}
        className="max-w-md space-y-2 rounded-lg border border-border bg-card p-3"
      >
        <h3 className="text-sm font-semibold">Import existing key</h3>
        <textarea
          rows={6}
          placeholder="-----BEGIN PGP PRIVATE KEY BLOCK-----"
          value={importDraft.armored}
          onChange={(e) =>
            setImportDraft((d) => ({ ...d, armored: e.target.value }))
          }
          className="block w-full rounded-lg border border-input bg-background px-3 py-2 font-mono text-xs outline-none transition focus:border-ring focus:ring-2 focus:ring-ring/30"
        />
        <input
          type="password"
          autoComplete="off"
          placeholder="Passphrase"
          value={importDraft.passphrase}
          onChange={(e) =>
            setImportDraft((d) => ({ ...d, passphrase: e.target.value }))
          }
          className="block w-full rounded-lg border border-input bg-background px-3 py-2 text-sm outline-none transition focus:border-ring focus:ring-2 focus:ring-ring/30"
        />
        <button
          type="submit"
          disabled={uploadPending}
          className="rounded-lg bg-primary px-4 py-2 text-sm font-medium text-primary-foreground shadow-sm transition hover:bg-primary/90 disabled:opacity-50"
        >
          {uploadPending ? "Importing…" : "Import"}
        </button>
      </form>
    </section>
  );
}

function errorMessage(err: unknown, fallback: string): string {
  if (err instanceof RpcError) {
    return err.detail;
  }
  if (err instanceof Error) {
    return err.message.split("\n", 1)[0] || fallback;
  }
  return fallback;
}
