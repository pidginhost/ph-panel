// Prefills the composer for a reply or a forward.
//
// SECURITY: the quoted message is untrusted and ends up in the editor, which
// lives in the app document. It goes through the same sanitiser as the
// reading pane, and every image is dropped, so opening a reply loads nothing
// from the sender.

import type { MessageData } from "@/features/message/MessageView";
import {
  addressCandidates,
  buildReferences,
  headerValue,
  replySubject,
} from "@/features/message/replyHeaders";
import { rewrite, sanitise } from "@/lib/htmlsafe";
import type { ComposeState } from "./composeStore";
import { textToHtml } from "./textToHtml";

type Prefill = Pick<
  ComposeState,
  | "to"
  | "cc"
  | "subject"
  | "bodyHtml"
  | "bodyText"
  | "inReplyTo"
  | "references"
>;

// StartedReply is what the user already wrote in the quick reply.
export type StartedReply = Pick<
  ComposeState,
  "bodyHtml" | "bodyText" | "cc" | "bcc"
>;

export function replyDraft(
  message: MessageData,
  { all, own }: { all: boolean; own: string[] },
): Prefill {
  const seen = new Set(own.map((a) => a.toLowerCase()));
  const others = (value: unknown) =>
    addressCandidates(value).filter((address) => {
      const key = address.toLowerCase();
      if (seen.has(key)) return false;
      seen.add(key);
      return true;
    });

  const sender = [message.reply_to, message.from].find(
    (value) => addressCandidates(value).length > 0,
  );
  const authors = addressCandidates(message.from);
  const ownMessage = authors.length === 1 && seen.has(authors[0]!.toLowerCase());
  let to = others(sender);
  // A reply to an own message continues with its recipients.
  if (all || (ownMessage && to.length === 0)) {
    to = [...to, ...others(message.to)];
  }
  if (to.length === 0) to = addressCandidates(sender).slice(0, 1);
  const cc = all ? others(message.cc) : [];

  const messageID = headerValue(message.message_id);
  const intro = `On ${sentAt(message)}, ${displayAddress(message.from)} wrote:`;
  const text = plainText(message);
  return {
    to,
    cc,
    subject: replySubject(message.subject),
    bodyHtml: `<p></p>${textToHtml(intro)}<blockquote>${quotedHtml(message)}</blockquote>`,
    bodyText: `\n\n${intro}\n${text.replace(/^/gm, "> ")}`,
    inReplyTo: messageID,
    references: buildReferences(message.references, messageID),
  };
}

export function forwardDraft(message: MessageData): Prefill {
  const subject = message.subject?.trim() ?? "";
  const intro = [
    "Forwarded message",
    `From: ${displayAddress(message.from)}`,
    `Date: ${sentAt(message)}`,
    `Subject: ${subject}`,
    `To: ${displayAddress(message.to)}`,
  ].join("\n");
  return {
    to: [],
    cc: [],
    subject: /^fwd?:/i.test(subject) ? subject : `Fwd: ${subject}`,
    bodyHtml: `<p></p>${textToHtml(intro)}${quotedHtml(message)}`,
    bodyText: `\n\n${intro}\n\n${plainText(message)}`,
    inReplyTo: "",
    references: [],
  };
}

function displayAddress(value: unknown): string {
  return typeof value === "string"
    ? value
    : addressCandidates(value).join(", ");
}

function sentAt(message: MessageData): string {
  const date = new Date(message.date ?? message.received_at ?? "");
  return Number.isNaN(date.getTime())
    ? "an unknown date"
    : date.toLocaleString();
}

function safeDocument(message: MessageData): Document {
  const safe = rewrite(sanitise(message.body_html ?? ""), {
    allowRemoteImages: false,
  });
  const doc = new DOMParser().parseFromString(safe, "text/html");
  doc.querySelectorAll("img").forEach((img) => img.remove());
  return doc;
}

function quotedHtml(message: MessageData): string {
  return (
    safeDocument(message).body.innerHTML || textToHtml(message.body_text ?? "")
  );
}

function plainText(message: MessageData): string {
  if (message.body_text?.trim()) {
    return message.body_text.replace(/\r\n?/g, "\n").trim();
  }
  const doc = safeDocument(message);
  doc
    .querySelectorAll("br,p,div,li,tr,h1,h2,h3,h4,h5,h6")
    .forEach((el) => el.after("\n"));
  return (doc.body.textContent ?? "").trim();
}
