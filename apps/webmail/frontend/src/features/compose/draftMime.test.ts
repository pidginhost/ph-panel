// Unit tests for the draft MIME envelope builder. The wire contract
// is enforced server-side by the agent's draftimap.parseDraftHeaders;
// these tests pin the SPA's side of the contract so a refactor cannot
// silently drop the X-PHPanel-Draft-ID header or shuffle the
// attachment hash header order.

import { describe, expect, it } from "vitest";

import {
  buildDraftMimeString,
  canonicaliseHashes,
  parseDraftMimeString,
  type DraftMimeInput,
} from "./draftMime";

const draftId = "11111111-2222-3333-4444-555555555555";
const sha1 = "a".repeat(64);
const sha2 = "b".repeat(64);

function baseInput(overrides: Partial<DraftMimeInput> = {}): DraftMimeInput {
  return {
    draftId,
    identityEmail: "alice@example.org",
    to: ["bob@example.org"],
    cc: [],
    bcc: [],
    subject: "Hello",
    bodyText: "hello body",
    bodyHtml: "",
    attachmentHashes: [],
    attachmentMeta: new Map(),
    now: new Date("2026-05-26T10:00:00Z"),
    ...overrides,
  };
}

describe("buildDraftMimeString", () => {
  it("emits exactly one X-PHPanel-Draft-ID header", () => {
    const out = buildDraftMimeString(baseInput());
    const matches = out.match(/^X-PHPanel-Draft-ID: /gm) ?? [];
    expect(matches).toHaveLength(1);
    expect(out).toContain(`X-PHPanel-Draft-ID: ${draftId}`);
  });

  it("emits one X-PHPanel-Attachment-SHA256 header per attachment in order", () => {
    const out = buildDraftMimeString(
      baseInput({
        attachmentHashes: [sha1, sha2],
        attachmentMeta: new Map([
          [sha1, { filename: "a.txt", mime: "text/plain", size: 1 }],
          [
            sha2,
            { filename: "b.bin", mime: "application/octet-stream", size: 2 },
          ],
        ]),
      }),
    );
    // Two top-level X-PHPanel-Attachment-SHA256 headers in the
    // envelope head (the stub parts also carry one each but we look
    // before the first blank line for the envelope-level ones).
    const head = out.split("\r\n\r\n")[0] ?? "";
    const matches = head.match(/^X-PHPanel-Attachment-SHA256: /gm) ?? [];
    expect(matches).toHaveLength(2);
    const firstIdx = head.indexOf(`X-PHPanel-Attachment-SHA256: ${sha1}`);
    const secondIdx = head.indexOf(`X-PHPanel-Attachment-SHA256: ${sha2}`);
    expect(firstIdx).toBeGreaterThan(0);
    expect(secondIdx).toBeGreaterThan(firstIdx);
  });

  it("does not embed attachment bytes in the envelope", () => {
    const bytes = "PAYLOAD-NEVER-SHOULD-APPEAR";
    const out = buildDraftMimeString(
      baseInput({
        attachmentHashes: [sha1],
        attachmentMeta: new Map([
          [sha1, { filename: "a.txt", mime: "text/plain", size: bytes.length }],
        ]),
        bodyText: "body",
      }),
    );
    expect(out).not.toContain(bytes);
  });

  it("uses multipart/mixed when at least one attachment is present", () => {
    const out = buildDraftMimeString(
      baseInput({
        attachmentHashes: [sha1],
        attachmentMeta: new Map([
          [sha1, { filename: "a.txt", mime: "text/plain", size: 1 }],
        ]),
      }),
    );
    expect(out).toMatch(/^Content-Type: multipart\/mixed;/m);
    expect(out).toContain(`--phpanel-mixed-${draftId}`);
    expect(out).toContain(`--phpanel-mixed-${draftId}--`);
  });

  it("uses text/plain when there are no attachments and no html body", () => {
    const out = buildDraftMimeString(baseInput());
    expect(out).toMatch(/^Content-Type: text\/plain;/m);
    expect(out).not.toContain("multipart/");
  });

  it("uses multipart/alternative when an html body is present without attachments", () => {
    const out = buildDraftMimeString(
      baseInput({ bodyHtml: "<p>hi</p>", bodyText: "hi" }),
    );
    expect(out).toMatch(/^Content-Type: multipart\/alternative;/m);
    expect(out).toContain("Content-Type: text/plain;");
    expect(out).toContain("Content-Type: text/html;");
  });

  it("uses CRLF line endings", () => {
    const out = buildDraftMimeString(baseInput());
    // Headers are CRLF-separated; we sample the first header pair.
    expect(out).toContain(
      `MIME-Version: 1.0\r\nX-PHPanel-Draft-ID: ${draftId}`,
    );
  });

  it("includes To / Cc / Bcc headers when populated", () => {
    const out = buildDraftMimeString(
      baseInput({
        to: ["a@x.test", "b@x.test"],
        cc: ["c@x.test"],
        bcc: ["d@x.test"],
      }),
    );
    expect(out).toContain("To: a@x.test, b@x.test");
    expect(out).toContain("Cc: c@x.test");
    expect(out).toContain("Bcc: d@x.test");
  });

  it("omits To / Cc / Bcc when empty so a draft with no recipients is still valid", () => {
    const out = buildDraftMimeString(baseInput({ to: [], cc: [], bcc: [] }));
    expect(out).not.toMatch(/^To: /m);
    expect(out).not.toMatch(/^Cc: /m);
    expect(out).not.toMatch(/^Bcc: /m);
  });

  it("strips header controls from subject and attachment metadata", () => {
    const out = buildDraftMimeString(
      baseInput({
        subject: "safe\r\nX-Evil: yes",
        attachmentHashes: [sha1],
        attachmentMeta: new Map([
          [
            sha1,
            {
              filename: "report\r\nX-Evil: yes.txt",
              mime: "text/plain\r\nX-Evil: yes",
              size: 1,
            },
          ],
        ]),
      }),
    );
    expect(out).toContain("Subject: safe X-Evil: yes");
    expect(out).not.toMatch(/^X-Evil: yes/m);
    expect(out).toContain('filename="report X-Evil: yes.txt"');
    expect(out).toContain("Content-Type: application/octet-stream;");
  });
});

