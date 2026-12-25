import { useState } from "react";
import { useTranslation } from "react-i18next";
import {
  Dialog,
  DialogContent,
  DialogDescription,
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
  const [error, setError] = useState("");

  async function handleImport() {
    if (!bindData.trim()) return;
    setError("");
    setLoading(true);
    try {
      await onImport(bindData);
      setBindData("");
      onOpenChange(false);
    } catch (err) {
      const message = err instanceof Error ? err.message : String(err);
      // Older managers prefix the panel code in both HTTP and Wails errors.
      const refused = message === "no_importable_records" || message === "panel error: no_importable_records";
      setError(refused ? t("importNothingUsable") : message);
    } finally {
      setLoading(false);
    }
  }

  return (
    <Dialog open={open} onOpenChange={loading ? undefined : onOpenChange}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>{t("importZone")}</DialogTitle>
        </DialogHeader>
        <div className="space-y-2">
          <DialogDescription>
            {t("importDescription")}
          </DialogDescription>
          <textarea
            className="flex w-full rounded-md border border-input bg-background px-3 py-2 text-sm font-mono ring-offset-background placeholder:text-muted-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-offset-2 min-h-[200px]"
            value={bindData}
            disabled={loading}
            onChange={(e) => {
              setError("");
              setBindData(e.target.value);
            }}
            placeholder={`@ 3600 IN A 192.0.2.1\nwww 3600 IN CNAME example.com.\n@ 3600 IN MX 10 mail.example.com.`}
          />
          {error && <p role="alert" className="text-sm text-destructive">{error}</p>}
        </div>
        <DialogFooter>
          <Button variant="outline" disabled={loading} onClick={() => onOpenChange(false)}>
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
