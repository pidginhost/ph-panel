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
import { useConnectionStore } from "../../stores/connection.store";
import { getConnectionsAPI } from "../../lib/client";
import { isDesktop } from "../../lib/runtime";
import type { Connection } from "../../lib/types";

interface Props {
  open: boolean;
  onClose: () => void;
  editConnection?: Connection;
}

const defaultConn: Connection = {
  id: "",
  name: "",
  driver: "mysql",
  host: "localhost",
  port: 3306,
  username: "root",
  password: "",
  database: "",
  ssl_mode: "disable",
  file_path: "",
  last_used: "",
};

const defaultPorts: Record<string, number> = {
  mysql: 3306,
  postgresql: 5432,
  sqlite: 0,
};

export function ConnectionDialog({ open, onClose, editConnection }: Props) {
  const [conn, setConn] = useState<Connection>(editConnection || defaultConn);
  const [testing, setTesting] = useState(false);
  const [testResult, setTestResult] = useState<string | null>(null);
  const [saving, setSaving] = useState(false);
  const { connect, loadConnections } = useConnectionStore();

  // Reset form when dialog opens or editConnection changes
  useEffect(() => {
    if (open) {
      setConn(editConnection || { ...defaultConn });
      setTestResult(null);
    }
  }, [open, editConnection]);

  const update = (partial: Partial<Connection>) => {
    setConn((c) => ({ ...c, ...partial }));
    setTestResult(null);
  };

  const handleDriverChange = (driver: string) => {
    update({ driver: driver as Connection["driver"], port: defaultPorts[driver] || 0 });
  };

  const handleTest = async () => {
    setTesting(true);
    setTestResult(null);
    try {
      if (isDesktop) {
        await getConnectionsAPI().testConnection(conn);
      }
      setTestResult("Connection successful!");
    } catch (err) {
      setTestResult(`Failed: ${err instanceof Error ? err.message : String(err)}`);
    } finally {
      setTesting(false);
    }
  };

  const handleConnect = async () => {
    setSaving(true);
    try {
      if (isDesktop && conn.name) {
        await getConnectionsAPI().saveConnection(conn);
        await loadConnections();
      }
      await connect(conn);
      onClose();
    } catch (err) {
      setTestResult(`Error: ${err instanceof Error ? err.message : String(err)}`);
    } finally {
      setSaving(false);
    }
  };

  return (
    <Dialog open={open} onOpenChange={(v) => !v && onClose()}>
      <DialogContent className="sm:max-w-md">
        <DialogHeader>
          <DialogTitle>{editConnection ? "Edit Connection" : "New Connection"}</DialogTitle>
        </DialogHeader>

        <div className="grid gap-3 py-2">
          {isDesktop && (
            <div className="grid gap-1.5">
              <Label htmlFor="name">Connection Name</Label>
              <Input
                id="name"
                value={conn.name}
                onChange={(e) => update({ name: e.target.value })}
                placeholder="My Database"
              />
            </div>
          )}

          <div className="grid gap-1.5">
            <Label>Driver</Label>
            <Select value={conn.driver} onValueChange={handleDriverChange}>
              <SelectTrigger>
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="mysql">MySQL / MariaDB</SelectItem>
                <SelectItem value="postgresql">PostgreSQL</SelectItem>
                <SelectItem value="sqlite">SQLite</SelectItem>
              </SelectContent>
            </Select>
          </div>

          {conn.driver !== "sqlite" ? (
            <>
              <div className="grid grid-cols-3 gap-2">
                <div className="col-span-2 grid gap-1.5">
                  <Label htmlFor="host">Host</Label>
                  <Input
                    id="host"
                    value={conn.host}
                    onChange={(e) => update({ host: e.target.value })}
                  />
                </div>
                <div className="grid gap-1.5">
                  <Label htmlFor="port">Port</Label>
                  <Input
                    id="port"
                    type="number"
                    value={conn.port}
                    onChange={(e) => update({ port: parseInt(e.target.value) || 0 })}
                  />
                </div>
              </div>

              <div className="grid grid-cols-2 gap-2">
                <div className="grid gap-1.5">
                  <Label htmlFor="username">Username</Label>
                  <Input
                    id="username"
                    value={conn.username}
                    onChange={(e) => update({ username: e.target.value })}
                  />
                </div>
                <div className="grid gap-1.5">
                  <Label htmlFor="password">Password</Label>
                  <Input
                    id="password"
                    type="password"
                    value={conn.password}
                    onChange={(e) => update({ password: e.target.value })}
                  />
                </div>
              </div>

              {conn.driver === "postgresql" && (
                <div className="grid gap-1.5">
                  <Label>SSL Mode</Label>
                  <Select value={conn.ssl_mode} onValueChange={(v) => update({ ssl_mode: v })}>
                    <SelectTrigger>
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      <SelectItem value="disable">Disable</SelectItem>
                      <SelectItem value="require">Require</SelectItem>
                      <SelectItem value="verify-full">Verify Full</SelectItem>
                    </SelectContent>
                  </Select>
                </div>
              )}
            </>
          ) : (
            <div className="grid gap-1.5">
              <Label htmlFor="filepath">Database File</Label>
              <Input
                id="filepath"
                value={conn.file_path}
                onChange={(e) => update({ file_path: e.target.value })}
                placeholder="/path/to/database.db"
              />
            </div>
          )}

          {testResult && (
            <p
              className={`text-xs ${testResult.startsWith("Connection successful") ? "text-green-600" : "text-destructive"}`}
            >
              {testResult}
            </p>
          )}
        </div>

        <DialogFooter className="gap-2">
          <Button variant="outline" size="sm" onClick={handleTest} disabled={testing}>
            {testing ? "Testing..." : "Test Connection"}
          </Button>
          <Button size="sm" onClick={handleConnect} disabled={saving}>
            {saving ? "Connecting..." : "Connect"}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
