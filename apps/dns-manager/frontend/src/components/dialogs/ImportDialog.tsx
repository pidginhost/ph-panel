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
import type { ImportPreview } from "../../lib/types";

interface ImportDialogProps {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  zoneName: string;
  onPreview: (bindData: string) => Promise<ImportPreview>;
  onImport: (bindData: string, expectedReplace: number | null) => Promise<void>;
}

export function ImportDialog({
  open,
  onOpenChange,
  zoneName,
  onPreview,
  onImport,
}: ImportDialogProps) {
  const { t } = useTranslation();
  const [bindData, setBindData] = useState("");
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState("");
  const [preview, setPreview] = useState<ImportPreview | null>(null);

  const nothingUsable = !!preview?.counted && preview.import === 0;
  const confirming = preview !== null && !nothingUsable;
  const skipped = preview?.skipped ?? [];

  async function handleImport() {
    if (!bindData.trim()) return;
    setError("");
    setLoading(true);
    try {
      const next = confirming ? preview : await onPreview(bindData);
      if (!confirming && next.replaces) {
        const harmless = next.counted && next.import > 0 && next.replace === 0 && !next.skipped?.length;
        if (!harmless) {
          setPreview(next);
          if (next.counted && next.import === 0) setError(t("importNothingUsable"));
          return;
        }
      }
      await onImport(bindData, next.counted ? next.replace : null);
      setBindData("");
      setPreview(null);
      onOpenChange(false);
    } catch (err) {
      const message = err instanceof Error ? err.message : String(err);
      // Older managers prefix the panel code in both HTTP and Wails errors.
      const refused = message === "no_importable_records" || message === "panel error: no_importable_records";
      const changed = message === "dns_import_changed" || message === "panel error: dns_import_changed";
      setError(changed ? t("importChanged") : refused ? t("importNothingUsable") : message);
      setPreview(null);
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
            {confirming ? t("importReplaces", { zone: zoneName }) : t("importDescription")}
          </DialogDescription>
          {confirming && preview.counted && (
            <ul className="text-sm">
              <li>{t("importCount", { count: preview.import })}</li>
              <li>{t("importDeletes", { count: preview.replace })}</li>
            </ul>
          )}
          {confirming && !preview.counted && <p className="text-sm">{t("importUnknown")}</p>}
          {!confirming && <textarea
            className="flex w-full rounded-md border border-input bg-background px-3 py-2 text-sm font-mono ring-offset-background placeholder:text-muted-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-offset-2 min-h-[200px]"
            value={bindData}
            disabled={loading}
            onChange={(e) => {
              setError("");
              setPreview(null);
              setBindData(e.target.value);
            }}
            placeholder={`@ 3600 IN A 192.0.2.1\nwww 3600 IN CNAME example.com.\n@ 3600 IN MX 10 mail.example.com.`}
          />}
          {skipped.length > 0 && (
            <div className="space-y-1 text-sm">
              <p>{t("importSkips", { count: skipped.length })}</p>
              <ul className="max-h-40 overflow-y-auto rounded-md border border-input p-2 text-xs">
                {skipped.map((r, i) => (
                  <li key={i} className="break-all">
                    <span className="font-mono">{r.name} {r.type} {r.content}</span>: {r.reason}
                  </li>
                ))}
              </ul>
            </div>
          )}
          {error && <p role="alert" className="text-sm text-destructive">{error}</p>}
        </div>
        <DialogFooter>
          <Button variant="outline" disabled={loading} onClick={() => (confirming ? setPreview(null) : onOpenChange(false))}>
            {confirming ? t("back") : t("cancel")}
          </Button>
          <Button
            variant={confirming ? "destructive" : "default"}
            onClick={(event) => {
              // A fast preview can finish between clicks of a double click.
              if (confirming && event.detail > 1) return;
              void handleImport();
            }}
            disabled={loading || !bindData.trim()}
          >
            {loading ? t("importing") : confirming ? t("importReplace") : t("import")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
