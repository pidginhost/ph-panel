import { useState } from "react";
import { Button } from "@phpanel/ui/components/button";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@phpanel/ui/components/select";
import {
  Dialog,
  DialogContent,
  DialogHeader,
  DialogTitle,
  DialogFooter,
} from "@phpanel/ui/components/dialog";
import { getDatabaseAPI } from "../../lib/client";
import { useTableStore } from "../../stores/table.store";

interface Props {
  open: boolean;
  onClose: () => void;
}

export function ExportDialog({ open, onClose }: Props) {
  const { activeDatabase, activeTable } = useTableStore();
  const [format, setFormat] = useState("csv");
  const [exporting, setExporting] = useState(false);
  const [error, setError] = useState("");

  const handleExport = async () => {
    if (!activeDatabase || !activeTable) return;
    setExporting(true);
    setError("");
    try {
      const api = getDatabaseAPI();
      let content: string;
      let filename: string;
      let mimeType: string;

      if (format === "csv") {
        content = await api.exportTableCSV(activeDatabase, activeTable);
        filename = `${activeTable}.csv`;
        mimeType = "text/csv";
      } else {
        content = await api.exportTableSQL(activeDatabase, activeTable);
        filename = `${activeTable}.sql`;
        mimeType = "text/sql";
      }

      // Browser download
      const blob = new Blob([content], { type: mimeType });
      const url = URL.createObjectURL(blob);
      const a = document.createElement("a");
      a.href = url;
      a.download = filename;
      a.click();
      URL.revokeObjectURL(url);
      onClose();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setExporting(false);
    }
  };

  return (
    <Dialog open={open} onOpenChange={(v) => !v && onClose()}>
      <DialogContent className="sm:max-w-xs">
        <DialogHeader>
          <DialogTitle>Export {activeTable}</DialogTitle>
        </DialogHeader>
        <div className="grid gap-3 py-2">
          <Select value={format} onValueChange={setFormat}>
            <SelectTrigger>
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="csv">CSV</SelectItem>
              <SelectItem value="sql">SQL (INSERT statements)</SelectItem>
            </SelectContent>
          </Select>
          {error && <p className="text-xs text-destructive">{error}</p>}
        </div>
        <DialogFooter>
          <Button variant="outline" size="sm" onClick={onClose}>Cancel</Button>
          <Button size="sm" onClick={handleExport} disabled={exporting}>
            {exporting ? "Exporting..." : "Export"}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
