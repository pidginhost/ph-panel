import { describe, expect, it } from "vitest";
import { splitSpamSenderList } from "./mail-spam-policy";

describe("splitSpamSenderList", () => {
  it("trims non-empty line-separated selectors", () => {
    expect(splitSpamSenderList(" trusted@example.com \r\n\r\n partner.example\n")).toEqual([
      "trusted@example.com",
      "partner.example",
    ]);
  });

  it("preserves commas inside a mailbox selector", () => {
    expect(splitSpamSenderList('"alerts,prod"@example.com')).toEqual([
      '"alerts,prod"@example.com',
    ]);
  });
});
