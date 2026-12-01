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
import { Checkbox } from "@phpanel/ui/components/checkbox";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@phpanel/ui/components/select";
import { toast } from "sonner";
import { getDatabaseAPI } from "../../lib/client";
import { useConnectionStore } from "../../stores/connection.store";
import type { AlterChange } from "../../lib/types";

const DATA_TYPES: Record<string, string[]> = {
  mysql: [
    "INT", "BIGINT", "SMALLINT", "TINYINT", "MEDIUMINT",
    "DECIMAL", "FLOAT", "DOUBLE",
    "VARCHAR", "CHAR", "TEXT", "MEDIUMTEXT", "LONGTEXT", "TINYTEXT",
    "BLOB", "MEDIUMBLOB", "LONGBLOB",
    "DATE", "DATETIME", "TIMESTAMP", "TIME", "YEAR",
    "BOOLEAN",
    "JSON",
    "ENUM", "SET",
    "BINARY", "VARBINARY",
  ],
  mariadb: [
    "INT", "BIGINT", "SMALLINT", "TINYINT", "MEDIUMINT",
    "DECIMAL", "FLOAT", "DOUBLE",
    "VARCHAR", "CHAR", "TEXT", "MEDIUMTEXT", "LONGTEXT", "TINYTEXT",
    "BLOB", "MEDIUMBLOB", "LONGBLOB",
    "DATE", "DATETIME", "TIMESTAMP", "TIME", "YEAR",
    "BOOLEAN",
    "JSON",
    "ENUM", "SET",
    "BINARY", "VARBINARY",
    "UUID",
  ],
  postgresql: [
    "integer", "bigint", "smallint",
    "serial", "bigserial",
    "numeric", "decimal", "real", "double precision",
    "varchar", "char", "text",
    "boolean",
    "date", "timestamp", "timestamptz", "time", "timetz", "interval",
    "uuid",
    "json", "jsonb",
    "bytea",
    "inet", "cidr", "macaddr",
    "point", "line", "polygon",
    "tsvector", "tsquery",
    "xml",
    "money",
    "int4range", "int8range", "numrange", "tsrange", "tstzrange", "daterange",
  ],
  sqlite: [
    "INTEGER", "REAL", "TEXT", "BLOB", "NUMERIC",
  ],
};

const NEEDS_LENGTH = new Set([
  "VARCHAR", "CHAR", "BINARY", "VARBINARY",
  "varchar", "char",
]);

const NEEDS_PRECISION = new Set([
  "DECIMAL", "numeric", "decimal",
]);

interface AddColumnDialogProps {
  open: boolean;
  onClose: () => void;
  database: string;
  table: string;
  onSuccess: () => void;
}

