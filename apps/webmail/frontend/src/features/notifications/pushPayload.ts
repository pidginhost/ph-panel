import { mailboxRouteParam } from "@/lib/mailboxRoutes";

export type WebmailPushPayload = {
  type?: string;
  mailbox_id?: string;
  email_account_id?: string;
};

export function readWebmailPushPayload(read: () => unknown): WebmailPushPayload {
  try {
    return webmailPushPayloadFrom(read());
  } catch {
    return {};
  }
}

export function webmailPushPayloadFrom(raw: unknown): WebmailPushPayload {
  if (!raw || typeof raw !== "object" || Array.isArray(raw)) {
    return {};
  }
  const data = raw as Record<string, unknown>;
  return {
    type: stringField(data.type),
    mailbox_id: stringField(data.mailbox_id),
    email_account_id: stringField(data.email_account_id),
  };
}

export function mailboxIDFromPushPayload(payload: WebmailPushPayload): string {
  return payload.mailbox_id ?? "INBOX";
}

export function notificationBodyForMailbox(mailboxID: string): string {
  if (mailboxID === "INBOX") {
    return "A new message arrived in your inbox.";
  }
  return "A new message arrived in another folder.";
}

export function notificationTagForMailbox(mailboxID: string): string {
  return `webmail-mailbox-${mailboxRouteParam(mailboxID)}`;
}

function stringField(value: unknown): string | undefined {
  return typeof value === "string" && value !== "" ? value : undefined;
}
