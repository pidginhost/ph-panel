// Compose screen.
//
// Renders the full composer: signature picker, recipient chips, subject,
// rich-text editor, and attachment drop zone, with a Send / Cancel header.
// On mount we either hydrate an existing draft (when the URL carries a
// `:draftId`), prefill a reply or forward (`?reply=` or `?forward=` with a
// thread id), or prepare a fresh draft id so the autosave hook always has
// a target to update. Panel locality creates the row immediately; agent
// locality mints the UUID client-side and saves it on the first edit.
//
// State flow:
//   - All edit state lives in the compose store. Setters flip `dirty`.
//   - `useDraftSync()` reads the store and debounces `Draft/set { update }`.
//   - Send issues `Email/send` then destroys the draft and navigates away.
//
// React Router ships `useParams`, `useNavigate`, and `useSearchParams`
// from the `react-router` package; there is no `react-router-dom` peer.

import { useEffect, useState } from "react";
import {
  useLocation,
  useNavigate,
  useParams,
  useSearchParams,
} from "react-router";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { call, RpcError, uploadCsrfToken } from "@/lib/rpc";
import { loadDAVLocality } from "@/lib/dav";
import {
  encryptArmored,
  signCleartext,
  unwrapBundle,
  type KdfParams,
} from "@/lib/openpgpCrypto";
import type {
  EmailAttachment,
  OpenpgpKeyListOut,
  OpenpgpKeyWirePayload,
  OpenpgpRingListOut,
  SmimeCertListOut,
  SmimeCertMetadataPayload,
} from "@/lib/types";
import { isCurrentDraft, useCompose, type Attachment, type ComposeState } from "./composeStore";
import { useDraftSync } from "./useDraftSync";
import { hashBlob } from "./hashAttachment";
import { parseDraftMimeString } from "./draftMime";
import { type EmailSendBody, sentCopyMissing } from "./sentCopy";
import { textToHtml } from "./textToHtml";
import { Editor } from "./Editor";
import { RecipientField } from "./RecipientField";
import { AttachmentDropZone } from "./AttachmentDropZone";
import { identitiesQuery, SignaturePicker } from "./SignaturePicker";
import { draftHasContent, TemplatePicker } from "./TemplatePicker";
import { threadQuery } from "@/features/message/threadQuery";
import { forwardDraft, replyDraft, type StartedReply } from "./replyDraft";

interface DraftRow {
  id: string;
  identity_id?: string | null;
  to_addrs?: string[];
  cc_addrs?: string[];
  bcc_addrs?: string[];
  subject?: string;
  body_html?: string;
  body_text?: string;
  attachments?: Attachment[];
  content_version?: number;
}

interface DraftGetBody {
  list?: DraftRow[];
}

interface DraftSetBody {
  created?: Record<string, DraftRow>;
}

interface DraftAgentGetBody {
  draft_id?: string;
  revision?: string;
  mime_body_base64?: string;
  attachment_hashes?: string[];
}

interface UploadResponse {
  blob_id: string;
  filename: string;
  mime: string;
  size: number;
}

function isUploadResponse(value: unknown): value is UploadResponse {
  if (!value || typeof value !== "object") return false;
  const candidate = value as Record<string, unknown>;
  return (
    typeof candidate.blob_id === "string" &&
    typeof candidate.filename === "string" &&
    typeof candidate.mime === "string" &&
    typeof candidate.size === "number"
  );
}

