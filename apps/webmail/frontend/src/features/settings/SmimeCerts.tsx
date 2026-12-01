// S/MIME certificate manager.
//
// Phase 7-C4. Lists, uploads, and revokes user-side PKCS#12 signing
// bundles via the Smime/cert/{list,upload,delete} JMAP-shape RPCs.
// The PKCS#12 file is read into a base64 string client-side; the
// passphrase is held in component state only and is wiped (set to
// empty) on submit so it does not linger in the React state tree
// across query refetches.

import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useId, useState, type ChangeEvent, type FormEvent } from "react";
import { call, RpcError } from "@/lib/rpc";
import type {
  SmimeCertListOut,
  SmimeCertUploadOut,
  SmimeCertMetadataPayload,
} from "@/lib/types";

interface UploadDraft {
  file: File | null;
  passphrase: string;
}

const EMPTY_UPLOAD: UploadDraft = { file: null, passphrase: "" };

async function fileToBase64(file: File): Promise<string> {
  const buf = await file.arrayBuffer();
  const bytes = new Uint8Array(buf);
  let binary = "";
  for (let i = 0; i < bytes.length; i++) {
    binary += String.fromCharCode(bytes[i] as number);
  }
  return btoa(binary);
}

function formatDate(iso: string | undefined): string {
  if (!iso) return "";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return d.toLocaleDateString();
}

function certStatus(cert: SmimeCertMetadataPayload): {
  label: string;
  tone: "ok" | "warn" | "bad";
} {
  if (cert.revoked_at) {
    return { label: "revoked", tone: "bad" };
  }
  const now = Date.now();
  const notAfter = Date.parse(cert.not_after);
  const notBefore = Date.parse(cert.not_before);
  if (!Number.isNaN(notAfter) && notAfter < now) {
    return { label: "expired", tone: "bad" };
  }
  if (!Number.isNaN(notBefore) && notBefore > now) {
    return { label: "not yet valid", tone: "warn" };
  }
  return { label: "active", tone: "ok" };
}

