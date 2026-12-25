// HtmlBody test.
//
// Verifies the two security-critical contracts of the HTML body renderer:
//
//   1. The iframe sandbox lets links open a new tab and nothing else. It
//      blocks scripts, same-origin access, top navigation, and forms.
//   2. The sanitised `srcDoc` payload contains no `<script>` tag. We do
//      not assert on the raw `html` prop here (DOMPurify already has its
//      own test suite); we assert on the value the iframe actually
//      receives, which is the only contract that matters for XSS.

import { describe, it, expect } from "vitest";
import { render } from "@testing-library/react";
import { estimateLines, HtmlBody } from "./HtmlBody";

describe("HtmlBody", () => {
  it("renders sanitised HTML inside a sandboxed iframe", () => {
    const { container } = render(
      <HtmlBody
        html="<p>ok</p><script>alert(1)</script>"
        allowRemoteImages={false}
      />,
    );
    const iframe = container.querySelector("iframe");
    expect(iframe).not.toBeNull();
    // Links open in a new tab; scripts and same-origin stay off.
    expect(iframe!.getAttribute("sandbox")).toBe(
      "allow-popups allow-popups-to-escape-sandbox",
    );
    const srcDoc =
      iframe!.getAttribute("srcDoc") ?? iframe!.getAttribute("srcdoc") ?? "";
    expect(srcDoc).not.toContain("<script");
    expect(srcDoc).toContain("<p>ok</p>");
  });

  it("uses static themed CSS without carrying message styles", () => {
    const { container } = render(
      <HtmlBody
        html='<p style="background-image:url(https://evil.example/p.gif)">ok</p><style>p{display:none}</style>'
        allowRemoteImages={false}
      />,
    );

    const iframe = container.querySelector("iframe");
    const srcDoc =
      iframe!.getAttribute("srcDoc") ?? iframe!.getAttribute("srcdoc") ?? "";
    // color-scheme + transparent background sit on html,body so the iframe
    // canvas backdrop follows the theme; defaults to light with no `dark`
    // class on <html>. body keeps the readable CanvasText colour.
    expect(srcDoc).toContain(
      "<style>html,body{margin:0;max-width:100%;overflow-x:hidden;color-scheme:light;background:transparent}",
    );
    expect(srcDoc).toContain("color:CanvasText");
    expect(srcDoc).not.toContain('style="');
    expect(srcDoc).not.toContain("background-image");
    expect(srcDoc).not.toContain("<style>p");
  });

  it("requests a dark colour scheme when the app is in dark mode", () => {
    document.documentElement.classList.add("dark");
    try {
      const { container } = render(
        <HtmlBody html="<p>ok</p>" allowRemoteImages={false} />,
      );
      const iframe = container.querySelector("iframe");
      const srcDoc =
        iframe!.getAttribute("srcDoc") ?? iframe!.getAttribute("srcdoc") ?? "";
      expect(srcDoc).toContain(
        "color-scheme:dark;background:transparent",
      );
    } finally {
      document.documentElement.classList.remove("dark");
    }
  });

  it("keeps wide preformatted blocks and tables scrollable inside the iframe", () => {
    const { container } = render(
      <HtmlBody
        html="<pre>averyveryverylongunbrokentoken</pre><table><tbody><tr><td>wide</td></tr></tbody></table>"
        allowRemoteImages={false}
      />,
    );

    const iframe = container.querySelector("iframe");
    const srcDoc =
      iframe!.getAttribute("srcDoc") ?? iframe!.getAttribute("srcdoc") ?? "";
    expect(iframe).toHaveClass("min-w-0", "max-w-full");
    expect(srcDoc).toContain(
      "pre{max-width:100%;overflow-x:auto;white-space:pre;word-break:normal}",
    );
    expect(srcDoc).toContain(
      "table{display:block;max-width:100%;overflow-x:auto}",
    );
    expect(srcDoc).toContain("overflow-x:hidden");
  });

  it("gives a long message more room than a short one", () => {
    expect(estimateLines("<p>ok</p>")).toBeLessThan(3);
    expect(estimateLines("<p>line</p>".repeat(30))).toBeGreaterThanOrEqual(30);
    expect(estimateLines("word ".repeat(800))).toBeGreaterThanOrEqual(30);
    expect(estimateLines("<pre>a\nb\nc\nd</pre>")).toBeGreaterThanOrEqual(4);
  });
});
