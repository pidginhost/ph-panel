import { describe, expect, it } from "vitest";

import { buildRuntimeChoices } from "../../lib/runtime-choices";

function runtime(name: string, version: string) {
  return { name, version };
}

describe("buildRuntimeChoices", () => {
  it("uses the API response as the authoritative runtime set", () => {
    const choices = buildRuntimeChoices([
      runtime("php", "8.5"),
      runtime("python", "3.14"),
      runtime("python", "3.13"),
      runtime("python", "3.13"),
    ]);

    expect(choices).toEqual({
      php: ["8.5"],
      python: ["3.13", "3.14"],
    });
  });
});
