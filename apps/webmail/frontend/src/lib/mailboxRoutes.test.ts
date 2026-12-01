import { describe, expect, it } from "vitest";
import {
  inboxMailboxURL,
  inboxThreadURL,
  mailboxIDFromRouteParam,
  threadIDFromRouteParam,
} from "./mailboxRoutes";

describe("mailbox route helpers", () => {
  it("uses the default inbox route for an empty or INBOX mailbox", () => {
    expect(inboxMailboxURL(undefined)).toBe("/inbox");
    expect(inboxMailboxURL("INBOX")).toBe("/inbox");
  });

  it("round-trips mailbox ids that would be unsafe as raw path segments", () => {
    const url = inboxMailboxURL("../Projects");
    expect(new URL(url, "https://webmail.example").pathname).toMatch(/^\/inbox\/m~/);
    expect(url).not.toContain("..");

    const encoded = url.split("/").at(-1);
    expect(mailboxIDFromRouteParam(encoded)).toBe("../Projects");
  });

  it("round-trips thread links without raw slash segments", () => {
    const url = inboxThreadURL("Archive/2026", "thread/../1");
    expect(new URL(url, "https://webmail.example").pathname).toMatch(
      /^\/inbox\/m~[^/]+\/m~[^/]+$/,
    );

    const [, , mailbox, thread] = url.split("/");
    expect(mailboxIDFromRouteParam(mailbox)).toBe("Archive/2026");
    expect(threadIDFromRouteParam(thread)).toBe("thread/../1");
  });

  it("keeps legacy unencoded params readable", () => {
    expect(mailboxIDFromRouteParam("mbox-inbox")).toBe("mbox-inbox");
    expect(threadIDFromRouteParam("thread-1")).toBe("thread-1");
  });
});
