// Debounced draft autosave with hash-first attachment upload.
//
// Under agent locality the SPA:
//
//   1. Builds the canonical lowercase-hex SHA-256 list from the in-memory
//      attachments, then a small RFC 5322 envelope that references each
//      attachment by hash (no bytes inline).
//   2. POSTs Draft/set with `draft_id`, `if_match` (the last revision),
//      `mime_body_base64`, and `attachment_hashes`.
//   3. If the response carries `missing_attachment_hashes`, the SPA PUTs
//      just those blobs to `/dav-proxy/blob/<sha>` and retries Draft/set
//      with the same envelope. Idempotency: a re-save with no edits and
//      no missing hashes is a single round-trip no-op.
//
// Under panel locality the SPA keeps the Phase 5 JMAP `update` shape.
// The locality probe (/api/info -> storage_locality) is cached for the
// SPA lifetime by `loadDAVLocality()`.
//
// Debounce: edits coalesce on a 2s idle timer (raised from 1s in D3).
// Send / Discard / window close call `flushNow()` so the in-flight
// edit is not lost. The window `beforeunload` listener can only make
// a best-effort async flush; browsers may still cancel the request
// once the page starts unloading.

import { useEffect, useRef, useState } from "react";
import { call, RpcError, uploadCsrfToken } from "@/lib/rpc";
import { attachmentBlobBase, loadDAVLocality } from "@/lib/dav";
import { isCurrentDraft, useCompose, type Attachment, type ComposeState } from "./composeStore";
import { hashBlob } from "./hashAttachment";
import {
  buildDraftMime,
  canonicaliseHashes,
  type DraftMimeInput,
} from "./draftMime";

// AUTOSAVE_DEBOUNCE_MS is the idle window before a dirty edit flushes
// to the server. Raised from 1s to 2s in D4 so a steady stream of
// keystrokes collapses into fewer round trips without making the
// auto-save feel sluggish.
export const AUTOSAVE_DEBOUNCE_MS = 2000;

interface DraftSetUpdatedResponse {
  updated?: Record<string, { content_version?: number }>;
  not_updated?: Record<string, { type?: string; detail?: string }>;
}

interface DraftAgentSetResponse {
  draft_id?: string;
  revision?: string;
  missing_attachment_hashes?: string[];
}

// The store survives a route change. A new mount must wait for the
// previous mount's save before reading the draft revision.
let saving: { instance: symbol; promise: Promise<void> } | undefined;

/**
 * useDraftSync wires the autosave loop and returns a `flushNow`
 * callback. Compose calls flushNow() from Send / Discard / the
 * beforeunload handler so the in-flight edit is not lost.
 */
export function useDraftSync(): {
  flushNow(): Promise<void>;
  saveFailed: boolean;
} {
  const timerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const [saveFailed, setSaveFailed] = useState(false);

  const clearTimer = (): void => {
    if (timerRef.current !== null) {
      clearTimeout(timerRef.current);
      timerRef.current = null;
    }
  };

  const flushNow = async (): Promise<void> => {
    clearTimer();
    const draft = useCompose.getState();
    while (saving?.instance === draft.instance) {
      await saving.promise.catch(() => undefined);
    }
    if (!isCurrentDraft(draft) || !draft.draftId || !useCompose.getState().dirty) return;
    const pending = { instance: draft.instance, promise: saveDraft() };
    saving = pending;
    try {
      await pending.promise;
      if (isCurrentDraft(draft)) setSaveFailed(false);
    } catch (err) {
      if (isCurrentDraft(draft)) setSaveFailed(true);
      throw err;
    } finally {
      if (saving === pending) saving = undefined;
    }
  };

  const scheduleSave = (): void => {
    clearTimer();
    timerRef.current = setTimeout(() => {
      timerRef.current = null;
      void flushNow().catch((err) => console.warn("draft autosave failed", err));
    }, AUTOSAVE_DEBOUNCE_MS);
  };

  useEffect(() => {
    const unsubscribe = useCompose.subscribe((state) => {
      if (!state.dirty || !state.draftId) {
        clearTimer();
        setSaveFailed(false);
        return;
      }
      scheduleSave();
    });
    const state = useCompose.getState();
    if (state.dirty && state.draftId) {
      scheduleSave();
    }
    return () => {
      clearTimer();
      unsubscribe();
    };
  }, []);

  useEffect(() => {
    // Best-effort flush on window close. The browser may kill the
    // in-flight fetch as soon as the handler returns, so errors are
    // intentionally swallowed here and handled by the next open/send.
    const handler = () => {
      void flushNow().catch(() => undefined);
    };
    if (typeof window !== "undefined") {
      window.addEventListener("beforeunload", handler);
      return () => {
        window.removeEventListener("beforeunload", handler);
      };
    }
    return undefined;
    // The initial closure only touches refs plus the external compose
    // store, so the listener does not need to be rebound on each render.
  }, []);

  return { flushNow, saveFailed };
}

