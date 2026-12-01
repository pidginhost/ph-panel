import { useState } from "react";
import { Button } from "@phpanel/ui/components/button";
import { Input } from "@phpanel/ui/components/input";
import { Label } from "@phpanel/ui/components/label";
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
import { Plus, Trash2 } from "lucide-react";
import { getDatabaseAPI } from "../../lib/client";
import { useDatabaseStore } from "../../stores/database.store";
import type { ColumnDef, TableDefinition } from "../../lib/types";

interface Props {
  open: boolean;
  onClose: () => void;
  database: string;
}

const emptyColumn = (): ColumnDef => ({
  name: "",
  data_type: "VARCHAR",
  length: 255,
  nullable: true,
  auto_increment: false,
  comment: "",
});

export function CreateTableDialog({ open, onClose, database }: Props) {
  const [tableName, setTableName] = useState("");
  const [columns, setColumns] = useState<ColumnDef[]>([
    { name: "id", data_type: "BIGINT", nullable: false, auto_increment: true, length: undefined },
    emptyColumn(),
  ]);
  const [primaryKey, setPrimaryKey] = useState<string[]>(["id"]);
  const [engine, setEngine] = useState("InnoDB");
  const [error, setError] = useState("");
  const [creating, setCreating] = useState(false);
  const { selectDatabase } = useDatabaseStore();

  const addColumn = () => setColumns([...columns, emptyColumn()]);
  const removeColumn = (idx: number) => setColumns(columns.filter((_, i) => i !== idx));
  const updateColumn = (idx: number, partial: Partial<ColumnDef>) => {
    setColumns(columns.map((c, i) => (i === idx ? { ...c, ...partial } : c)));
  };

  const handleCreate = async () => {
    if (!tableName.trim()) {
      setError("Table name is required");
      return;
    }
    if (columns.filter((c) => c.name).length === 0) {
      setError("At least one column is required");
      return;
    }

    setCreating(true);
    setError("");
    try {
      const def: TableDefinition = {
        name: tableName,
        columns: columns.filter((c) => c.name),
        primary_key: primaryKey.filter((pk) => columns.some((c) => c.name === pk)),
        indexes: [],
        foreign_keys: [],
        engine,
        charset: "utf8mb4",
        collation: "",
        comment: "",
      };
      await getDatabaseAPI().createTable(database, def);
      await selectDatabase(database);
      setTableName("");
      setColumns([
        { name: "id", data_type: "BIGINT", nullable: false, auto_increment: true, length: undefined },
        emptyColumn(),
      ]);
      onClose();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setCreating(false);
    }
  };

  return (
    <Dialog open={open} onOpenChange={(v) => !v && onClose()}>
      <DialogContent className="sm:max-w-lg max-h-[80vh] overflow-y-auto">
        <DialogHeader>
          <DialogTitle>Create Table in {database}</DialogTitle>
        </DialogHeader>
        <div className="grid gap-3 py-2">
          <div className="grid grid-cols-2 gap-2">
            <div className="grid gap-1.5">
              <Label>Table Name</Label>
              <Input
                value={tableName}
                onChange={(e) => setTableName(e.target.value)}
                placeholder="users"
                autoFocus
              />
            </div>
            <div className="grid gap-1.5">
              <Label>Engine</Label>
              <Select value={engine} onValueChange={setEngine}>
                <SelectTrigger><SelectValue /></SelectTrigger>
                <SelectContent>
                  <SelectItem value="InnoDB">InnoDB</SelectItem>
                  <SelectItem value="MyISAM">MyISAM</SelectItem>
                </SelectContent>
              </Select>
            </div>
          </div>

          {/* Columns */}
          <Label>Columns</Label>
          <div className="border rounded overflow-hidden">
            <div className="grid grid-cols-[1fr_120px_60px_40px_32px] gap-1 p-1.5 bg-muted/50 text-xs font-medium">
              <span>Name</span>
              <span>Type</span>
              <span>Length</span>
              <span>Null</span>
              <span></span>
            </div>
            {columns.map((col, idx) => (
              <div key={idx} className="grid grid-cols-[1fr_120px_60px_40px_32px] gap-1 p-1.5 border-t items-center">
                <Input
                  className="h-7 text-xs"
                  value={col.name}
                  onChange={(e) => updateColumn(idx, { name: e.target.value })}
                  placeholder="column_name"
                />
                <Input
                  className="h-7 text-xs"
                  value={col.data_type}
                  onChange={(e) => updateColumn(idx, { data_type: e.target.value })}
                  placeholder="VARCHAR"
                />
                <Input
                  className="h-7 text-xs"
                  type="number"
                  value={col.length ?? ""}
                  onChange={(e) => updateColumn(idx, { length: e.target.value ? parseInt(e.target.value) : undefined })}
                />
                <input
                  type="checkbox"
                  checked={col.nullable}
                  onChange={(e) => updateColumn(idx, { nullable: e.target.checked })}
                  className="mx-auto"
                />
                <button
                  className="p-1 hover:bg-destructive/10 rounded text-muted-foreground hover:text-destructive"
                  onClick={() => removeColumn(idx)}
                >
                  <Trash2 className="w-3.5 h-3.5" />
                </button>
              </div>
            ))}
            <button
              className="flex items-center gap-1 w-full px-3 py-1.5 text-xs text-muted-foreground hover:bg-muted/50 border-t"
              onClick={addColumn}
            >
              <Plus className="w-3 h-3" /> Add Column
            </button>
          </div>

          <div className="grid gap-1.5">
            <Label>Primary Key (comma-separated column names)</Label>
            <Input
              value={primaryKey.join(", ")}
              onChange={(e) =>
                setPrimaryKey(e.target.value.split(",").map((s) => s.trim()).filter(Boolean))
              }
              placeholder="id"
            />
          </div>

          {error && <p className="text-xs text-destructive">{error}</p>}
        </div>
        <DialogFooter>
          <Button variant="outline" size="sm" onClick={onClose}>Cancel</Button>
          <Button size="sm" onClick={handleCreate} disabled={creating}>
            {creating ? "Creating..." : "Create Table"}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
