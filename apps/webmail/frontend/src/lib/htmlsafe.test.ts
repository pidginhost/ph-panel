import { readdirSync, readFileSync } from "node:fs";
import { resolve } from "node:path";
import { describe, expect, it } from "vitest";
import { rewrite, sanitise } from "./htmlsafe";

// assertNeutralised re-parses sanitiser output and fails if any
// script-bearing element, event-handler attribute, inline style, or
// dangerous URI scheme survived. This is a semantic check (not a string
// match) so entity- or case-obfuscated payloads cannot slip past.
function assertNeutralised(html: string): void {
  const doc = new DOMParser().parseFromString(html, "text/html");

  const banned = doc.querySelectorAll(
    "script, iframe, object, embed, style, meta, form, input, button, link, base, svg, math",
  );
  expect(banned.length, `banned element survived: ${html}`).toBe(0);

  for (const el of Array.from(doc.querySelectorAll("*"))) {
    for (const attr of Array.from(el.attributes)) {
      expect(
        attr.name.toLowerCase(),
        `event handler survived: ${html}`,
      ).not.toMatch(/^on/);
      expect(
        attr.name.toLowerCase(),
        `inline style survived: ${html}`,
      ).not.toBe("style");
      const attrName = attr.name.toLowerCase();
      expect(attrName, `srcset survived: ${html}`).not.toBe("srcset");
      if (
        ["href", "src", "xlink:href", "formaction", "action"].includes(attrName)
      ) {
        const v = normaliseURLForAssertion(attr.value);
        expect(
          v.startsWith("javascript:"),
          `javascript: uri survived: ${html}`,
        ).toBe(false);
        expect(
          v.startsWith("vbscript:"),
          `vbscript: uri survived: ${html}`,
        ).toBe(false);
        expect(v.startsWith("data:"), `data: uri survived: ${html}`).toBe(
          false,
        );
      }
    }
  }
}

function normaliseURLForAssertion(value: string): string {
  const lower = value.trim().toLowerCase();
  let out = "";
  for (const ch of lower) {
    const code = ch.charCodeAt(0);
    if (code <= 0x1f || code === 0x7f || ch.trim() === "") {
      continue;
    }
    out += ch;
  }
  return out;
}

// vitest runs with the frontend package root as cwd; the shared XSS
// fixtures live one level up under the webmail app's test directory.
const xssFixtureDir = resolve(process.cwd(), "..", "test", "fixtures", "xss");

describe("sanitise", () => {
  it("strips <script> tags entirely", () => {
    const out = sanitise("<p>ok</p><script>alert(1)</script>");
    expect(out).toContain("<p>ok</p>");
    expect(out.toLowerCase()).not.toContain("script");
  });

  it("removes inline event handlers", () => {
    const out = sanitise('<img src="x" onerror="alert(1)">');
    expect(out).not.toMatch(/onerror/i);
  });

  it("removes message CSS surfaces", () => {
    const out = sanitise(
      '<p style="background-image:url(https://evil.example/p.gif);color:red">ok</p><style>p{display:none}</style>',
    );
    expect(out).toContain("<p>ok</p>");
    expect(out.toLowerCase()).not.toContain("<style");
    expect(out.toLowerCase()).not.toContain("style=");
    expect(out.toLowerCase()).not.toContain("background-image");
  });

  it("blocks javascript: URLs in anchors", () => {
    const out = sanitise('<a href="javascript:alert(1)">x</a>');
    expect(out).not.toMatch(/javascript:/i);
  });

  it("rejects non-string input with TypeError", () => {
    expect(() => sanitise(123 as unknown as string)).toThrow(TypeError);
    expect(() => sanitise(null as unknown as string)).toThrow(TypeError);
  });

  it("keeps mailto: links", () => {
    const out = sanitise('<a href="mailto:a@b.test">contact</a>');
    expect(out).toMatch(/mailto:a@b\.test/);
  });
});

describe("rewrite anchors", () => {
  it("forces target=_blank and rel=noopener noreferrer on links", () => {
    const out = rewrite('<a href="https://example.test/">x</a>', {
      allowRemoteImages: false,
    });
    expect(out).toMatch(/target="_blank"/);
    expect(out).toMatch(/rel="noopener noreferrer"/);
  });

  it("rejects non-string input with TypeError", () => {
    expect(() =>
      rewrite(42 as unknown as string, { allowRemoteImages: true }),
    ).toThrow(TypeError);
  });
});

