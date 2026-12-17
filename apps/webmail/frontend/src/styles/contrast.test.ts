import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";

const MIN_SMALL_TEXT_CONTRAST = 4.5;
const THEME_CSS = readFileSync("src/styles/index.css", "utf8");
const THREAD_ROW_TSX = readFileSync("src/features/inbox/ThreadRow.tsx", "utf8");

interface Hsl {
  h: number;
  s: number;
  l: number;
}

type ThemeTokens = Record<string, Hsl>;
type Rgb = [number, number, number];

function readThemeBlock(selector: ":root" | ".dark"): ThemeTokens {
  const block = THEME_CSS.match(
    new RegExp(`${selector.replace(".", "\\.")} \\{([\\s\\S]*?)\\n\\}`),
  );
  const body = block?.[1];
  if (!body) {
    throw new Error(`missing ${selector} token block`);
  }

  return Object.fromEntries(
    Array.from(
      body.matchAll(/--([a-z-]+):\s*([0-9.]+)\s+([0-9.]+)%\s+([0-9.]+)%;/g),
      (match) => [
        readMatchPart(match, 1),
        {
          h: Number(readMatchPart(match, 2)),
          s: Number(readMatchPart(match, 3)),
          l: Number(readMatchPart(match, 4)),
        },
      ],
    ),
  );
}

function readMatchPart(match: RegExpMatchArray, index: number): string {
  const value = match[index];
  if (value === undefined) {
    throw new Error("malformed theme token");
  }
  return value;
}

function hslToRgb({ h, s, l }: Hsl): Rgb {
  const saturation = s / 100;
  const lightness = l / 100;
  const chroma = (1 - Math.abs(2 * lightness - 1)) * saturation;
  const hue = h / 60;
  const second = chroma * (1 - Math.abs((hue % 2) - 1));
  let red = 0;
  let green = 0;
  let blue = 0;

  if (hue < 1) {
    red = chroma;
    green = second;
  } else if (hue < 2) {
    red = second;
    green = chroma;
  } else if (hue < 3) {
    green = chroma;
    blue = second;
  } else if (hue < 4) {
    green = second;
    blue = chroma;
  } else if (hue < 5) {
    red = second;
    blue = chroma;
  } else {
    red = chroma;
    blue = second;
  }

  const match = lightness - chroma / 2;
  return [red + match, green + match, blue + match];
}

function linear(value: number): number {
  return value <= 0.039_28
    ? value / 12.92
    : Math.pow((value + 0.055) / 1.055, 2.4);
}

function luminance(rgb: Rgb): number {
  const [red, green, blue] = rgb;
  return 0.2126 * linear(red) + 0.7152 * linear(green) + 0.0722 * linear(blue);
}

function contrast(foreground: Hsl, background: Hsl): number {
  return contrastRgb(hslToRgb(foreground), hslToRgb(background));
}

function contrastRgb(foreground: Rgb, background: Rgb): number {
  const foregroundLum = luminance(foreground);
  const backgroundLum = luminance(background);
  const lighter = Math.max(foregroundLum, backgroundLum);
  const darker = Math.min(foregroundLum, backgroundLum);
  return (lighter + 0.05) / (darker + 0.05);
}

function blend(foreground: Rgb, background: Rgb, alpha: number): Rgb {
  return foreground.map(
    (channel, index) => channel * alpha + background[index]! * (1 - alpha),
  ) as Rgb;
}

function hexToRgb(hex: string): Rgb {
  const value = /^#([0-9a-f]{6})$/i.exec(hex)?.[1];
  if (!value) {
    throw new Error(`malformed hex colour ${hex}`);
  }
  return [
    Number.parseInt(value.slice(0, 2), 16) / 255,
    Number.parseInt(value.slice(2, 4), 16) / 255,
    Number.parseInt(value.slice(4, 6), 16) / 255,
  ];
}

const themes = {
  light: readThemeBlock(":root"),
  dark: readThemeBlock(".dark"),
};

