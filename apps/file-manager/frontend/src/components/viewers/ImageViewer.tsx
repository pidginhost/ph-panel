import { useState, useEffect } from "react";
import { useTranslation } from "react-i18next";
import { getFileAPI } from "../../lib/client";
import type { FileContent } from "../../lib/types";

interface ImageViewerProps {
  path: string;
}

export function ImageViewer({ path }: ImageViewerProps) {
  const { t } = useTranslation();
  const [content, setContent] = useState<FileContent | null>(null);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    setContent(null);
    setError(null);
    getFileAPI()
      .readFile(path)
      .then(setContent)
      .catch((err) => setError(String(err)));
  }, [path]);

  if (error) {
    return (
      <div className="flex items-center justify-center h-full text-destructive text-sm">
        {error}
      </div>
    );
  }

  if (!content) {
    return (
      <div className="flex items-center justify-center h-full text-muted-foreground text-sm">
        {t("loading")}
      </div>
    );
  }

  const ext = path.split(".").pop()?.toLowerCase() || "";
  const isSvg = ext === "svg";

  // UTF-8 SVG files come as text, everything else as base64
  const mime = isSvg ? "svg+xml" : ext === "jpg" ? "jpeg" : ext;
  const src = isSvg && !content.is_binary
    ? `data:image/svg+xml;charset=utf-8,${encodeURIComponent(content.content)}`
    : `data:image/${mime};base64,${content.content}`;

  return (
    <div className="flex items-center justify-center h-full p-4 bg-muted/30">
      <img
        src={src}
        alt={path.split("/").pop() || ""}
        className="max-w-full max-h-full object-contain rounded"
        draggable={false}
      />
    </div>
  );
}
