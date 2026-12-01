import { lazy, Suspense } from "react";
import { useTranslation } from "react-i18next";
import {
  Dialog,
  DialogContent,
  DialogHeader,
  DialogTitle,
} from "@phpanel/ui/components/dialog";
import { getFileViewerType } from "../../lib/file-types";
import { isDesktop } from "../../lib/runtime";

const ImageViewer = lazy(() =>
  import("./ImageViewer").then((m) => ({ default: m.ImageViewer })),
);
const CodeEditor = lazy(() =>
  import("./CodeEditor").then((m) => ({ default: m.CodeEditor })),
);
const PdfViewer = lazy(() =>
  import("./PdfViewer").then((m) => ({ default: m.PdfViewer })),
);

interface FileViewerProps {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  path: string;
}

function ViewerFallback() {
  const { t } = useTranslation();
  return (
    <div className="flex items-center justify-center h-full text-muted-foreground text-sm">
      {t("loading")}
    </div>
  );
}

export function FileViewer({ open, onOpenChange, path }: FileViewerProps) {
  const { t } = useTranslation();
  const fileName = path.split("/").pop() || path;
  const viewerType = getFileViewerType(fileName);

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent
        className={`!max-w-none !w-screen !left-0 !translate-x-0 !translate-y-0 flex flex-col !p-0 !gap-0 !rounded-none !border-none ${isDesktop ? "!top-10 !h-[calc(100vh-2.5rem)]" : "!top-0 !h-screen"}`}
      >
        <DialogHeader className="px-4 py-2 border-b shrink-0">
          <DialogTitle className="text-sm truncate">{fileName}</DialogTitle>
        </DialogHeader>
        <div className="flex-1 min-h-0">
          <Suspense fallback={<ViewerFallback />}>
            {viewerType === "image" && <ImageViewer path={path} />}
            {viewerType === "code" && <CodeEditor path={path} />}
            {viewerType === "pdf" && <PdfViewer path={path} />}
          </Suspense>
          {viewerType === "office" && (
            <div className="flex items-center justify-center h-full text-muted-foreground text-sm">
              {t("officeViewerNotSupported")}
            </div>
          )}
          {viewerType === null && (
            <div className="flex items-center justify-center h-full text-muted-foreground text-sm">
              {t("cannotOpenFileType")}
            </div>
          )}
        </div>
      </DialogContent>
    </Dialog>
  );
}
