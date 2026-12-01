import { useTranslation } from "react-i18next";
import { Loader2 } from "lucide-react";

interface PageLoaderProps {
  label?: string;
}

/**
 * Replaces the bare "Loading..." text used across pages. Centred
 * spinner + muted label so the eye lands somewhere obvious while the
 * primary fetch resolves. Sits inside the existing page chrome — the
 * caller still owns the heading + breadcrumbs.
 */
export function PageLoader({ label }: PageLoaderProps) {
  const { t } = useTranslation();
  return (
    <div role="status" className="flex items-center justify-center py-16 text-muted-foreground gap-2">
      <Loader2 className="h-4 w-4 animate-spin" aria-hidden="true" />
      {label ? <span className="text-sm">{label}</span> : <span className="sr-only">{t("common.loading")}</span>}
    </div>
  );
}
