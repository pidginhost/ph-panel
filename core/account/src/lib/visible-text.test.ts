import { expect, it } from "vitest";
import { visibleText } from "./visible-text";

it.each([
  ["docs/über uns/日本.html", "docs/über uns/日本.html"],
  ["a\u001b[31m\n\tb", "a\\u001b[31m\\u000a\\u0009b"],
  ["safe\u202elmth.exe\u2066", "safe\\u202elmth.exe\\u2066"],
  ["a\u00a0b\u200bc\u2028d\ufeff", "a\\u00a0b\\u200bc\\u2028d\\ufeff"],
  ["x\u{e0041}\ud800y", "x\\u{e0041}\\ud800y"],
  ["a\\u202eb\\", "a\\\\u202eb\\\\"],
  ["<b>&amp;</b>", "<b>&amp;</b>"],
])("writes out what cannot be seen in %j", (name, shown) => {
  expect(visibleText(name)).toBe(shown);
});
