import { describe, expect, it } from "vitest";
import type { MessageData } from "@/features/message/MessageView";
import { forwardDraft, replyDraft } from "./replyDraft";

const own = ["me@example.net"];

function message(overrides: Partial<MessageData> = {}): MessageData {
  return {
    id: "m1",
    from: "Doe, Jane <jane@example.org>",
    to: "Me <me@example.net>, Bob <bob@example.org>",
    cc: "ME@example.net, Eve <eve@example.org>, jane@example.org",
    subject: "Plan",
    message_id: "m1@example.org",
    references: ["m0@example.org"],
    date: "2026-01-02T03:04:05Z",
    body_html: "<p>original</p>",
    body_text: "original\nsecond",
    ...overrides,
  };
}

describe("replyDraft", () => {
  it("answers the sender and keeps the conversation headers", () => {
    expect(replyDraft(message(), { all: false, own })).toMatchObject({
      to: ["jane@example.org"],
      cc: [],
      subject: "Re: Plan",
      inReplyTo: "m1@example.org",
      references: ["m0@example.org", "m1@example.org"],
    });
  });

  it("prefers Reply-To", () => {
    const m = message({ reply_to: "list@example.org" });
    expect(replyDraft(m, { all: false, own }).to).toEqual(["list@example.org"]);
  });

  it("adds everyone else once and leaves the own address out", () => {
    expect(replyDraft(message(), { all: true, own })).toMatchObject({
      to: ["jane@example.org", "bob@example.org"],
      cc: ["eve@example.org"],
    });
  });

  it("answers the recipients of an own message", () => {
    const m = message({ from: "me@example.net", to: "bob@example.org" });
    expect(replyDraft(m, { all: false, own }).to).toEqual(["bob@example.org"]);
  });

  it("quotes sanitised markup without images or scripts", () => {
    const { bodyHtml } = replyDraft(
      message({
        body_html:
          '<p onclick="x()">hi</p><script>x()</script><style>p{}</style>' +
          '<img src="https://track.example/p.gif"><img src="cid:a">' +
          '<a href="javascript:x()">bad</a><iframe src="https://e.example"></iframe>',
      }),
      { all: false, own },
    );
    expect(bodyHtml).toContain("<blockquote><p>hi</p>");
    expect(bodyHtml).not.toMatch(
      /<img|<script|<style|<iframe|onclick|javascript:|track\.example/i,
    );
  });

  it("escapes a plain-text message and the sender in the quote", () => {
    const { bodyHtml, bodyText } = replyDraft(
      message({
        from: "<img src=x> <jane@example.org>",
        body_html: "",
        body_text: "a <b>\nc",
      }),
      { all: false, own },
    );
    expect(bodyHtml).toContain("<blockquote><p>a &lt;b&gt;<br>c</p></blockquote>");
    expect(bodyHtml).not.toContain("<img");
    expect(bodyText).toMatch(/wrote:\n> a <b>\n> c$/);
  });

  it("builds the plain text from the markup when there is none", () => {
    const m = message({ body_html: "<p>one</p><p>two</p>", body_text: "" });
    expect(replyDraft(m, { all: false, own }).bodyText).toMatch(
      /wrote:\n> one\n> two$/,
    );
  });
});

describe("forwardDraft", () => {
  it("starts a new conversation with the original below", () => {
    const d = forwardDraft(message());
    expect(d).toMatchObject({
      to: [],
      cc: [],
      subject: "Fwd: Plan",
      inReplyTo: "",
      references: [],
    });
    expect(d.bodyText).toContain("From: Doe, Jane <jane@example.org>");
    expect(d.bodyText).toContain("Subject: Plan");
    expect(d.bodyText).toMatch(/original\nsecond$/);
    expect(d.bodyHtml).toContain("Doe, Jane &lt;jane@example.org&gt;");
    expect(d.bodyHtml).toContain("<p>original</p>");
    expect(forwardDraft(message({ subject: "FWD: x" })).subject).toBe("FWD: x");
  });
});

it("does not turn a private reply into a reply to all when the sender is missing", () => {
  const d = replyDraft(message({ from: "" }), { all: false, own });
  expect(d.to).toEqual([]);
  expect(d.cc).toEqual([]);
});

it("uses the mailbox outside a quoted display name", () => {
  const d = replyDraft(message({ from: '"Help <display@example.org>" <real@example.net>' }), { all: false, own });
  expect(d.to).toEqual(["real@example.net"]);
});

it("keeps a private reply private when Reply-To names my own address", () => {
  const d = replyDraft(message({ reply_to: "me@example.net" }), { all: false, own });
  expect(d.to).toEqual(["me@example.net"]);
  expect(d.cc).toEqual([]);
});
