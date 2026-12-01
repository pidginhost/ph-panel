import { useState, useEffect } from "react";
import {
  Dialog,
  DialogContent,
  DialogHeader,
  DialogTitle,
  DialogFooter,
} from "@phpanel/ui/components/dialog";
import { Button } from "@phpanel/ui/components/button";
import { Input } from "@phpanel/ui/components/input";
import { Label } from "@phpanel/ui/components/label";
import { ScrollArea } from "@phpanel/ui/components/scroll-area";
import { toast } from "sonner";
import { useTableStore } from "../../stores/table.store";

interface InsertRowDialogProps {
  open: boolean;
  onClose: () => void;
}

export function InsertRowDialog({ open, onClose }: InsertRowDialogProps) {
  const { columns, primaryKeyColumns, activeTable, insertNewRow } = useTableStore();
  const [values, setValues] = useState<Record<string, string>>({});
  const [submitting, setSubmitting] = useState(false);

  // Reset form when dialog opens
  useEffect(() => {
    if (open) {
      setValues({});
      setSubmitting(false);
    }
  }, [open]);

  function handleChange(col: string, val: string) {
    setValues((prev) => ({ ...prev, [col]: val }));
  }

  async function handleSubmit(e: React.FormEvent) {
    e.preventDefault();
    setSubmitting(true);
    try {
      // Build values object, omitting empty fields (let DB use defaults)
      const row: Record<string, unknown> = {};
      for (const col of columns) {
        const val = values[col.name];
        if (val !== undefined && val !== "") {
          row[col.name] = val;
        }
      }
      await insertNewRow(row);
      toast.success("Row inserted");
      onClose();
    } catch (err) {
      toast.error(`Failed to insert: ${err}`);
    } finally {
      setSubmitting(false);
    }
  }

  return (
    <Dialog open={open} onOpenChange={(v) => !v && onClose()}>
      <DialogContent className="sm:max-w-lg">
        <form onSubmit={handleSubmit}>
          <DialogHeader>
            <DialogTitle>Insert Row into {activeTable}</DialogTitle>
          </DialogHeader>
          <ScrollArea className="max-h-[60vh] py-4">
            <div className="grid gap-3 pr-4">
              {columns.map((col) => {
                const isPK = primaryKeyColumns.includes(col.name);
                return (
                  <div key={col.name} className="grid grid-cols-3 items-center gap-3">
                    <Label className="text-right text-xs truncate" title={col.name}>
                      {col.name}
                      {isPK && <span className="text-yellow-500 ml-1" title="Primary key">🔑</span>}
                    </Label>
                    <div className="col-span-2">
                      <Input
                        className="h-8 text-sm"
                        value={values[col.name] ?? ""}
                        onChange={(e) => handleChange(col.name, e.target.value)}
                        placeholder={col.data_type}
                      />
                      <span className="text-[10px] text-muted-foreground">{col.data_type}</span>
                    </div>
                  </div>
                );
              })}
            </div>
          </ScrollArea>
          <DialogFooter>
            <Button type="button" variant="outline" onClick={onClose}>
              Cancel
            </Button>
            <Button type="submit" disabled={submitting}>
              {submitting ? "Inserting..." : "Insert"}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}