describe("parseDraftMimeString", () => {
  it("hydrates fields and attachment metadata from the builder output", () => {
    const out = buildDraftMimeString(
      baseInput({
        to: ["a@example.org", "b@example.org"],
        cc: ["c@example.org"],
        bcc: ["d@example.org"],
        subject: "Saved",
        bodyText: "plain\nbody",
        bodyHtml: "<p>html</p>",
        attachmentHashes: [sha1],
        attachmentMeta: new Map([
          [sha1, { filename: "a.txt", mime: "text/plain", size: 12 }],
        ]),
      }),
    );

    expect(parseDraftMimeString(out)).toEqual({
      to: ["a@example.org", "b@example.org"],
      cc: ["c@example.org"],
      bcc: ["d@example.org"],
      subject: "Saved",
      bodyText: "plain\nbody",
      bodyHtml: "<p>html</p>",
      attachments: [
        { sha256: sha1, filename: "a.txt", mime: "text/plain", size: 12 },
      ],
    });
  });
});

describe("canonicaliseHashes", () => {
  it("lowercases and dedupes preserving first-seen order", () => {
    const out = canonicaliseHashes([
      sha1.toUpperCase(),
      sha2,
      sha1,
      "  " + sha2.toUpperCase() + "  ",
    ]);
    expect(out).toEqual([sha1, sha2]);
  });

  it("throws on a malformed entry", () => {
    expect(() => canonicaliseHashes(["not-a-sha"])).toThrow(/invalid SHA-256/);
    expect(() => canonicaliseHashes(["A".repeat(63)])).toThrow(
      /invalid SHA-256/,
    );
    expect(() => canonicaliseHashes(["z".repeat(64)])).toThrow(
      /invalid SHA-256/,
    );
  });

  it("returns an empty array for empty input", () => {
    expect(canonicaliseHashes([])).toEqual([]);
  });
});
