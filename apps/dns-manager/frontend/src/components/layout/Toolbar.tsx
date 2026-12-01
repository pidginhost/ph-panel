import { useTranslation } from "react-i18next";
import { useDNSStore } from "../../stores/dns.store";
import { useUiStore } from "../../stores/ui.store";
import { Button } from "@phpanel/ui/components/button";
import { RefreshCw, Upload, Download } from "lucide-react";

export function Toolbar() {
  const { t } = useTranslation();
  const selectedZone = useDNSStore((s) => s.selectedZone);
  const fetchRecords = useDNSStore((s) => s.fetchRecords);
  const isLoading = useDNSStore((s) => s.isLoading);
  const openDialog = useUiStore((s) => s.openDialog);

  if (!selectedZone) return null;

  return (
    <div className="flex items-center gap-2 px-3 py-1.5 border-b bg-muted/20">
      <span className="text-sm font-medium truncate">{selectedZone.name}</span>
      <div className="flex-1" />
      <Button
        variant="ghost"
        size="sm"
        onClick={() => openDialog("import-zone")}
      >
        <Upload className="h-3.5 w-3.5 mr-1" />
        {t("import")}
      </Button>
      <Button
        variant="ghost"
        size="sm"
        onClick={() => openDialog("export-zone")}
      >
        <Download className="h-3.5 w-3.5 mr-1" />
        {t("export")}
      </Button>
      <Button
        variant="ghost"
        size="icon"
        className="h-7 w-7"
        onClick={() => fetchRecords(selectedZone.id)}
        disabled={isLoading}
      >
        <RefreshCw className={`h-3.5 w-3.5 ${isLoading ? "animate-spin" : ""}`} />
      </Button>
    </div>
  );
}
