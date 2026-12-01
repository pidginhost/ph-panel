import { describe, expect, it } from "vitest";
import {
  mailboxIDFromPushPayload,
  notificationBodyForMailbox,
  notificationTagForMailbox,
  readWebmailPushPayload,
  webmailPushPayloadFrom,
} from "./pushPayload";

describe("webmail push payload helpers", () => {
  it("falls back to an empty payload when JSON parsing throws", () => {
    const got = readWebmailPushPayload(() => {
      throw new Error("empty push payload");
    });
    expect(got).toEqual({});
    expect(mailboxIDFromPushPayload(got)).toBe("INBOX");
  });

  it("ignores non-string payload fields", () => {
    const got = webmailPushPayloadFrom({
      type: 1,
      mailbox_id: ["INBOX"],
      email_account_id: null,
    });
    expect(got).toEqual({
      type: undefined,
      mailbox_id: undefined,
      email_account_id: undefined,
    });
  });

  it("does not place raw mailbox ids in visible notification text", () => {
    const mailboxID = "../Customers";
    expect(notificationBodyForMailbox(mailboxID)).toBe(
      "A new message arrived in another folder.",
    );
    expect(notificationBodyForMailbox(mailboxID)).not.toContain(mailboxID);
  });

  it("uses a route-safe mailbox value for notification tags", () => {
    const tag = notificationTagForMailbox("../Customers");
    expect(tag).toMatch(/^webmail-mailbox-m~/);
    expect(tag).not.toContain("..");
    expect(tag).not.toContain("/");
  });
});
