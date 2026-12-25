import { expect, it } from "vitest";
import { rewrite, sanitise } from "./htmlsafe";
import { forwardDraft } from "@/features/compose/replyDraft";

it("allows only external web links and mailto in message popups", () => {
  const links = [
    window.location.origin + "/logout",
    window.location.protocol + "/logout",
    "cid:part",
    "https://example.org/message",
    "mailto:mail@example.org",
  ];
  const html = links.map((url) => `<a href="${url}">link</a>`).join("");
  const message = rewrite(sanitise(html), { allowRemoteImages: false });
  const doc = new DOMParser().parseFromString(message, "text/html");
  expect(Array.from(doc.links, (a) => a.href)).toEqual(links.slice(-2));
});

it("keeps app classes and resource attributes out of quotes", () => {
  const quote = forwardDraft({
    id: "m", from: "", to: "",
    body_html: '<a class="fixed inset-0" href="https://example.org" src="https://example.org/file">text</a>',
  });
  expect(quote.bodyHtml).toContain("text");
  expect(quote.bodyHtml).not.toMatch(/class=|src=/);
});