const tailwindColors: Record<string, Record<string, Rgb>> = {
  amber: {
    "300": [252 / 255, 211 / 255, 77 / 255],
    "500": [245 / 255, 158 / 255, 11 / 255],
    "800": [146 / 255, 64 / 255, 14 / 255],
  },
  emerald: {
    "300": [110 / 255, 231 / 255, 183 / 255],
    "500": [16 / 255, 185 / 255, 129 / 255],
    "700": [4 / 255, 120 / 255, 87 / 255],
  },
  fuchsia: {
    "300": [240 / 255, 171 / 255, 252 / 255],
    "500": [217 / 255, 70 / 255, 239 / 255],
    "700": [162 / 255, 28 / 255, 175 / 255],
  },
  indigo: {
    "300": [165 / 255, 180 / 255, 252 / 255],
    "500": [99 / 255, 102 / 255, 241 / 255],
    "700": [67 / 255, 56 / 255, 202 / 255],
  },
  rose: {
    "300": [253 / 255, 164 / 255, 175 / 255],
    "500": [244 / 255, 63 / 255, 94 / 255],
    "700": [190 / 255, 18 / 255, 60 / 255],
  },
  sky: {
    "300": [125 / 255, 211 / 255, 252 / 255],
    "500": [14 / 255, 165 / 255, 233 / 255],
    "700": [3 / 255, 105 / 255, 161 / 255],
  },
  teal: {
    "300": [94 / 255, 234 / 255, 212 / 255],
    "500": [20 / 255, 184 / 255, 166 / 255],
    "700": [15 / 255, 118 / 255, 110 / 255],
  },
  violet: {
    "300": [196 / 255, 181 / 255, 253 / 255],
    "500": [139 / 255, 92 / 255, 246 / 255],
    "700": [109 / 255, 40 / 255, 217 / 255],
  },
};

function tailwindColor(family: string, shade: string): Rgb {
  const value = tailwindColors[family]?.[shade];
  if (!value) {
    throw new Error(`missing Tailwind colour ${family}-${shade}`);
  }
  return value;
}

const avatarTintClasses = Array.from(
  THREAD_ROW_TSX.matchAll(
    /"bg-([a-z]+)-500\/15 text-\1-([0-9]+) dark:text-\1-([0-9]+)"/g,
  ),
  (match) => ({
    family: readMatchPart(match, 1),
    lightTextShade: readMatchPart(match, 2),
    darkTextShade: readMatchPart(match, 3),
  }),
);

function token(theme: ThemeTokens, name: string): Hsl {
  const value = theme[name];
  if (!value) {
    throw new Error(`missing theme token ${name}`);
  }
  return value;
}

function cssRuleBody(pattern: RegExp, label: string): string {
  const body = THEME_CSS.match(pattern)?.[1];
  if (!body) {
    throw new Error(`missing CSS rule for ${label}`);
  }
  return body;
}

function cssProperty(rule: string, property: string): string {
  const value = rule.match(
    new RegExp(`(?:^|\\n)\\s*${property}:\\s*([^;]+);`),
  )?.[1];
  if (!value) {
    throw new Error(`missing CSS property ${property}`);
  }
  return value.trim();
}

const pairs = [
  ["accent-foreground on accent", "accent-foreground", "accent"],
  ["foreground on accent hover", "foreground", "accent"],
  ["primary-foreground on primary", "primary-foreground", "primary"],
  ["primary text on background", "primary", "background"],
  ["primary text on card", "primary", "card"],
  ["primary text on muted hover", "primary", "muted"],
  ["secondary-foreground on secondary", "secondary-foreground", "secondary"],
  ["secondary-foreground on muted", "secondary-foreground", "muted"],
  [
    "destructive-foreground on destructive",
    "destructive-foreground",
    "destructive",
  ],
  ["destructive text on background", "destructive", "background"],
  ["destructive text on card", "destructive", "card"],
] as const;

describe("webmail theme contrast", () => {
  it.each(pairs)("keeps light %s readable", (_, foreground, background) => {
    expect(
      contrast(
        token(themes.light, foreground),
        token(themes.light, background),
      ),
    ).toBeGreaterThanOrEqual(MIN_SMALL_TEXT_CONTRAST);
  });

  it.each(pairs)("keeps dark %s readable", (_, foreground, background) => {
    expect(
      contrast(token(themes.dark, foreground), token(themes.dark, background)),
    ).toBeGreaterThanOrEqual(MIN_SMALL_TEXT_CONTRAST);
  });
});