export function SmimeCerts() {
  const qc = useQueryClient();
  const fileInputID = useId();
  const passphraseInputID = useId();
  const certsQuery = useQuery({
    queryKey: ["smime-certs"],
    queryFn: async () => {
      const res = await call<SmimeCertListOut>("Smime/cert/list");
      return res?.certs ?? [];
    },
  });

  const [draft, setDraft] = useState<UploadDraft>(EMPTY_UPLOAD);
  const [uploadError, setUploadError] = useState<string | null>(null);
  const [uploadPending, setUploadPending] = useState(false);

  const deleteMut = useMutation({
    mutationFn: (id: string) => call("Smime/cert/delete", { id }),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["smime-certs"] }),
  });

  function onFileChange(e: ChangeEvent<HTMLInputElement>) {
    const f = e.target.files?.[0] ?? null;
    setDraft((d) => ({ ...d, file: f }));
    setUploadError(null);
  }

  async function onSubmit(e: FormEvent<HTMLFormElement>) {
    e.preventDefault();
    if (!draft.file) {
      setUploadError("Choose a PKCS#12 file (.p12 / .pfx)");
      return;
    }
    if (!draft.passphrase) {
      setUploadError("Passphrase is required");
      return;
    }
    let base64: string;
    try {
      base64 = await fileToBase64(draft.file);
    } catch {
      setUploadError("Could not read file");
      return;
    }
    const passphrase = draft.passphrase;
    // Scrub the in-state passphrase before the network call returns so
    // it does not linger in the React state tree on success or failure.
    // Do not route this upload through a React Query mutation: mutation
    // variables are retained in the MutationCache while the call is in
    // flight, which would keep the passphrase reachable from devtools.
    setDraft((d) => ({ ...d, passphrase: "" }));
    setUploadPending(true);
    try {
      await call<SmimeCertUploadOut>("Smime/cert/upload", {
        pkcs12_base64: base64,
        passphrase,
      });
      setDraft(EMPTY_UPLOAD);
      setUploadError(null);
      qc.invalidateQueries({ queryKey: ["smime-certs"] });
    } catch (err) {
      if (err instanceof RpcError) {
        setUploadError(err.detail);
      } else {
        setUploadError("Upload failed");
      }
    } finally {
      setUploadPending(false);
    }
  }

  return (
    <section>
      <h2 className="mb-3 text-lg font-semibold">S/MIME certificates</h2>
      <p className="mb-4 max-w-2xl text-sm text-muted-foreground">
        Upload one PKCS#12 bundle (.p12 / .pfx) per signing identity. The
        passphrase only protects the upload step; the panel stores the signing
        bundle encrypted at rest and never returns the private key to the
        browser.
      </p>

      {certsQuery.isLoading && (
        <p className="text-sm text-muted-foreground">Loading certificates…</p>
      )}
      {certsQuery.error && (
        <p className="text-sm text-red-700">Failed to load certificates.</p>
      )}

      {!!certsQuery.data?.length && (
        <ul className="mb-6 space-y-2">
          {certsQuery.data.map((c) => {
            const s = certStatus(c);
            return (
              <li
                key={c.id}
                className="flex items-start justify-between gap-3 rounded border p-3 text-sm"
              >
                <div className="min-w-0">
                  <div className="truncate font-medium">{c.subject_dn}</div>
                  <div className="truncate text-muted-foreground">
                    Issued by {c.issuer_dn}
                  </div>
                  <div className="text-xs text-muted-foreground">
                    Valid {formatDate(c.not_before)} — {formatDate(c.not_after)}
                  </div>
                  <div className="text-xs text-muted-foreground">
                    fp: <code>{c.fingerprint_sha256_hex}</code>
                  </div>
                </div>
                <div className="flex shrink-0 flex-col items-end gap-2">
                  <span
                    className={
                      s.tone === "ok"
                        ? "rounded bg-emerald-100 px-2 py-0.5 text-xs text-emerald-900 dark:bg-emerald-900/40 dark:text-emerald-200"
                        : s.tone === "warn"
                          ? "rounded bg-amber-100 px-2 py-0.5 text-xs text-amber-900 dark:bg-amber-900/40 dark:text-amber-200"
                          : "rounded bg-red-100 px-2 py-0.5 text-xs text-red-900 dark:bg-red-900/40 dark:text-red-200"
                    }
                  >
                    {s.label}
                  </span>
                  {!c.revoked_at && (
                    <button
                      type="button"
                      className="rounded border px-2 py-0.5 text-xs hover:bg-muted"
                      disabled={deleteMut.isPending}
                      onClick={() => {
                        if (
                          window.confirm(
                            "Revoke this certificate? You will not be able to sign new messages with it.",
                          )
                        ) {
                          deleteMut.mutate(c.id);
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

      {certsQuery.data?.length === 0 && !certsQuery.isLoading && (
        <p className="mb-4 text-sm text-muted-foreground">
          No certificates uploaded yet.
        </p>
      )}

      <form
        onSubmit={onSubmit}
        className="max-w-md space-y-2 rounded border p-3"
      >
        <h3 className="text-sm font-semibold">Upload a new certificate</h3>
        <div>
          <label htmlFor={fileInputID} className="block text-xs text-muted-foreground">
            PKCS#12 file (.p12 / .pfx)
          </label>
          <input
            id={fileInputID}
            type="file"
            accept=".p12,.pfx,application/x-pkcs12"
            onChange={onFileChange}
            className="block w-full text-sm"
          />
        </div>
        <div>
          <label
            htmlFor={passphraseInputID}
            className="block text-xs text-muted-foreground"
          >
            Passphrase
          </label>
          <input
            id={passphraseInputID}
            type="password"
            autoComplete="off"
            value={draft.passphrase}
            onChange={(e) =>
              setDraft((d) => ({ ...d, passphrase: e.target.value }))
            }
            className="block w-full rounded border px-2 py-1 text-sm"
          />
        </div>
        {uploadError && <p className="text-sm text-red-700">{uploadError}</p>}
        <button
          type="submit"
          disabled={uploadPending || !draft.file}
          className="rounded bg-primary px-3 py-1 text-sm text-primary-foreground hover:bg-primary/90 disabled:opacity-50"
        >
          {uploadPending ? "Uploading…" : "Upload"}
        </button>
      </form>
    </section>
  );
}
