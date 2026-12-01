import { describe, it, expect, vi, beforeEach } from "vitest";
import { render } from "@testing-library/react";

const useEditorMock = vi.hoisted(() => vi.fn());
const destroyMock = vi.hoisted(() => vi.fn());

vi.mock("@tiptap/react", () => ({
  useEditor: (options: { autofocus?: unknown }) => {
    useEditorMock(options);
    return { destroy: destroyMock };
  },
  EditorContent: ({ editor }: { editor: unknown }) => (
    <div
      data-testid="editor-content"
      data-mounted={editor ? "true" : "false"}
    />
  ),
}));

import { Editor } from "./Editor";

describe("Editor", () => {
  beforeEach(() => {
    useEditorMock.mockClear();
    destroyMock.mockClear();
  });

  it("leaves autofocus disabled by default", () => {
    render(<Editor html="" onChange={vi.fn()} />);

    expect(useEditorMock).toHaveBeenCalledWith(
      expect.objectContaining({ autofocus: false }),
    );
  });

  it("places the cursor at the end when autofocus is enabled", () => {
    render(<Editor autoFocus html="<p>Hi</p>" onChange={vi.fn()} />);

    expect(useEditorMock).toHaveBeenCalledWith(
      expect.objectContaining({ autofocus: "end" }),
    );
  });
});