describe("thread row avatar tint contrast", () => {
  it("checks every configured avatar tint", () => {
    expect(avatarTintClasses.map((tint) => tint.family).sort()).toEqual([
      "amber",
      "emerald",
      "fuchsia",
      "indigo",
      "rose",
      "sky",
      "teal",
      "violet",
    ]);
  });

  it.each(avatarTintClasses)(
    "keeps light $family avatar text readable",
    ({ family, lightTextShade }) => {
      const fill = blend(
        tailwindColor(family, "500"),
        hslToRgb(token(themes.light, "card")),
        0.15,
      );

      expect(
        contrastRgb(tailwindColor(family, lightTextShade), fill),
      ).toBeGreaterThanOrEqual(MIN_SMALL_TEXT_CONTRAST);
    },
  );

  it.each(avatarTintClasses)(
    "keeps dark $family avatar text readable",
    ({ family, darkTextShade }) => {
      const fill = blend(
        tailwindColor(family, "500"),
        hslToRgb(token(themes.dark, "card")),
        0.15,
      );

      expect(
        contrastRgb(tailwindColor(family, darkTextShade), fill),
      ).toBeGreaterThanOrEqual(MIN_SMALL_TEXT_CONTRAST);
    },
  );
});

describe("FullCalendar theme", () => {
  it("uses readable text for primary active buttons", () => {
    const rule = cssRuleBody(
      /\.wm-fc-button:active \{([\s\S]*?)\n\}/,
      "active calendar buttons",
    );
    expect(rule).toContain("background-color: hsl(var(--primary));");
    expect(rule).toContain("color: hsl(var(--primary-foreground));");
  });

  it("replaces FullCalendar's default focus outline with the app ring", () => {
    expect(
      cssRuleBody(
        /\.wm-fc-button:focus-visible \{([\s\S]*?)\n\}/,
        "calendar button focus",
      ),
    ).toContain("outline: 2px solid hsl(var(--ring));");
  });
});

describe("plain text mail surface", () => {
  it("keeps fixed light-paper text readable", () => {
    const bodyRule = cssRuleBody(
      /\.wm-text-body \{([\s\S]*?)\n\}/,
      "text body",
    );
    const preRule = cssRuleBody(
      /\.wm-text-body :where\(pre\) \{([\s\S]*?)\n\}/,
      "text body pre",
    );

    expect(cssProperty(bodyRule, "background-color")).toBe("#ffffff");
    expect(cssProperty(preRule, "color")).toBe("#18181b");
    expect(
      contrastRgb(
        hexToRgb(cssProperty(preRule, "color")),
        hexToRgb(cssProperty(bodyRule, "background-color")),
      ),
    ).toBeGreaterThanOrEqual(MIN_SMALL_TEXT_CONTRAST);
  });

  it.each([
    ["verified", ".wm-pgp-status--verified"],
    ["invalid signature", ".wm-pgp-status--invalid"],
    ["unknown signer", ".wm-pgp-status--unknown"],
    ["checking", ".wm-pgp-status--checking"],
    ["encrypted", ".wm-pgp-status--encrypted"],
    ["decrypted", ".wm-pgp-status--decrypted"],
  ])("keeps %s PGP badges readable on their own fill", (_, selector) => {
    const rule = cssRuleBody(
      new RegExp(`${selector.replace(".", "\\.")} \\{([\\s\\S]*?)\\n\\}`),
      `${selector} status`,
    );

    expect(
      contrastRgb(
        hexToRgb(cssProperty(rule, "color")),
        hexToRgb(cssProperty(rule, "background-color")),
      ),
    ).toBeGreaterThanOrEqual(MIN_SMALL_TEXT_CONTRAST);
  });

  it("keeps encrypted PGP prompt controls readable on white", () => {
    const helpRule = cssRuleBody(/\.wm-pgp-help \{([\s\S]*?)\n\}/, "PGP help");
    const inputRule = cssRuleBody(
      /\.wm-pgp-passphrase \{([\s\S]*?)\n\}/,
      "PGP passphrase input",
    );

    for (const rule of [helpRule, inputRule]) {
      expect(
        contrastRgb(hexToRgb(cssProperty(rule, "color")), hexToRgb("#ffffff")),
      ).toBeGreaterThanOrEqual(MIN_SMALL_TEXT_CONTRAST);
    }
  });
});