// saveDraft reads the freshest store snapshot, decides locality, and
// dispatches to the matching save path. The background caller logs
// errors; flushNow propagates them so Send can avoid racing ahead
// after a failed attachment upload.
async function saveDraft(): Promise<void> {
  const state = useCompose.getState();
  if (!state.draftId) return;
  const locality = await loadDAVLocality();
  if (!isCurrentDraft(state)) return;
  if (locality === "agent") {
    await saveDraftAgent(state.draftId);
  } else {
    await saveDraftPanel(state.draftId);
  }
}

// markSaved records a finished save. Edits made while it ran keep the draft
// dirty, and a draft opened meanwhile is left alone.
function markSaved(saved: ComposeState, patch: Partial<ComposeState>): void {
  const now = useCompose.getState();
  if (!isCurrentDraft(saved)) return;
  const unchanged = (
    [
      "identityId",
      "to",
      "cc",
      "bcc",
      "subject",
      "bodyHtml",
      "bodyText",
      "attachments",
    ] as const
  ).every((field) => now[field] === saved[field]);
  useCompose.setState({ ...patch, dirty: !unchanged });
}

async function saveDraftPanel(draftId: string): Promise<void> {
  const state = useCompose.getState();
  if (state.draftId !== draftId) return;
  const result = await call<DraftSetUpdatedResponse>("Draft/set", {
    update: {
      [draftId]: {
        to_addrs: state.to,
        cc_addrs: state.cc,
        bcc_addrs: state.bcc,
        subject: state.subject,
        body_html: state.bodyHtml,
        body_text: state.bodyText,
        attachments: state.attachments.map(stripPendingFields),
        identity_id: state.identityId,
        expected_version: state.contentVersion,
      },
    },
  });
  const updated = result?.updated?.[draftId];
  if (updated && typeof updated.content_version === "number") {
    markSaved(state, { contentVersion: updated.content_version });
  } else {
    const failed = result?.not_updated?.[draftId];
    if (failed) {
      throw new RpcError(
        "Draft/set",
        failed.detail ?? failed.type ?? "draft update failed",
      );
    }
    throw new RpcError("Draft/set", "draft save response omitted version");
  }
}

async function saveDraftAgent(draftId: string): Promise<void> {
  // Hash every attachment that does not yet carry a sha. New
  // attachments arrive with `pendingBytes` populated and an empty
  // sha; we compute the digest once and pin it on the store so a
  // second save in the same session skips the re-hash.
  const draft = useCompose.getState();
  await ensureHashes(draft);
  if (!isCurrentDraft(draft)) return;
  // Refresh the snapshot after potentially-async hashing so we
  // serialise the freshest values.
  const state = useCompose.getState();
  if (state.draftId !== draftId) return;
  const canonicalHashes = canonicaliseHashes(
    state.attachments.map((a) => a.sha256 ?? ""),
  );
  const metaByHash = new Map<
    string,
    { filename: string; mime: string; size: number }
  >();
  for (const a of state.attachments) {
    if (a.sha256 && a.sha256 !== "") {
      metaByHash.set(a.sha256, {
        filename: a.filename,
        mime: a.mime,
        size: a.size,
      });
    }
  }
  const mimeInput: DraftMimeInput = {
    draftId,
    identityEmail: null,
    to: state.to,
    cc: state.cc,
    bcc: state.bcc,
    subject: state.subject,
    bodyText: state.bodyText,
    bodyHtml: state.bodyHtml,
    attachmentHashes: canonicalHashes,
    attachmentMeta: metaByHash,
    now: new Date(),
  };
  const mimeBytes = buildDraftMime(mimeInput);
  const mimeBase64 = bytesToBase64(mimeBytes);
  const ifMatch = state.revision;

  // First try. If the server reports any missing hashes we upload
  // them and retry once. Two retries would suggest a deeper bug
  // (e.g. the blob proxy is misrouting) and we surface the second
  // failure to the caller rather than loop.
  const first = await call<DraftAgentSetResponse>("Draft/set", {
    draft_id: draftId,
    if_match: ifMatch,
    mime_body_base64: mimeBase64,
    attachment_hashes: canonicalHashes,
  });
  const missing = first?.missing_attachment_hashes ?? [];
  if (missing.length === 0) {
    applyAgentSaveResult(state, first);
    return;
  }
  if (!isCurrentDraft(state)) return;
  await uploadMissingBlobs(state, missing);
  if (!isCurrentDraft(state)) return;
  const second = await call<DraftAgentSetResponse>("Draft/set", {
    draft_id: draftId,
    if_match: ifMatch,
    mime_body_base64: mimeBase64,
    attachment_hashes: canonicalHashes,
  });
  if ((second?.missing_attachment_hashes ?? []).length > 0) {
    throw new RpcError(
      "Draft/set",
      "agent still reports missing attachment blobs after upload",
    );
  }
  applyAgentSaveResult(state, second);
}

