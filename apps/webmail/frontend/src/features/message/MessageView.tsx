// MessageView renders one message inside a thread.
//
// Header carries the subject, from/to line, and the localised received
// timestamp. The body switches on whether the backend returned HTML or
// plain-text content: HTML goes through the sandboxed `HtmlBody`, anything
// without HTML falls back to `TextBody`. Attachments render in their own
// list below the body. `allowRemoteImages` is threaded in so the parent
// (the thread view) decides per-thread or per-sender whether to permit
// remote image loads.

import type { EmailAttachment } from "@/lib/types";
import { HtmlBody } from "./HtmlBody";
import { AttachmentList } from "./AttachmentList";
import { SmimeBadge } from "./SmimeBadge";
import { PgpBody } from "./PgpBody";
import { OpenpgpTrustBadge } from "./OpenpgpTrustBadge";
import { InviteCard } from "./InviteCard";

export interface MessageData {
  id: string;
  from: unknown;
  to: unknown;
  cc?: unknown;
  subject?: string;
  message_id?: string;
  in_reply_to?: string;
  references?: string[] | string;
  reply_to?: unknown;
  received_at?: string;
  date?: string;
  body_html?: string;
  body_text?: string;
  attachments?: EmailAttachment[];
  // mailbox_id + uidvalidity + uid together pin the row inside
  // webmail_signature_record so the SmimeBadge can fetch its
  // verification outcome. Optional so older callers that have not
  // been updated keep rendering without a badge.
  mailbox_id?: string;
  mailbox?: string;
  uidvalidity?: number;
  uid?: number;
}

interface Props {
  message: MessageData;
  allowRemoteImages: boolean;
}

// formatAddress renders a single address that may arrive as a plain
// string ("a@b.com" or "Name <a@b.com>") or as an object the backend
// sometimes returns ({name?, email?}). Defensive because the live IMAP
// path and the index path disagree on the wire shape.
function formatAddress(value: unknown): string {
  if (value == null) return "";
  if (typeof value === "string") return value;
  if (Array.isArray(value)) {
    return value.map(formatAddress).filter(Boolean).join(", ");
  }
  if (typeof value === "object") {
    const obj = value as { name?: unknown; email?: unknown; address?: unknown };
    const email =
      typeof obj.email === "string"
        ? obj.email
        : typeof obj.address === "string"
          ? obj.address
          : "";
    const name = typeof obj.name === "string" ? obj.name : "";
    if (name && email) return `${name} <${email}>`;
    return name || email;
  }
  return String(value);
}

// A display name alone can look like an address. Preserve the mailbox
// count and require an address field before formatting structured From.
function pgpSender(value: unknown): string {
  const sender = Array.isArray(value) && value.length === 1 ? value[0] : value;
  // IMAP has already removed quoting. Leading spaces in a bare mailbox
  // can belong to its local part, so never trim them into another address.
  if (typeof sender === "string") {
    return sender.includes("<") || sender === sender.trim() ? sender : "";
  }
  if (!sender || typeof sender !== "object" || Array.isArray(sender)) return "";
  const { email, address } = sender as { email?: unknown; address?: unknown };
  const mailbox = typeof email === "string" ? email : address;
  if (typeof mailbox !== "string" || !mailbox || /[\s<>]/.test(mailbox)) {
    return "";
  }
  return formatAddress(sender);
}

// formatRecipients renders the To line from any of: a string, an array
// of strings, or an array of address objects. The TS type claims
// string[], but the server returns a comma-joined string on the live
// IMAP path -- calling .join on that threw "to.join is not a function".
function formatRecipients(value: unknown): string {
  if (value == null) return "";
  if (typeof value === "string") return value;
  if (Array.isArray(value)) {
    return value.map(formatAddress).filter(Boolean).join(", ");
  }
  return formatAddress(value);
}

// senderInitials derives up to two uppercase letters from a sender
// address (or display name) for the header avatar.
function senderInitials(rawFrom: unknown): string {
  const from = formatAddress(rawFrom).trim();
  const angleStart = from.indexOf("<");
  const displayName = angleStart > 0 ? from.slice(0, angleStart).trim() : "";
  const name =
    displayName || (from.includes("@") ? (from.split("@")[0] ?? "") : from);
  const parts = name.split(/[.\s_-]+/).filter(Boolean);
  const first = parts[0];
  if (!first) return "?";
  const second = parts[1];
  if (!second) return first.slice(0, 2).toUpperCase();
  return (first.charAt(0) + second.charAt(0)).toUpperCase();
}

export function MessageView({ message, allowRemoteImages }: Props) {
  const receivedAt = message.received_at ?? message.date ?? "";
  const mailboxID = message.mailbox_id ?? message.mailbox;
  const from = formatAddress(message.from);
  const sender = pgpSender(message.from);
  const to = formatRecipients(message.to);
  const subject = message.subject || "(no subject)";

  return (
    <article className="wm-card w-full min-w-0 overflow-hidden rounded-xl border border-border bg-card text-card-foreground">
      <header className="flex items-start gap-3 border-b border-border px-4 py-3">
        <span
          aria-hidden="true"
          className="mt-0.5 flex size-9 shrink-0 items-center justify-center rounded-full bg-primary/10 text-sm font-semibold text-primary ring-1 ring-primary/15"
        >
          {senderInitials(from)}
        </span>
        <div className="min-w-0 flex-1 space-y-0.5">
          <div className="flex items-baseline justify-between gap-3">
            <span className="wm-body-wrap min-w-0 text-sm font-semibold text-foreground">
              {from}
            </span>
            <span className="shrink-0 text-xs tabular-nums text-muted-foreground">
              {receivedAt ? new Date(receivedAt).toLocaleString() : ""}
            </span>
          </div>
          <p className="wm-body-wrap min-w-0 text-xs text-muted-foreground">
            {"to "}
            <span>{to}</span>
          </p>
          <p className="flex flex-wrap items-center gap-2 pt-0.5 text-xs">
            {mailboxID !== undefined &&
              message.uidvalidity !== undefined &&
              message.uid !== undefined && (
                <SmimeBadge
                  mailbox={mailboxID}
                  uidvalidity={message.uidvalidity}
                  uid={message.uid}
                />
              )}
            <OpenpgpTrustBadge senderEmail={sender} />
          </p>
        </div>
      </header>
      {subject && (
        <h2 className="wm-body-wrap border-b border-border px-4 py-2.5 text-base font-semibold tracking-tight">
          {subject}
        </h2>
      )}
      <div className="min-w-0 p-4">
        <InviteCard emailId={message.id} />
        {message.body_html ? (
          <HtmlBody
            html={message.body_html}
            allowRemoteImages={allowRemoteImages}
          />
        ) : (
          <div className="wm-text-body wm-body-wrap min-w-0">
            <PgpBody text={message.body_text ?? ""} senderEmail={sender} />
          </div>
        )}
        <AttachmentList items={message.attachments ?? []} />
      </div>
    </article>
  );
}