function newDraftID(): string {
  if (
    typeof crypto !== "undefined" &&
    typeof crypto.randomUUID === "function"
  ) {
    return crypto.randomUUID();
  }
  if (
    typeof crypto === "undefined" ||
    typeof crypto.getRandomValues !== "function"
  ) {
    throw new Error("newDraftID: crypto.getRandomValues is not available");
  }
  const bytes = new Uint8Array(16);
  crypto.getRandomValues(bytes);
  bytes[6] = ((bytes[6] ?? 0) & 0x0f) | 0x40;
  bytes[8] = ((bytes[8] ?? 0) & 0x3f) | 0x80;
  const hex = Array.from(bytes, (b) => b.toString(16).padStart(2, "0"));
  return `${hex.slice(0, 4).join("")}-${hex.slice(4, 6).join("")}-${hex
    .slice(6, 8)
    .join("")}-${hex.slice(8, 10).join("")}-${hex.slice(10).join("")}`;
}

function decodeBase64UTF8(encoded: string): string {
  const binary = atob(encoded);
  const bytes = new Uint8Array(binary.length);
  for (let i = 0; i < binary.length; i++) {
    bytes[i] = binary.charCodeAt(i);
  }
  return new TextDecoder().decode(bytes);
}

export default function Compose() {
  const { draftId: routeDraftId } = useParams<{ draftId: string }>();
  const [searchParams] = useSearchParams();
  const location = useLocation();
  const queryClient = useQueryClient();
  const nav = useNavigate();

  const state = useCompose();
  const { flushNow, saveFailed } = useDraftSync();
  const [readyLocation, setReadyLocation] = useState("");
  const [sendError, setSendError] = useState<string | null>(null);
  const [uploadError, setUploadError] = useState<string | null>(null);
  // Files of a forwarded message that are not attached yet.
  const [forward, setForward] = useState<{ instance: symbol; files: EmailAttachment[] } | null>(null);
  const originals = forward?.instance === state.instance ? forward.files : null;
  const smimeCertsQuery = useQuery({
    queryKey: ["smime-certs"],
    queryFn: async () => {
      const res = await call<SmimeCertListOut>("Smime/cert/list");
      return res?.certs ?? [];
    },
    staleTime: 5 * 60_000,
  });
  const canSignSmime = hasActiveSmimeCertForIdentity(
    smimeCertsQuery.data ?? [],
    state.identityId,
  );
  const signSmime = state.signSmime;
  const setSignSmime = state.setSignSmime;

  useEffect(() => {
    if (signSmime && !canSignSmime) {
      setSignSmime(false);
    }
  }, [canSignSmime, signSmime, setSignSmime]);

  useEffect(() => {
    let cancelled = false;
    void (async () => {
      setForward(null);
      setSendError(null);
      setUploadError(null);
      const replyThread = searchParams.get("reply");
      const thread = replyThread ?? searchParams.get("forward");
      let opening = useCompose.getState();
      if (!routeDraftId && thread) {
        if (!(await makeRoomForReply(() => cancelled)) || cancelled) return;
        opening = useCompose.getState();
        const replyKey = location.state?.replyKey;
        if (replyThread && typeof replyKey === "string") {
          const queryKey = ["startedReply", replyKey];
          const started = queryClient.getQueryData<StartedReply>(queryKey);
          queryClient.removeQueries({ queryKey, exact: true });
          if (started) useCompose.setState({ ...started, dirty: true });
        }
        try {
          await fillFromThread(thread, replyThread !== null, () => cancelled || !isCurrentDraft(opening));
        } catch (err) {
          console.warn("load original message failed", err);
          if (!cancelled && isCurrentDraft(opening)) {
            setSendError("Could not load the original message.");
          }
        }
        if (cancelled || !isCurrentDraft(opening)) return;
      }
      if (!routeDraftId && !thread && useCompose.getState().draftId) return;
      let locality: "panel" | "agent" = "panel";
      try {
        locality = await loadDAVLocality();
      } catch (err) {
        console.warn("locality probe failed; defaulting to panel", err);
      }
      if (cancelled || !isCurrentDraft(opening)) return;
      if (routeDraftId) {
        if (locality === "agent") {
          try {
            const body = await call<DraftAgentGetBody>("Draft/get", {
              draft_id: routeDraftId,
            });
            if (cancelled || !isCurrentDraft(opening)) return;
            hydrateAgentDraft(routeDraftId, body);
          } catch (err) {
            console.warn("Draft/get failed", err);
          }
          return;
        }
        try {
          const body = await call<DraftGetBody>("Draft/get", {
            ids: [routeDraftId],
          });
          if (cancelled || !isCurrentDraft(opening)) return;
          const draft = body?.list?.[0];
          if (!draft) return;
          useCompose.getState().reset();
          useCompose.setState({
            draftId: draft.id,
            identityId: draft.identity_id ?? null,
            to: draft.to_addrs ?? [],
            cc: draft.cc_addrs ?? [],
            bcc: draft.bcc_addrs ?? [],
            subject: draft.subject ?? "",
            bodyHtml: draft.body_html || textToHtml(draft.body_text ?? ""),
            bodyText: draft.body_text ?? "",
            attachments: draft.attachments ?? [],
            inReplyTo: "",
            references: [],
            contentVersion: draft.content_version ?? 1,
            dirty: false,
          });
        } catch (err) {
          console.warn("Draft/get failed", err);
        }
        return;
      }
      if (locality === "agent") {
        useCompose.setState({
          draftId: newDraftID(),
          contentVersion: 0,
          revision: "",
          dirty: useCompose.getState().dirty,
        });
        return;
      }
      try {
        const body = await call<DraftSetBody>("Draft/set", {
          create: { tmp: { subject: "" } },
        });
        if (cancelled || !isCurrentDraft(opening)) return;
        const created = body?.created?.tmp;
        if (!created) return;
        useCompose.setState({
          draftId: created.id,
          contentVersion: created.content_version ?? 1,
          dirty: useCompose.getState().dirty,
        });
      } catch (err) {
        console.warn("Draft/set create failed", err);
      }
    })().finally(() => {
      if (!cancelled) setReadyLocation(location.key);
    });
    return () => {
      cancelled = true;
    };
  }, [location.key, routeDraftId, searchParams]);

  // Attaching needs the draft id, so it starts once the composer is ready.
  useEffect(() => {
    if (readyLocation !== location.key || !originals?.length) return;
    const abort = new AbortController();
    const stale = () => abort.signal.aborted || !isCurrentDraft(state);
    void (async () => {
      const remaining = [...state.unattachedOriginals];
      for (const { name, type, download_url } of originals) {
        const filename = name || "attachment";
        let attached = false;
        try {
          const res = await fetch(download_url, {
            credentials: "same-origin",
            signal: abort.signal,
          });
          if (!res.ok) throw new Error(`HTTP ${res.status}`);
          const bytes = await res.blob();
          if (stale()) break;
          attached = await uploadFile(new File([bytes], filename, { type }), abort.signal);
        } catch (err) {
          if (!abort.signal.aborted) {
            console.warn("attach original file failed", err);
          }
        }
        if (stale()) break;
        if (attached) {
          remaining.splice(remaining.indexOf(filename), 1);
          useCompose.setState({ unattachedOriginals: [...remaining] });
        }
      }
      if (abort.signal.aborted) return;
      setForward(null);
    })();
    return () => abort.abort();
  }, [location.key, originals, readyLocation]);

  // makeRoomForReply saves an unfinished message to Drafts and clears the
  // composer. It returns false when the user keeps that message instead.
  async function makeRoomForReply(cancelled: () => boolean): Promise<boolean> {
    const draft = useCompose.getState();
    try {
      await flushNow();
    } catch (err) {
      console.warn("draft flush before reply failed", err);
    }
    if (cancelled() || !isCurrentDraft(draft)) return false;
    const current = useCompose.getState();
    if (
      current.dirty &&
      (draftHasContent() || current.to.length || current.cc.length ||
        current.bcc.length || current.attachments.length) &&
      !window.confirm(
        "Your unfinished message could not be saved. Replace it?",
      )
    ) {
      return false;
    }
    useCompose.getState().reset();
    return true;
  }

  async function fillFromThread(
    threadId: string,
    isReply: boolean,
    isCancelled: () => boolean,
  ): Promise<void> {
    const [{ messages }, identities] = await Promise.all([
      queryClient.ensureQueryData(threadQuery(threadId)),
      queryClient.ensureQueryData(identitiesQuery).catch(() => []),
    ]);
    if (isCancelled()) return;
    const message = messages.at(-1);
    if (!message) throw new Error("the thread has no messages");
    const draft = isReply
      ? replyDraft(message, {
          all: searchParams.has("all"),
          own: identities.map((i) => i.from_email),
        })
      : forwardDraft(message);
    if (!isReply && message.attachments?.length) {
      setForward({ instance: useCompose.getState().instance, files: message.attachments });
      useCompose.setState({
        unattachedOriginals: message.attachments.map(({ name }) => name || "attachment"),
      });
    }
    // Keep what the user wrote in the quick reply or while this loaded.
    useCompose.setState((s) => ({
      ...draft,
      to: [...new Set([...draft.to, ...s.to])],
      cc: [...new Set([...draft.cc, ...s.cc])],
      subject: s.subject || draft.subject,
      bodyHtml: s.bodyHtml + draft.bodyHtml,
      bodyText: s.bodyText + draft.bodyText,
      dirty: true,
    }));
  }

  function hydrateAgentDraft(fallbackDraftId: string, body: DraftAgentGetBody) {
    const mimeBase64 = body.mime_body_base64 ?? "";
    let parsed: ReturnType<typeof parseDraftMimeString>;
    try {
      parsed = parseDraftMimeString(decodeBase64UTF8(mimeBase64));
    } catch (err) {
      console.warn("Draft/get MIME parse failed", err);
      parsed = {
        to: [],
        cc: [],
        bcc: [],
        subject: "",
        bodyText: "",
        bodyHtml: "",
        attachments: [],
      };
    }
    const byHash = new Map(parsed.attachments.map((a) => [a.sha256, a]));
    const hashes =
      body.attachment_hashes && body.attachment_hashes.length > 0
        ? body.attachment_hashes
        : parsed.attachments.map((a) => a.sha256);
    const attachments = hashes.map((sha) => {
      const meta = byHash.get(sha);
      return {
        blob_id: "",
        filename: meta?.filename ?? sha,
        mime: meta?.mime ?? "application/octet-stream",
        size: meta?.size ?? 0,
        sha256: sha,
      };
    });
    useCompose.getState().reset();
    useCompose.setState({
      draftId: body.draft_id ?? fallbackDraftId,
      identityId: null,
      to: parsed.to,
      cc: parsed.cc,
      bcc: parsed.bcc,
      subject: parsed.subject,
      bodyHtml: parsed.bodyHtml || textToHtml(parsed.bodyText),
      bodyText: parsed.bodyText,
      attachments,
      inReplyTo: "",
      references: [],
      contentVersion: 0,
      revision: body.revision ?? "",
      dirty: false,
    });
  }

  async function send() {
    try {
      setSendError(null);
      // Immediate flush of any pending edit: the autosave debounce is
      // 2s under D4, and Send must not race a half-written attachment
      // hash list. flushNow waits for any in-flight save to settle.
      await flushNow();
      if (!isCurrentDraft(state)) return;
      const snapshot = useCompose.getState();
      let bodyText = snapshot.bodyText;
      let bodyHtml = snapshot.bodyHtml;
      // Signing (with or without encryption) happens in the browser: the
      // private key never leaves the client, so the signed/encrypted armor
      // is produced here. Encrypt-only is handled server-side as PGP/MIME
      // (encryption needs only public keys), so the body is sent in the
      // clear to the server, which encrypts the whole entity including
      // attachments. See internal/domain/mail/pgpmime.
      if (snapshot.signOpenpgp) {
        const transformed = await applyOpenpgpTransforms(snapshot);
        bodyText = transformed.bodyText;
        bodyHtml = transformed.bodyHtml;
      }
      if (!isCurrentDraft(snapshot)) return;
      const result = await call<EmailSendBody>("Email/send", {
        identity_id: snapshot.identityId,
        to: snapshot.to,
        cc: snapshot.cc,
        bcc: snapshot.bcc,
        subject: snapshot.subject,
        body_html: bodyHtml,
        body_text: bodyText,
        in_reply_to: snapshot.inReplyTo,
        references: snapshot.references,
        attachments: snapshot.attachments.map(sendAttachmentPayload),
        sign_smime: snapshot.signSmime,
        sign_openpgp: snapshot.signOpenpgp,
        encrypt_openpgp: snapshot.encryptOpenpgp,
        request_receipt: snapshot.requestReceipt,
      });
      if (!isCurrentDraft(snapshot)) return;
      if (snapshot.draftId) {
        try {
          await call("Draft/set", { destroy: [snapshot.draftId] });
        } catch (err) {
          // Send succeeded; destroy is best-effort. A janitor cleans up
          // stale drafts on the server.
          console.warn("Draft/set destroy failed", err);
        }
      }
      if (!isCurrentDraft(snapshot)) return;
      state.reset();
      nav("/inbox", {
        state: sentCopyMissing(result) ? { sentCopyMissing: true } : null,
      });
    } catch (err) {
      console.warn("Email/send failed", err);
      setSendError(errorMessage(err, "Email/send failed"));
    }
  }

  async function discard() {
    // Discard also flushes first so the draft row on disk reflects
    // the last seen state before we tear it down -- if Draft/set
    // destroy fails, the janitor sees a row consistent with the
    // composer's last edit rather than a stale half-save.
    try {
      await flushNow();
    } catch (err) {
      console.warn("draft flush before discard failed", err);
    }
    if (!isCurrentDraft(state)) return;
    const snapshot = useCompose.getState();
    if (snapshot.draftId) {
      try {
        await call("Draft/set", { destroy: [snapshot.draftId] });
      } catch (err) {
        console.warn("Draft/set destroy failed", err);
      }
    }
    if (!isCurrentDraft(snapshot)) return;
    state.reset();
    nav("/inbox");
  }

  // uploadFile reports whether the file is attached to the open message.
  async function uploadFile(file: File, signal?: AbortSignal): Promise<boolean> {
    const stale = () => signal?.aborted || !isCurrentDraft(state);
    // A forward reports all missing files together after the last attempt.
    const report = (message: string | null) => {
      if (!signal && !stale()) setUploadError(message);
    };
    report(null);
    let locality: "panel" | "agent";
    try {
      locality = await loadDAVLocality();
    } catch (err) {
      console.warn("locality probe failed; defaulting to panel", err);
      locality = "panel";
    }
    if (stale()) return false;
    if (locality === "agent") {
      // Hash now so the next debounced save can serialise the
      // canonical hash list without an async hop. The Blob bytes
      // ride along in `pendingBytes` until Draft/set tells us the
      // panel needs them uploaded via /dav-proxy/blob/<sha>.
      let sha: string;
      try {
        sha = await hashBlob(file);
      } catch (err) {
        console.warn("attachment hash failed", err);
        report(`Couldn’t attach ${file.name}.`);
        return false;
      }
      if (stale()) return false;
      const current = useCompose.getState().attachments;
      const attachment: Attachment = {
        blob_id: "",
        filename: file.name,
        mime: file.type || "application/octet-stream",
        size: file.size,
        sha256: sha,
        pendingBytes: file,
      };
      useCompose.getState().setAttachments([...current, attachment]);
      return true;
    }
    const form = new FormData();
    form.append("file", file);
    if (state.draftId) {
      form.append("draft_id", state.draftId);
    }
    try {
      const token = await uploadCsrfToken();
      if (stale()) return false;
      const res = await fetch("/api/upload", {
        method: "POST",
        credentials: "same-origin",
        headers: { "X-CSRF-Token": token },
        body: form,
        signal,
      });
      if (!res.ok) {
        console.warn("upload failed", res.status);
        report(`Couldn’t attach ${file.name} (server error).`);
        return false;
      }
      const payload: unknown = await res.json();
      if (!isUploadResponse(payload)) {
        console.warn("upload response missing fields", payload);
        report(`Couldn’t attach ${file.name}.`);
        return false;
      }
      if (stale()) return false;
      const current = useCompose.getState().attachments;
      useCompose.getState().setAttachments([...current, payload]);
      return true;
    } catch (err) {
      if (stale()) return false;
      console.warn("upload threw", err);
      report(`Couldn’t attach ${file.name}.`);
      return false;
    }
  }

  async function fetchActiveKeys(): Promise<OpenpgpKeyWirePayload[]> {
    const res = await call<OpenpgpKeyListOut>("Openpgp/key/list");
    return (res?.keys ?? []).filter((k) => !k.revoked_at);
  }

  async function fetchRecipientPubkeys(
    recipients: string[],
  ): Promise<string[]> {
    const wanted = new Set(
      recipients.map((r) => normalizeRecipientEmail(r)).filter(Boolean),
    );
    if (wanted.size === 0) {
      throw new Error(
        "Add at least one recipient before encrypting with OpenPGP.",
      );
    }
    const res = await call<OpenpgpRingListOut>("Openpgp/ring/list");
    const entries = res?.entries ?? [];
    const matched = new Set<string>();
    const pubkeys: string[] = [];
    for (const e of entries) {
      const addr = e.recipient_email.trim().toLowerCase();
      if (wanted.has(addr) && !e.revoked_at && e.trust_state === "trusted") {
        matched.add(addr);
        pubkeys.push(e.pubkey_armored);
      }
    }
    const missing = Array.from(wanted).filter((addr) => !matched.has(addr));
    if (missing.length > 0) {
      throw new Error(
        `No trusted OpenPGP pubkey found for ${missing.join(", ")}.`,
      );
    }
    if (pubkeys.length === 0) {
      throw new Error(
        "No trusted OpenPGP pubkey found for the chosen recipients.",
      );
    }
    return pubkeys;
  }

  function normalizeRecipientEmail(raw: string): string {
    const lt = raw.lastIndexOf("<");
    const gt = raw.lastIndexOf(">");
    if (lt >= 0 && gt > lt) {
      return raw
        .slice(lt + 1, gt)
        .trim()
        .toLowerCase();
    }
    return raw.trim().toLowerCase();
  }

  function stripHtml(html: string): string {
    if (!html) return "";
    // Use DOMParser instead of element.innerHTML so the HTML is parsed
    // in an inert document that does not execute script / load
    // resources. The composer's own bodyHtml is user-typed and not
    // untrusted in the XSS sense, but the safer pattern keeps the
    // helper safe if a caller ever passes inbound content here.
    const doc = new DOMParser().parseFromString(html, "text/html");
    return doc.body?.textContent ?? "";
  }

  function sendAttachmentPayload(a: Attachment) {
    const base = {
      filename: a.filename,
      mime: a.mime || "application/octet-stream",
      size: a.size,
    };
    if (a.blob_id.trim() !== "") {
      return { ...base, blob_id: a.blob_id };
    }
    return { ...base, sha256: a.sha256 ?? "" };
  }

  async function applyOpenpgpTransforms(
    snapshot: ComposeState,
  ): Promise<{ bodyText: string; bodyHtml: string }> {
    const plaintext = snapshot.bodyText || stripHtml(snapshot.bodyHtml);
    let body = plaintext;
    const secret = {
      passphrase: null as string | null,
      signingArmored: null as string | null,
    };
    try {
      const pubkeys = snapshot.encryptOpenpgp
        ? await fetchRecipientPubkeys([
            ...snapshot.to,
            ...snapshot.cc,
            ...snapshot.bcc,
          ])
        : [];
      if (snapshot.signOpenpgp) {
        const keys = await fetchActiveKeys();
        const key = keys[0];
        if (!key) {
          throw new Error("No OpenPGP key in this mailbox; upload one first.");
        }
        secret.passphrase = window.prompt(
          "Enter your OpenPGP private-key passphrase to sign this message:",
        );
        if (secret.passphrase === null) {
          throw new Error("OpenPGP passphrase required");
        }
        secret.signingArmored = await unwrapBundle(
          key.private_key_ciphertext,
          key.private_key_nonce,
          key.kdf_params as unknown as KdfParams,
          secret.passphrase,
        );
      }
      if (snapshot.encryptOpenpgp) {
        body = await encryptArmored(
          body,
          pubkeys,
          secret.signingArmored ?? undefined,
        );
      } else if (snapshot.signOpenpgp && secret.signingArmored) {
        body = await signCleartext(body, secret.signingArmored);
      }
    } finally {
      secret.passphrase = null;
      secret.signingArmored = null;
    }
    return { bodyText: body, bodyHtml: "" };
  }

  // Unmount the old editor (including undo history) during draft changes.
  if (readyLocation !== location.key) return <p role="status">Loading draft...</p>;

  return (
    <main className="flex h-full min-h-0 flex-col bg-background">
      <div className="flex min-h-0 flex-1 flex-col">
      <header className="flex shrink-0 flex-wrap items-center justify-between gap-2 border-b border-border p-3">
        <div className="flex items-center gap-2">
          <h1 className="text-lg font-semibold">Compose</h1>
          {saveFailed && (
            <span
              role="status"
              title="Your latest changes haven’t been saved to the server yet."
              className="rounded-md bg-destructive/10 px-2 py-0.5 text-xs font-medium text-destructive"
            >
              Draft not saved
            </span>
          )}
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <TemplatePicker />
          <div className="flex items-center gap-3 rounded-lg border border-border bg-muted/40 px-3 py-1.5">
            {canSignSmime && (
              <label className="flex items-center gap-1.5 text-xs text-foreground/80">
                <input
                  type="checkbox"
                  checked={state.signSmime}
                  onChange={(e) => state.setSignSmime(e.target.checked)}
                  className="size-3.5 rounded border-input accent-[hsl(var(--primary))]"
                />
                Sign (S/MIME)
              </label>
            )}
            <label className="flex items-center gap-1.5 text-xs text-foreground/80">
              <input
                type="checkbox"
                checked={state.signOpenpgp}
                onChange={(e) => state.setSignOpenpgp(e.target.checked)}
                className="size-3.5 rounded border-input accent-[hsl(var(--primary))]"
              />
              Sign (PGP)
            </label>
            <label className="flex items-center gap-1.5 text-xs text-foreground/80">
              <input
                type="checkbox"
                checked={state.encryptOpenpgp}
                onChange={(e) => state.setEncryptOpenpgp(e.target.checked)}
                className="size-3.5 rounded border-input accent-[hsl(var(--primary))]"
              />
              Encrypt (PGP)
            </label>
            <label className="flex items-center gap-1.5 text-xs text-foreground/80">
              <input
                type="checkbox"
                checked={state.requestReceipt}
                onChange={(e) => state.setRequestReceipt(e.target.checked)}
                className="size-3.5 rounded border-input accent-[hsl(var(--primary))]"
              />
              Read receipt
            </label>
          </div>
          <button
            type="button"
            onClick={() => {
              void discard();
            }}
            className="rounded-lg border border-border px-3 py-1.5 text-sm font-medium text-foreground/80 transition hover:bg-muted hover:text-foreground"
          >
            Cancel
          </button>
          <button
            type="button"
            disabled={!!originals?.length}
            onClick={() => {
              void send();
            }}
            className="rounded-lg bg-primary px-4 py-1.5 text-sm font-medium text-primary-foreground shadow-sm transition hover:bg-primary/90 disabled:opacity-60"
          >
            Send
          </button>
        </div>
      </header>
      {sendError && (
        <div
          role="alert"
          className="border-b border-red-200 bg-red-50 px-3 py-2 text-sm text-red-700"
        >
          {sendError}
        </div>
      )}
      <SignaturePicker
        identityId={state.identityId}
        onChange={(id) => state.setIdentityId(id)}
      />
      <RecipientField label="To" values={state.to} onChange={state.setTo} />
      <RecipientField label="Cc" values={state.cc} onChange={state.setCc} />
      <RecipientField label="Bcc" values={state.bcc} onChange={state.setBcc} />
      <input
        value={state.subject}
        onChange={(e) => state.setSubject(e.target.value)}
        placeholder="Subject"
        aria-label="Subject"
        className="w-full border-b border-border bg-transparent px-4 py-2.5 text-sm font-medium outline-none placeholder:font-normal placeholder:text-muted-foreground focus:bg-muted/30"
      />
      <div className="flex min-h-0 flex-1 flex-col bg-card">
        <Editor
          toolbar
          html={state.bodyHtml}
          onChange={(html, text) => state.setBody(html, text)}
        />
      </div>
      {!!originals?.length && (
        <p
          role="status"
          className="shrink-0 border-t border-border bg-muted px-4 py-2 text-sm text-foreground"
        >
          Adding the attachments of the original message…
        </p>
      )}
      {!originals && state.unattachedOriginals.length > 0 && (
        <p role="alert" className="shrink-0 border-t px-4 py-2 text-sm text-destructive">
          Could not attach {state.unattachedOriginals.join(", ")} from the original message.
          Download the missing files there and add them here if needed.
        </p>
      )}
      {uploadError && (
        <p
          role="alert"
          className="shrink-0 border-t border-destructive/30 bg-destructive/10 px-4 py-2 text-sm text-destructive"
        >
          {uploadError}
        </p>
      )}
      <AttachmentDropZone
        onSelect={(file) => {
          void uploadFile(file);
        }}
      />
      </div>
    </main>
  );
}