describe("rewrite images", () => {
  it("blocks remote images when allowRemoteImages is false", () => {
    const out = rewrite('<img src="https://evil.example/p.gif">', {
      allowRemoteImages: false,
    });
    expect(out).toContain('data-blocked="1"');
    expect(out).not.toMatch(/src="https:\/\//);
  });

  it("proxies remote images through /api/img-proxy when allowed", () => {
    const out = rewrite('<img src="https://cdn.example/x.jpg">', {
      allowRemoteImages: true,
    });
    expect(out).toContain("/api/img-proxy?u=");
    expect(out).toContain(encodeURIComponent("https://cdn.example/x.jpg"));
  });

  it("strips known tracking pixels even when remote images are allowed", () => {
    const out = rewrite('<img src="https://t.mailtrack.io/pixel.gif">', {
      allowRemoteImages: true,
    });
    expect(out).toContain('data-blocked="1"');
    expect(out).not.toContain("img-proxy");
  });

  it("leaves cid: sources untouched", () => {
    const out = rewrite('<img src="cid:abc@msg">', {
      allowRemoteImages: false,
    });
    expect(out).toContain('src="cid:abc@msg"');
    expect(out).not.toContain("data-blocked");
  });

  it("blocks data: image sources", () => {
    const out = rewrite('<img src="data:image/png;base64,iVBORw0KG">', {
      allowRemoteImages: false,
    });
    expect(out).toContain('data-blocked="1"');
    expect(out.toLowerCase()).not.toContain("data:image");
  });

  it("strips srcset before applying the remote-image policy", () => {
    const out = rewrite(
      '<img src="cid:abc@msg" srcset="https://evil.example/p.gif 1x">',
      { allowRemoteImages: false },
    );
    expect(out.toLowerCase()).not.toContain("srcset");
    expect(out).toContain('src="cid:abc@msg"');
  });
});

describe("sanitise neutralises OWASP XSS fixtures", () => {
  // Static, repo-controlled fixture directory; not user input.
  // eslint-disable-next-line security/detect-non-literal-fs-filename
  const fixtures = readdirSync(xssFixtureDir).filter((name) =>
    name.endsWith(".html"),
  );

  it("ships the full fixture set", () => {
    expect(fixtures.length).toBeGreaterThanOrEqual(10);
  });

  for (const name of fixtures) {
    it(`neutralises ${name}`, () => {
      // Path is the repo fixture dir joined with a name from readdirSync.
      // eslint-disable-next-line security/detect-non-literal-fs-filename
      const payload = readFileSync(resolve(xssFixtureDir, name), "utf8");
      assertNeutralised(sanitise(payload));
    });
  }
});

describe("sanitise resists evasion classes", () => {
  it("assertion helper fails on live dangerous output", () => {
    expect(() => assertNeutralised('<img src="x" onerror="alert(1)">')).toThrow();
    expect(() => assertNeutralised('<a href="java\tscript:alert(1)">x</a>')).toThrow();
    expect(() => assertNeutralised('<img srcset="https://evil.example/p.gif 1x">')).toThrow();
  });

  const vectors: Array<[string, string]> = [
    ["uppercase script", "<P>ok</P><SCRIPT>alert(1)</SCRIPT>"],
    ["svg onload", "<svg onload=alert(1)></svg>"],
    ["svg with script child", "<svg><script>alert(1)</script></svg>"],
    [
      "mathml maction",
      "<math><maction actiontype=statusline#http://evil>x</maction></math>",
    ],
    [
      "nested mxss",
      '<noscript><p title="</noscript><img src=x onerror=alert(1)>">',
    ],
    ["mixed-case handler", "<img src=x OnErRoR=alert(1)>"],
    ["tab-split javascript uri", '<a href="java\tscript:alert(1)">x</a>'],
    ["newline-split javascript uri", '<a href="java\nscript:alert(1)">x</a>'],
    [
      "entity-encoded javascript uri",
      '<a href="&#106;avascript:alert(1)">x</a>',
    ],
    [
      "leading-control javascript uri",
      '<a href="\u0001javascript:alert(1)">x</a>',
    ],
    [
      "data text/html anchor",
      '<a href="data:text/html,<script>alert(1)</script>">x</a>',
    ],
    [
      "data svg image",
      '<img src="data:image/svg+xml,<svg xmlns=&quot;http://www.w3.org/2000/svg&quot; onload=alert(1)>">',
    ],
    ["iframe srcdoc", '<iframe srcdoc="<script>alert(1)</script>"></iframe>'],
    [
      "base href hijack",
      '<base href="https://evil.example/"><a href="/x">y</a>',
    ],
    [
      "form with formaction",
      '<form action="x"><button formaction="javascript:alert(1)">go</button></form>',
    ],
    [
      "input image onfocus",
      "<input type=image src=x onfocus=alert(1) autofocus>",
    ],
    [
      "meta refresh",
      '<meta http-equiv="refresh" content="0;url=javascript:alert(1)">',
    ],
    ["object data", '<object data="javascript:alert(1)"></object>'],
    ["img srcset remote", '<img srcset="https://evil.example/p.gif 1x">'],
  ];

  for (const [label, payload] of vectors) {
    it(`neutralises ${label}`, () => {
      assertNeutralised(sanitise(payload));
    });
  }

  it("strips srcset so it cannot bypass the remote-image policy", () => {
    const out = sanitise(
      '<img src="cid:a" srcset="https://evil.example/p.gif 1x">',
    );
    expect(out.toLowerCase()).not.toContain("srcset");
  });
});