function applyAgentSaveResult(
  saved: ComposeState,
  res: DraftAgentSetResponse,
): void {
  if (!res || typeof res.revision !== "string" || res.revision === "") {
    throw new RpcError("Draft/set", "draft save response omitted revision");
  }
  const stored = new Set(saved.attachments.map((a) => a.sha256));
  markSaved(saved, {
    revision: res.revision,
    // Once the blob is on the agent we can drop the in-memory
    // Blob; the next save just sends the same hash. We do not
    // clear `sha256` -- the SHA is the agent-side identity.
    attachments: useCompose
      .getState()
      .attachments.map((a) =>
        a.sha256 && stored.has(a.sha256)
          ? { ...a, pendingBytes: undefined }
          : a,
      ),
  });
}

// An attachment without bytes and without a sha is a legacy panel-locality
// one from /api/upload. The agent flow cannot address it, so it is skipped.
async function ensureHashes(draft: ComposeState): Promise<void> {
  while (isCurrentDraft(draft)) {
    const bytes = useCompose
      .getState()
      .attachments.find((a) => !a.sha256 && a.pendingBytes)?.pendingBytes;
    if (!bytes) return;
    const sha256 = await hashBlob(bytes);
    if (!isCurrentDraft(draft)) return;
    // Read the list again: it may have changed while hashing.
    useCompose.setState((s) => ({
      attachments: s.attachments.map((a) =>
        !a.sha256 && a.pendingBytes === bytes ? { ...a, sha256 } : a,
      ),
    }));
  }
}

async function uploadMissingBlobs(
  draft: ComposeState,
  missing: string[],
): Promise<void> {
  const base = await attachmentBlobBase();
  if (!base) {
    throw new RpcError(
      "Draft/set",
      "panel reported missing blobs but blob proxy is not mounted",
    );
  }
  const byHash = new Map<string, Attachment>();
  for (const a of draft.attachments) {
    if (a.sha256) byHash.set(a.sha256, a);
  }
  for (const sha of missing) {
    if (!isCurrentDraft(draft)) return;
    const a = byHash.get(sha);
    if (!a || !a.pendingBytes) {
      throw new RpcError(
        "Draft/set",
        `panel reported missing blob ${sha} but the SPA has no bytes for it`,
      );
    }
    const token = await uploadCsrfToken();
    if (!isCurrentDraft(draft)) return;
    const res = await fetch(`${base}/${sha}`, {
      method: "PUT",
      credentials: "same-origin",
      headers: {
        "Content-Type": a.mime || "application/octet-stream",
        "X-CSRF-Token": token,
      },
      body: a.pendingBytes,
    });
    if (!res.ok) {
      throw new RpcError(
        "Draft/set",
        `blob upload ${sha} failed: ${res.status}`,
      );
    }
  }
}

function stripPendingFields(a: Attachment): Omit<Attachment, "pendingBytes"> {
  // The panel-locality JMAP shape does not carry `pendingBytes`.
  // Strip it explicitly so a JSON serialisation never blows up on a
  // Blob and so the panel server does not see attachment bytes in
  // the RPC envelope (which would defeat the hash-first contract
  // we share with the agent path).
  const rest = { ...a };
  delete rest.pendingBytes;
  return rest;
}

function bytesToBase64(bytes: Uint8Array): string {
  // btoa() operates on binary strings, not bytes. Build the binary
  // string one byte at a time; this keeps the conversion O(n) without
  // depending on String.fromCharCode.apply (which is rejected by
  // strict TS bindings when passed a Uint8Array directly) and without
  // the per-chunk Array.from allocation a chunked variant would need.
  let binary = "";
  for (let i = 0; i < bytes.length; i++) {
    binary += String.fromCharCode(bytes[i] ?? 0);
  }
  return btoa(binary);
}
