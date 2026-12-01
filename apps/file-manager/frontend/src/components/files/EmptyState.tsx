import { useTranslation } from "react-i18next";
import { FolderOpen } from "lucide-react";

export function EmptyState() {
  const { t } = useTranslation();

  return (
    <div className="flex flex-col items-center justify-center h-full py-20 text-muted-foreground">
      <FolderOpen className="h-12 w-12 mb-3 opacity-40" />
      <p className="text-sm">{t("thisFolderIsEmpty")}</p>
    </div>
  );
}
