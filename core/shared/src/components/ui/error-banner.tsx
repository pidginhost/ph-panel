import { useTranslation } from "react-i18next";
import { Button } from "@phpanel/ui/components/button";

/** ErrorBanner shows a failed load, in place of the content or above rows kept from before, with a retry. */
export function ErrorBanner({ message, onRetry }: { message: string; onRetry?: () => void }) {
  const { t } = useTranslation();
  return (
    <div
      role="alert"
      className="mb-4 flex items-center justify-between gap-3 rounded border border-destructive bg-destructive/10 p-3 text-sm text-destructive"
    >
      <span>{message}</span>
      {onRetry ? (
        <Button type="button" size="sm" variant="outline" onClick={onRetry}>{t("common.retry")}</Button>
      ) : null}
    </div>
  );
}
