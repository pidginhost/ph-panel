import { readFileSync } from "node:fs";

import { describe, expect, it } from "vitest";

describe("PWA assets", () => {
  it("declares the SVG favicon and manifest in the app shell", () => {
    const html = readFileSync("index.html", "utf8");
    const doc = new DOMParser().parseFromString(html, "text/html");
    expect(doc.title).toBe("PH Panel Webmail");

    const icon = doc.querySelector('link[rel~="icon"]');
    expect(icon?.getAttribute("href")).toBe("/favicon.svg");
    expect(icon?.getAttribute("type")).toBe("image/svg+xml");

    expect(
      doc
        .querySelector('meta[name="theme-color"]')
        ?.getAttribute("content"),
    ).toBe("#4f46e5");
    expect(doc.querySelector('link[rel="manifest"]')?.getAttribute("href")).toBe(
      "/api/manifest.webmanifest",
    );
  });

  it("keeps the favicon SVG self-contained and script-free", () => {
    const svg = readFileSync("public/favicon.svg", "utf8");
    const doc = new DOMParser().parseFromString(svg, "image/svg+xml");

    expect(doc.querySelector("parsererror")).toBeNull();
    expect(doc.documentElement.getAttribute("aria-label")).toBe("PH Panel Webmail");
    expect(svg).not.toMatch(/<script\b/i);
    expect(svg).not.toMatch(/<foreignObject\b/i);
    expect(svg).not.toMatch(
      /\b(?:href|xlink:href|src)=["'](?:https?:|\/\/|data:|javascript:)/i,
    );
    expect(svg).not.toMatch(
      /url\(\s*["']?(?:https?:|\/\/|data:|javascript:)/i,
    );
  });
});
