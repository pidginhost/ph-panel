import { useState, useEffect } from "react";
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
import { getDatabaseAPI } from "../../lib/client";
import { useDatabaseStore } from "../../stores/database.store";
import { useConnectionStore } from "../../stores/connection.store";

interface Props {
  open: boolean;
  onClose: () => void;
}

const CHARSETS: Record<string, { values: string[]; default: string }> = {
  mysql: {
    values: ["utf8mb4", "utf8mb3", "utf8", "latin1", "ascii", "binary"],
    default: "utf8mb4",
  },
  mariadb: {
    values: ["utf8mb4", "utf8mb3", "utf8", "latin1", "ascii", "binary"],
    default: "utf8mb4",
  },
  postgresql: {
    values: ["UTF8", "LATIN1", "LATIN2", "LATIN9", "WIN1252", "SQL_ASCII"],
    default: "UTF8",
  },
  sqlite: { values: [], default: "" },
};

const COLLATIONS: Record<string, string[]> = {
  mysql: [
    "",
    "utf8mb4_unicode_ci",
    "utf8mb4_general_ci",
    "utf8mb4_bin",
    "utf8_general_ci",
    "latin1_swedish_ci",
  ],
  mariadb: [
    "",
    "utf8mb4_unicode_ci",
    "utf8mb4_general_ci",
    "utf8mb4_bin",
    "utf8_general_ci",
    "latin1_swedish_ci",
  ],
  postgresql: [
    "",
    "en_US.UTF-8",
    "en_US.utf8",
    "C",
    "C.UTF-8",
    "POSIX",
  ],
  sqlite: [],
};

export function CreateDatabaseDialog({ open, onClose }: Props) {
  const { driverName } = useConnectionStore();
  const [name, setName] = useState("");
  const [charset, setCharset] = useState("");
  const [collation, setCollation] = useState("");
  const [error, setError] = useState("");
  const [creating, setCreating] = useState(false);
  const { fetchDatabases } = useDatabaseStore();

  const charsetConfig = CHARSETS[driverName] || CHARSETS["postgresql"];
  const collationOptions = COLLATIONS[driverName] || [];
  const isSQLite = driverName === "sqlite";

  useEffect(() => {
    if (open) {
      setName("");
      setCharset(charsetConfig.default);
      setCollation("");
      setError("");
      setCreating(false);
    }
  }, [open, charsetConfig.default]);

  const handleCreate = async () => {
    if (!name.trim()) {
      setError("Name is required");
      return;
    }
    setCreating(true);
    setError("");
    try {
      const col = collation === "__default__" ? "" : collation;
      await getDatabaseAPI().createDatabase(name, charset, col);
      await fetchDatabases();
      setName("");
      onClose();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setCreating(false);
    }
  };

  return (
    <Dialog open={open} onOpenChange={(v) => !v && onClose()}>
      <DialogContent className="sm:max-w-sm">
        <DialogHeader>
          <DialogTitle>Create Database</DialogTitle>
        </DialogHeader>
        <div className="grid gap-3 py-2">
          <div className="grid gap-1.5">
            <Label htmlFor="dbname">Database Name</Label>
            <Input
              id="dbname"
              value={name}
              onChange={(e) => setName(e.target.value)}
              placeholder="my_database"
              autoFocus
            />
          </div>
          {!isSQLite && charsetConfig.values.length > 0 && (
            <div className="grid gap-1.5">
              <Label>Encoding</Label>
              <Select value={charset} onValueChange={setCharset}>
                <SelectTrigger className="h-8 text-sm">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {charsetConfig.values.map((v) => (
                    <SelectItem key={v} value={v}>{v}</SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>
          )}
          {!isSQLite && collationOptions.length > 0 && (
            <div className="grid gap-1.5">
              <Label>Collation</Label>
              <Select value={collation} onValueChange={setCollation}>
                <SelectTrigger className="h-8 text-sm">
                  <SelectValue placeholder="Default" />
                </SelectTrigger>
                <SelectContent>
                  {collationOptions.map((v) => (
                    <SelectItem key={v || "__default__"} value={v || "__default__"}>
                      {v || "Default"}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>
          )}
          {error && <p className="text-xs text-destructive">{error}</p>}
        </div>
        <DialogFooter>
          <Button variant="outline" size="sm" onClick={onClose}>Cancel</Button>
          <Button size="sm" onClick={handleCreate} disabled={creating}>
            {creating ? "Creating..." : "Create"}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