export function AddColumnDialog({ open, onClose, database, table, onSuccess }: AddColumnDialogProps) {
  const { driverName } = useConnectionStore();
  const [name, setName] = useState("");
  const [dataType, setDataType] = useState("");
  const [length, setLength] = useState("");
  const [precision, setPrecision] = useState("");
  const [scale, setScale] = useState("");
  const [nullable, setNullable] = useState(true);
  const [defaultValue, setDefaultValue] = useState("");
  const [autoIncrement, setAutoIncrement] = useState(false);
  const [comment, setComment] = useState("");
  const [submitting, setSubmitting] = useState(false);

  const types = DATA_TYPES[driverName] || DATA_TYPES["postgresql"];
  const showLength = NEEDS_LENGTH.has(dataType);
  const showPrecision = NEEDS_PRECISION.has(dataType);
  const showAutoIncrement = driverName === "mysql" || driverName === "mariadb";
  const showComment = driverName !== "sqlite";

  useEffect(() => {
    if (open) {
      setName("");
      setDataType(types[0] || "");
      setLength("");
      setPrecision("");
      setScale("");
      setNullable(true);
      setDefaultValue("");
      setAutoIncrement(false);
      setComment("");
      setSubmitting(false);
    }
  }, [open, types]);

  async function handleSubmit(e: React.FormEvent) {
    e.preventDefault();
    if (!name.trim() || !dataType) return;

    setSubmitting(true);
    try {
      let fullType = dataType;
      if (showLength && length) {
        fullType += `(${length})`;
      } else if (showPrecision && precision) {
        fullType += scale ? `(${precision},${scale})` : `(${precision})`;
      }

      const change: AlterChange = {
        type: "add_column",
        column: {
          name: name.trim(),
          data_type: fullType,
          nullable,
          auto_increment: autoIncrement,
          ...(defaultValue ? { default_value: defaultValue } : {}),
          ...(comment ? { comment } : {}),
        },
      };

      await getDatabaseAPI().alterTable(database, table, [change]);
      toast.success(`Column "${name}" added`);
      onSuccess();
      onClose();
    } catch (err) {
      toast.error(`Failed to add column: ${err}`);
    } finally {
      setSubmitting(false);
    }
  }

  return (
    <Dialog open={open} onOpenChange={(v) => !v && onClose()}>
      <DialogContent className="sm:max-w-md">
        <form onSubmit={handleSubmit}>
          <DialogHeader>
            <DialogTitle>Add Column to {table}</DialogTitle>
          </DialogHeader>

          <div className="grid gap-3 py-4">
            <div className="grid grid-cols-4 items-center gap-3">
              <Label className="text-right text-xs">Name</Label>
              <Input
                className="col-span-3 h-8 text-sm"
                value={name}
                onChange={(e) => setName(e.target.value)}
                placeholder="column_name"
                autoFocus
              />
            </div>

            <div className="grid grid-cols-4 items-center gap-3">
              <Label className="text-right text-xs">Type</Label>
              <Select value={dataType} onValueChange={setDataType}>
                <SelectTrigger className="col-span-3 h-8 text-sm">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {types.map((t) => (
                    <SelectItem key={t} value={t}>{t}</SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>

            {showLength && (
              <div className="grid grid-cols-4 items-center gap-3">
                <Label className="text-right text-xs">Length</Label>
                <Input
                  className="col-span-3 h-8 text-sm"
                  type="number"
                  value={length}
                  onChange={(e) => setLength(e.target.value)}
                  placeholder="255"
                />
              </div>
            )}

            {showPrecision && (
              <div className="grid grid-cols-4 items-center gap-3">
                <Label className="text-right text-xs">Precision</Label>
                <Input
                  className="col-span-1 h-8 text-sm"
                  type="number"
                  value={precision}
                  onChange={(e) => setPrecision(e.target.value)}
                  placeholder="10"
                />
                <Label className="text-right text-xs">Scale</Label>
                <Input
                  className="col-span-1 h-8 text-sm"
                  type="number"
                  value={scale}
                  onChange={(e) => setScale(e.target.value)}
                  placeholder="2"
                />
              </div>
            )}

            <div className="grid grid-cols-4 items-center gap-3">
              <Label className="text-right text-xs">Nullable</Label>
              <div className="col-span-3 flex items-center">
                <Checkbox
                  checked={nullable}
                  onCheckedChange={(v) => setNullable(v === true)}
                />
              </div>
            </div>

            <div className="grid grid-cols-4 items-center gap-3">
              <Label className="text-right text-xs">Default</Label>
              <Input
                className="col-span-3 h-8 text-sm"
                value={defaultValue}
                onChange={(e) => setDefaultValue(e.target.value)}
                placeholder="NULL"
              />
            </div>

            {showAutoIncrement && (
              <div className="grid grid-cols-4 items-center gap-3">
                <Label className="text-right text-xs">Auto Inc</Label>
                <div className="col-span-3 flex items-center">
                  <Checkbox
                    checked={autoIncrement}
                    onCheckedChange={(v) => setAutoIncrement(v === true)}
                  />
                </div>
              </div>
            )}

            {showComment && (
              <div className="grid grid-cols-4 items-center gap-3">
                <Label className="text-right text-xs">Comment</Label>
                <Input
                  className="col-span-3 h-8 text-sm"
                  value={comment}
                  onChange={(e) => setComment(e.target.value)}
                />
              </div>
            )}
          </div>

          <DialogFooter>
            <Button type="button" variant="outline" onClick={onClose}>
              Cancel
            </Button>
            <Button type="submit" disabled={submitting || !name.trim()}>
              {submitting ? "Adding..." : "Add Column"}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}
