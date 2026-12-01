import { useState } from "react";
import { Button } from "@phpanel/ui/components/button";
import { Input } from "@phpanel/ui/components/input";
import {
  Dialog,
  DialogContent,
  DialogHeader,
  DialogTitle,
  DialogDescription,
  DialogFooter,
} from "@phpanel/ui/components/dialog";
import { getDatabaseAPI } from "../../lib/client";
import { useDatabaseStore } from "../../stores/database.store";
import { useTableStore } from "../../stores/table.store";

interface Props {
  open: boolean;
  onClose: () => void;
  type: "database" | "table";
  name: string;
  database: string;
}

export function DropConfirmDialog({ open, onClose, type, name, database }: Props) {
  const [confirmText, setConfirmText] = useState("");
  const [error, setError] = useState("");
  const [dropping, setDropping] = useState(false);
  const { fetchDatabases, selectDatabase } = useDatabaseStore();
  const { reset: resetTable } = useTableStore();

  const handleDrop = async () => {
    if (confirmText !== name) {
      setError("Name does not match");
      return;
    }
    setDropping(true);
    setError("");
    try {
      const api = getDatabaseAPI();
      if (type === "database") {
        await api.dropDatabase(name);
        await fetchDatabases();
      } else {
        await api.dropTable(database, name);
        await selectDatabase(database);
        resetTable();
      }
      setConfirmText("");
      onClose();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setDropping(false);
    }
  };

  return (
    <Dialog open={open} onOpenChange={(v) => { if (!v) { setConfirmText(""); onClose(); } }}>
      <DialogContent className="sm:max-w-sm">
        <DialogHeader>
          <DialogTitle>Drop {type === "database" ? "Database" : "Table"}</DialogTitle>
          <DialogDescription>
            This will permanently delete <strong>{name}</strong>. Type the name to confirm.
          </DialogDescription>
        </DialogHeader>
        <div className="grid gap-3 py-2">
          <Input
            value={confirmText}
            onChange={(e) => setConfirmText(e.target.value)}
            placeholder={name}
            autoFocus
          />
          {error && <p className="text-xs text-destructive">{error}</p>}
        </div>
        <DialogFooter>
          <Button variant="outline" size="sm" onClick={onClose}>Cancel</Button>
          <Button
            variant="destructive"
            size="sm"
            onClick={handleDrop}
            disabled={dropping || confirmText !== name}
          >
            {dropping ? "Dropping..." : "Drop"}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
