import { useState, useEffect, useRef, useCallback, useMemo } from "react";
import { useTranslation } from "react-i18next";
import { Document, Page, pdfjs } from "react-pdf";
import "react-pdf/dist/Page/AnnotationLayer.css";
import "react-pdf/dist/Page/TextLayer.css";
// eslint-disable-next-line @typescript-eslint/ban-ts-comment
// @ts-ignore – Vite raw import of the worker source
import pdfjsWorkerSrc from "pdfjs-dist/build/pdf.worker.min.mjs?raw";
import { Button } from "@phpanel/ui/components/button";
import { ChevronLeft, ChevronRight, ZoomIn, ZoomOut } from "lucide-react";
import { getFileAPI } from "../../lib/client";
import type { FileContent } from "../../lib/types";

// Create a blob URL from the inlined worker source so it works offline in Wails
const workerBlob = new Blob([pdfjsWorkerSrc], { type: "application/javascript" });
pdfjs.GlobalWorkerOptions.workerSrc = URL.createObjectURL(workerBlob);

interface PdfViewerProps {
  path: string;
}

export function PdfViewer({ path }: PdfViewerProps) {
  const { t } = useTranslation();
  const [content, setContent] = useState<FileContent | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [numPages, setNumPages] = useState(0);
  const [currentPage, setCurrentPage] = useState(1);
  const [scale, setScale] = useState(1.2);
  const containerRef = useRef<HTMLDivElement>(null);

  useEffect(() => {
    setContent(null);
    setError(null);
    setCurrentPage(1);
    getFileAPI()
      .readFile(path)
      .then(setContent)
      .catch((err) => setError(String(err)));
  }, [path]);

  const onDocumentLoadSuccess = useCallback(({ numPages: n }: { numPages: number }) => {
    setNumPages(n);
  }, []);

  // Decode base64 to Uint8Array for react-pdf — must be before any early returns
  const pdfData = useMemo(() => {
    if (!content) return null;
    const raw = atob(content.content);
    const bytes = new Uint8Array(raw.length);
    for (let i = 0; i < raw.length; i++) {
      bytes[i] = raw.charCodeAt(i);
    }
    return { data: bytes };
  }, [content]);

  if (error) {
    return (
      <div className="flex items-center justify-center h-full text-destructive text-sm">
        {error}
      </div>
    );
  }

  if (!content || !pdfData) {
    return (
      <div className="flex items-center justify-center h-full text-muted-foreground text-sm">
        {t("loading")}
      </div>
    );
  }

  return (
    <div className="flex flex-col h-full">
      <div className="flex items-center justify-center gap-2 px-3 py-1.5 border-b bg-muted/30 shrink-0">
        <Button
          variant="ghost"
          size="icon-sm"
          onClick={() => setCurrentPage((p) => Math.max(1, p - 1))}
          disabled={currentPage <= 1}
        >
          <ChevronLeft className="h-4 w-4" />
        </Button>
        <span className="text-xs text-muted-foreground min-w-[80px] text-center">
          {currentPage} / {numPages}
        </span>
        <Button
          variant="ghost"
          size="icon-sm"
          onClick={() => setCurrentPage((p) => Math.min(numPages, p + 1))}
          disabled={currentPage >= numPages}
        >
          <ChevronRight className="h-4 w-4" />
        </Button>
        <div className="w-px h-4 bg-border mx-1" />
        <Button
          variant="ghost"
          size="icon-sm"
          onClick={() => setScale((s) => Math.max(0.5, s - 0.2))}
        >
          <ZoomOut className="h-4 w-4" />
        </Button>
        <span className="text-xs text-muted-foreground min-w-[40px] text-center">
          {Math.round(scale * 100)}%
        </span>
        <Button
          variant="ghost"
          size="icon-sm"
          onClick={() => setScale((s) => Math.min(3, s + 0.2))}
        >
          <ZoomIn className="h-4 w-4" />
        </Button>
      </div>
      <div ref={containerRef} className="flex-1 min-h-0 overflow-auto flex justify-center p-4 bg-muted/30">
        <Document
          file={pdfData}
          suspense={false}
          onLoadSuccess={onDocumentLoadSuccess}
          loading={
            <div className="text-muted-foreground text-sm">{t("loading")}</div>
          }
          error={
            <div className="text-destructive text-sm">{t("failedToLoadPdf")}</div>
          }
        >
          <Page
            pageNumber={currentPage}
            scale={scale}
            renderTextLayer={true}
            renderAnnotationLayer={true}
          />
        </Document>
      </div>
    </div>
  );
}
