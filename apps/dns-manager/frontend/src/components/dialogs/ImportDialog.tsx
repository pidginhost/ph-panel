import { useState } from "react";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";
import {
  Dialog,
  DialogContent,
  DialogHeader,
  DialogTitle,
  DialogFooter,
} from "@phpanel/ui/components/dialog";
import { Button } from "@phpanel/ui/components/button";

interface ImportDialogProps {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  onImport: (bindData: string) => Promise<void>;
}

export function ImportDialog({
  open,
  onOpenChange,
  onImport,
}: ImportDialogProps) {
  const { t } = useTranslation();
  const [bindData, setBindData] = useState("");
  const [loading, setLoading] = useState(false);

  async function handleImport() {
    if (!bindData.trim()) return;
    setLoading(true);
    try {
      await onImport(bindData);
      setBindData("");
      onOpenChange(false);
    } catch (err) {
      toast.error(`${err}`.includes("no_importable_records") ? t("importNothingUsable") : `${err}`);
    } finally {
      setLoading(false);
    }
  }

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>{t("importZone")}</DialogTitle>
        </DialogHeader>
        <div className="space-y-2">
          <p className="text-sm text-muted-foreground">
            {t("importDescription")}
          </p>
          <textarea
            className="flex w-full rounded-md border border-input bg-background px-3 py-2 text-sm font-mono ring-offset-background placeholder:text-muted-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-offset-2 min-h-[200px]"
            value={bindData}
            onChange={(e) => setBindData(e.target.value)}
            placeholder={`@ 3600 IN A 192.0.2.1\nwww 3600 IN CNAME example.com.\n@ 3600 IN MX 10 mail.example.com.`}
          />
        </div>
        <DialogFooter>
          <Button variant="outline" onClick={() => onOpenChange(false)}>
            {t("cancel")}
          </Button>
          <Button onClick={handleImport} disabled={loading || !bindData.trim()}>
            {loading ? t("importing") : t("import")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
