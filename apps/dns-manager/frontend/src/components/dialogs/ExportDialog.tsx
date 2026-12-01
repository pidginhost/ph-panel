import { useState, useEffect } from "react";
import { useTranslation } from "react-i18next";
import { useDNSStore } from "../../stores/dns.store";
import { getDNSAPI } from "../../lib/client";
import {
  Dialog,
  DialogContent,
  DialogHeader,
  DialogTitle,
  DialogFooter,
} from "@phpanel/ui/components/dialog";
import { Button } from "@phpanel/ui/components/button";
import { toast } from "sonner";

interface ExportDialogProps {
  open: boolean;
  onOpenChange: (open: boolean) => void;
}

export function ExportDialog({ open, onOpenChange }: ExportDialogProps) {
  const { t } = useTranslation();
  const selectedZone = useDNSStore((s) => s.selectedZone);
  const [bindData, setBindData] = useState("");
  const [loading, setLoading] = useState(false);

  useEffect(() => {
    if (open && selectedZone) {
      setLoading(true);
      getDNSAPI()
        .exportZone(selectedZone.id)
        .then(setBindData)
        .catch(() => setBindData(""))
        .finally(() => setLoading(false));
    }
  }, [open, selectedZone]);

  function handleCopy() {
    navigator.clipboard.writeText(bindData);
    toast.success(t("copiedToClipboard"));
  }

  function handleDownload() {
    const blob = new Blob([bindData], { type: "text/plain" });
    const url = URL.createObjectURL(blob);
    const a = document.createElement("a");
    a.href = url;
    a.download = `${selectedZone?.name || "zone"}.txt`;
    a.click();
    URL.revokeObjectURL(url);
  }

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>
            {t("exportZone")} — {selectedZone?.name}
          </DialogTitle>
        </DialogHeader>
        <div className="space-y-2">
          {loading ? (
            <p className="text-sm text-muted-foreground">{t("loading")}</p>
          ) : (
            <textarea
              className="flex w-full rounded-md border border-input bg-muted/30 px-3 py-2 text-xs font-mono ring-offset-background focus-visible:outline-none min-h-[250px]"
              value={bindData}
              readOnly
            />
          )}
        </div>
        <DialogFooter className="gap-2">
          <Button variant="outline" onClick={handleCopy} disabled={!bindData}>
            {t("copyToClipboard")}
          </Button>
          <Button onClick={handleDownload} disabled={!bindData}>
            {t("download")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
