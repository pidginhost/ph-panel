// Compose client-side state.
//
// All composer UI fields live here so the Editor, RecipientFields, Subject
// input, AttachmentDropZone, and SignaturePicker can read and write without
// drilling props. Server reconciliation happens in `useDraftSync`, which
// reads the store, posts a `Draft/set` mutation, and writes the returned
// `content_version` back into the store for optimistic concurrency control.
//
// `dirty` is flipped to `true` by every setter so the debounced sync hook
// knows when there are unsaved edits. The hook clears it after a successful
// save. `contentVersion` mirrors `webmail_draft.content_version`; the server
// rejects updates whose `ExpectedVersion` does not match, which surfaces as
// a conflict the UI can resolve.
//
// Setter type signatures are written out explicitly (no generic
// `setField<K>`) so that strict TypeScript narrows `value` to the matching
// field type at each call site, rather than collapsing to a union of every
// field's value type.

import { create } from "zustand";

export interface Attachment {
  // blob_id is the legacy (panel-locality) upload identifier. Under
  // agent locality this field is left empty and the canonical id
  // is `sha256`. Keeping both shapes on one struct lets the existing
  // panel-locality Email/send path stay untouched.
  blob_id: string;
  filename: string;
  mime: string;
  size: number;
  // sha256 is the lowercase-hex SHA-256 of the attachment bytes.
  // Populated by the hash-first upload flow; empty for legacy
  // panel-locality attachments that came back from /api/upload.
  sha256?: string;
  // pendingBytes carries the in-memory File/Blob for attachments
  // that have not yet been uploaded to the agent. Cleared once the
  // panel confirms the blob is present (i.e. Draft/set returned
  // without that hash in missing_attachment_hashes). Never sent
  // over the wire; only retained so the next save attempt can PUT
  // the bytes if the panel reports them missing.
  pendingBytes?: Blob;
}

export interface ComposeState {
  // A draft id can be absent while creating a draft, or reused after
  // resetting the store. Async work belongs to one open instance.
  instance: symbol;
  draftId: string | null;
  identityId: string | null;
  to: string[];
  cc: string[];
  bcc: string[];
  subject: string;
  bodyHtml: string;
  bodyText: string;
  attachments: Attachment[];
  // The draft can outlive the composer that was copying the original files.
  unattachedOriginals: string[];
  // signSmime is true when the user has opted to S/MIME sign the
  // outgoing message. Server-side Email/send picks up the bit from
  // the draft and signs the MIME body with the per-mailbox cert
  // chosen by domain/smime. The toggle is local-only; the server is
  // the source of truth for whether signing is possible (cert
  // present + still valid).
  signSmime: boolean;
  // signOpenpgp asks the SPA to attach a detached OpenPGP signature
  // to the outgoing message. The browser does the signing with the
  // user's unlocked private key; the server only sees the
  // signed-envelope bytes.
  signOpenpgp: boolean;
  // encryptOpenpgp asks the SPA to OpenPGP-encrypt the body against
  // the recipients' pubkeys before send. The server never sees the
  // plaintext.
  encryptOpenpgp: boolean;
  // requestReceipt asks the server to request a read receipt for the
  // outgoing message (Disposition-Notification-To header + a recorded
  // pending expectation). Local-only toggle; the server does the work.
  requestReceipt: boolean;
  // inReplyTo and references tie a reply to its conversation. They are not
  // part of the saved draft.
  inReplyTo: string;
  references: string[];
  contentVersion: number;
  // revision is the agent's "<uidvalidity>:<uid>" string for the
  // current draft saved on the agent. Echoed back on every
  // subsequent Draft/set as `if_match`. Empty when the draft has
  // never been saved on the agent (first-save path).
  revision: string;
  dirty: boolean;
  setDraftId(value: string | null): void;
  setIdentityId(value: string | null): void;
  setTo(value: string[]): void;
  setCc(value: string[]): void;
  setBcc(value: string[]): void;
  setSubject(value: string): void;
  setBody(html: string, text: string): void;
  setAttachments(value: Attachment[]): void;
  setSignSmime(value: boolean): void;
  setSignOpenpgp(value: boolean): void;
  setEncryptOpenpgp(value: boolean): void;
  setRequestReceipt(value: boolean): void;
  reset(): void;
}

const initial = {
  draftId: null,
  identityId: null,
  to: [] as string[],
  cc: [] as string[],
  bcc: [] as string[],
  subject: "",
  bodyHtml: "",
  bodyText: "",
  attachments: [] as Attachment[],
  unattachedOriginals: [] as string[],
  signSmime: false,
  signOpenpgp: false,
  encryptOpenpgp: false,
  requestReceipt: false,
  inReplyTo: "",
  references: [] as string[],
  contentVersion: 0,
  revision: "",
  dirty: false,
};

export const useCompose = create<ComposeState>((set) => ({
  ...initial,
  instance: Symbol(),
  setDraftId: (value: string | null) => set({ draftId: value }),
  setIdentityId: (value: string | null) =>
    set({ identityId: value, dirty: true }),
  setTo: (value: string[]) => set({ to: value, dirty: true }),
  setCc: (value: string[]) => set({ cc: value, dirty: true }),
  setBcc: (value: string[]) => set({ bcc: value, dirty: true }),
  setSubject: (value: string) => set({ subject: value, dirty: true }),
  setBody: (html: string, text: string) =>
    set({ bodyHtml: html, bodyText: text, dirty: true }),
  setAttachments: (value: Attachment[]) =>
    set({ attachments: value, dirty: true }),
  setSignSmime: (value: boolean) => set({ signSmime: value, dirty: true }),
  setSignOpenpgp: (value: boolean) => set({ signOpenpgp: value, dirty: true }),
  setEncryptOpenpgp: (value: boolean) =>
    set({ encryptOpenpgp: value, dirty: true }),
  setRequestReceipt: (value: boolean) =>
    set({ requestReceipt: value, dirty: true }),
  reset: () => set({ ...initial, instance: Symbol() }),
}));

export function isCurrentDraft(saved: ComposeState): boolean {
  const now = useCompose.getState();
  return now.instance === saved.instance && now.draftId === saved.draftId;
}
