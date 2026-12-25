// The editor must follow a body that arrives after it was mounted. These
// tests run the real TipTap editor.

import { useState } from "react";
import { act, render } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { Editor } from "./Editor";
import { textToHtml } from "./textToHtml";

let setHtml: (html: string) => void = () => undefined;

function Host({ onChange }: { onChange: (html: string, text: string) => void }) {
  const [html, set] = useState("");
  setHtml = set;
  return (
    <Editor
      html={html}
      onChange={(h, t) => {
        set(h);
        onChange(h, t);
      }}
    />
  );
}

function surface(): HTMLElement {
  return document.querySelector<HTMLElement>(".ProseMirror")!;
}

describe("Editor content", () => {
  it("shows a body set after mount without reporting an edit", () => {
    const onChange = vi.fn();
    render(<Host onChange={onChange} />);
    act(() => setHtml("<p>hello <strong>template</strong></p>"));
    expect(surface().innerHTML).toContain("hello <strong>template</strong>");
    act(() => setHtml(""));
    expect(surface().textContent).toBe("");
    expect(onChange).not.toHaveBeenCalled();
  });

  it("does not load its own output again", () => {
    const onChange = vi.fn();
    render(<Host onChange={onChange} />);
    act(() => setHtml("<p>one</p>"));
    const editor = (
      surface() as unknown as {
        editor: { commands: { insertContentAt(pos: number, s: string): void } };
      }
    ).editor;
    act(() => editor.commands.insertContentAt(1, "x"));
    expect(onChange).toHaveBeenLastCalledWith("<p>xone</p>", "xone");
    expect(surface().textContent).toBe("xone");
    expect(onChange).toHaveBeenCalledTimes(1);
  });
});

describe("textToHtml", () => {
  it("keeps lines and paragraphs and escapes markup", () => {
    expect(textToHtml("a <b>\nc\r\n\r\nd & e")).toBe(
      "<p>a &lt;b&gt;<br>c</p><p>d &amp; e</p>",
    );
    expect(textToHtml("")).toBe("");
  });
});
