/// <reference types="node" />
// @vitest-environment jsdom
import { createRequire } from "node:module";
import { pathToFileURL } from "node:url";
import { act, Suspense } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi, type Mock } from "vitest";
import type { FileContent } from "../../lib/types";

const { readFile } = vi.hoisted(() => ({ readFile: vi.fn() }));
vi.mock("../../lib/client", () => ({
  getFileAPI: () => ({ readFile }),
}));
vi.mock("react-i18next", () => ({
  useTranslation: () => ({ t: (key: string) => key }),
}));

let container: HTMLDivElement;
let root: Root;
let uncaught: Mock<(error: unknown) => void>;

beforeEach(() => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  // Node runs PDF.js in-process and cannot import a blob URL. Load the same
  // worker from disk so Document, Page, and PDF parsing all stay real.
  const worker = createRequire(import.meta.url).resolve("pdfjs-dist/build/pdf.worker.min.mjs");
  vi.stubGlobal("URL", class extends URL {
    static createObjectURL() { return pathToFileURL(worker).href; }
  });
  container = document.createElement("div");
  document.body.append(container);
  uncaught = vi.fn();
  root = createRoot(container, { onUncaughtError: uncaught });
});

afterEach(async () => {
  await act(async () => root.unmount());
  container.remove();
  vi.unstubAllGlobals();
});

it.each(["not a PDF", ""])("contains PDF parsing failures for %j", async (bytes) => {
  let resolveFile!: (content: FileContent) => void;
  readFile.mockReturnValue(new Promise<FileContent>((resolve) => { resolveFile = resolve; }));
  const { PdfViewer } = await import("./PdfViewer");

  await act(async () => {
    root.render(
      <Suspense fallback={<div>Viewer suspended</div>}>
        <PdfViewer path="/test.pdf" />
      </Suspense>,
    );
  });
  expect(container.textContent).toBe("loading");
  expect(readFile).toHaveBeenCalledWith("/test.pdf");

  await act(async () => {
    resolveFile({ content: btoa(bytes), is_binary: true, size: bytes.length });
  });
  await vi.waitFor(async () => {
    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });
    expect(container.textContent).toContain("failedToLoadPdf");
  });

  expect(container.querySelectorAll("button")).toHaveLength(4);
  expect(container.textContent).not.toContain("Viewer suspended");
  expect(uncaught).not.toHaveBeenCalled();
});
