import { useTranslation } from "react-i18next";
import { toast } from "sonner";
import { Copy } from "lucide-react";
import { Button } from "@phpanel/ui/components/button";

export function CopyButton({ value }: { value: string }) {
  const { t } = useTranslation();

  async function copy() {
    try {
      await navigator.clipboard.writeText(value);
      toast.success(t("common.copied", { value }));
    } catch {
      toast.error(t("common.copyFailed"));
    }
  }

  return (
    <Button
      type="button"
      variant="ghost"
      size="icon-sm"
      aria-label={t("common.copyValue", { value })}
      title={t("common.copyValue", { value })}
      onClick={() => void copy()}
    >
      <Copy className="h-3.5 w-3.5" aria-hidden />
    </Button>
  );
}
