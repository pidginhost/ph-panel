import { expect, it } from "vitest";
import workerPackage from "pdfjs-dist/package.json";
import reactPdfPackage from "react-pdf/package.json";

it("inlines the pdf.js worker that react-pdf's API expects", () => {
  // PdfViewer loads the worker from our pdfjs-dist; react-pdf runs its own.
  expect(workerPackage.version).toBe(reactPdfPackage.dependencies["pdfjs-dist"]);
});