function errorMessage(err: unknown, fallback: string): string {
  if (err instanceof RpcError) {
    return cryptoRefusalMessage(err.detail) ?? err.detail;
  }
  if (err instanceof Error) {
    return err.message.split("\n", 1)[0] || fallback;
  }
  return fallback;
}

function hasActiveSmimeCertForIdentity(
  certs: SmimeCertMetadataPayload[],
  identityId: string | null,
): boolean {
  if (!identityId) return false;
  const now = Date.now();
  return certs.some((cert) => {
    if (cert.identity_id !== identityId || cert.revoked_at) return false;
    const notBefore = Date.parse(cert.not_before);
    const notAfter = Date.parse(cert.not_after);
    if (Number.isNaN(notBefore) || Number.isNaN(notAfter)) return false;
    return notBefore <= now && notAfter > now;
  });
}

function cryptoRefusalMessage(detail: string): string | null {
  switch (detail) {
    case "smime_signing_unavailable":
      return "S/MIME signing is not configured for this identity.";
    case "openpgp_body_not_armored":
      return "OpenPGP signing or encryption did not finish for this message.";
    case "openpgp_encrypt_attachments_unsupported":
      return "Signed-and-encrypted OpenPGP messages cannot include attachments.";
    case "openpgp_encrypt_unavailable":
      return "OpenPGP encryption is not configured for this mailbox.";
    case "openpgp_no_recipient_key":
      return "No trusted OpenPGP key for one of the recipients.";
    default:
      return null;
  }
}
