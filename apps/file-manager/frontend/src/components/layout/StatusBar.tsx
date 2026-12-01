import { useState, useEffect } from "react";
import { useTranslation } from "react-i18next";
import { useFileStore } from "../../stores/file.store";
import { useSelectionStore } from "../../stores/selection.store";
import { formatFileSize } from "../../lib/format";
import { apiPath } from "../../lib/api-path";

export function StatusBar() {
  const { t } = useTranslation();
  const files = useFileStore((s) => s.files);
  const currentPath = useFileStore((s) => s.currentPath);
  const selectedPaths = useSelectionStore((s) => s.selectedPaths);
  const [version, setVersion] = useState<string | null>(null);

  useEffect(() => {
    fetch(apiPath("/api/info"))
      .then((r) => r.json())
      .then((d) => setVersion(d.version))
      .catch(() => {});
  }, []);

  const selectedCount = selectedPaths.size;
  const totalCount = files.length;
  const selectedSize = files
    .filter((f) => selectedPaths.has(f.path))
    .reduce((sum, f) => sum + f.size, 0);

  return (
    <div className="flex items-center justify-between px-3 py-1 border-t text-xs text-muted-foreground bg-background">
      <span>
        {t("itemCount", { count: totalCount })}
        {selectedCount > 0 && (
          <span>
            {" "}
            &middot; {t("selectedCount", { count: selectedCount })} ({formatFileSize(selectedSize)})
          </span>
        )}
      </span>
      <div className="flex items-center gap-3 ml-4">
        <span className="truncate">{currentPath}</span>
        {version && <span className="shrink-0">v{version.replace(/^v/, "")}</span>}
      </div>
    </div>
  );
}
