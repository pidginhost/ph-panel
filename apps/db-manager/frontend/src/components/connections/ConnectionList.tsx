import { useEffect } from "react";
import {
  Database,
  Trash2,
  Pencil,
  PlugZap,
} from "lucide-react";
import { useConnectionStore } from "../../stores/connection.store";
import { getConnectionsAPI } from "../../lib/client";
import { useUiStore } from "../../stores/ui.store";
import { cn } from "@phpanel/ui/lib/utils";

const driverIcons: Record<string, string> = {
  mysql: "MySQL",
  postgresql: "PG",
  sqlite: "SQLite",
};

const driverColors: Record<string, string> = {
  mysql: "text-orange-400",
  postgresql: "text-blue-400",
  sqlite: "text-green-400",
};

export function ConnectionList() {
  const { connections, activeConnection, connected, loadConnections, connect, disconnect } =
    useConnectionStore();
  const { openDialog } = useUiStore();

  useEffect(() => {
    loadConnections();
  }, [loadConnections]);

  const handleConnect = async (conn: typeof connections[0]) => {
    if (connected) {
      disconnect();
    }
    await connect(conn);
  };

  const handleDelete = async (id: string, e: React.MouseEvent) => {
    e.stopPropagation();
    try {
      await getConnectionsAPI().deleteConnection(id);
      await loadConnections();
    } catch {
      // ignore
    }
  };

  const handleEdit = (conn: typeof connections[0], e: React.MouseEvent) => {
    e.stopPropagation();
    openDialog("connection", { editConnection: conn });
  };

  return (
    <div className="flex-1 flex flex-col overflow-hidden">
      {/* Saved connections */}
      {connections.length > 0 && (
        <div className="flex-1 overflow-y-auto">
          <div className="px-3 py-1.5 text-[10px] font-medium uppercase tracking-wider text-muted-foreground">
            Saved Connections
          </div>
          {connections.map((conn) => {
            const isActive = connected && activeConnection?.id === conn.id;
            return (
              <div
                key={conn.id}
                className={cn(
                  "flex items-center gap-2 w-full px-3 py-1.5 text-left text-sm hover:bg-accent/50 group cursor-pointer",
                  isActive && "bg-accent",
                )}
                onClick={() => handleConnect(conn)}
              >
                <Database className={cn("w-4 h-4 shrink-0", driverColors[conn.driver] || "text-muted-foreground")} />
                <div className="flex-1 min-w-0">
                  <div className="truncate font-medium text-xs">{conn.name || conn.host}</div>
                  <div className="truncate text-[10px] text-muted-foreground">
                    {conn.driver === "sqlite"
                      ? conn.file_path
                      : `${conn.host}:${conn.port}`}
                  </div>
                </div>
                <span className={cn("text-[9px] font-mono shrink-0", driverColors[conn.driver])}>
                  {driverIcons[conn.driver] || conn.driver}
                </span>
                {isActive && (
                  <span className="w-1.5 h-1.5 rounded-full bg-green-500 shrink-0" />
                )}
                {/* Action buttons on hover */}
                <div className="hidden group-hover:flex items-center gap-0.5 shrink-0">
                  <button
                    className="p-0.5 rounded hover:bg-accent"
                    onClick={(e) => handleEdit(conn, e)}
                  >
                    <Pencil className="w-3 h-3 text-muted-foreground" />
                  </button>
                  <button
                    className="p-0.5 rounded hover:bg-destructive/10"
                    onClick={(e) => handleDelete(conn.id, e)}
                  >
                    <Trash2 className="w-3 h-3 text-muted-foreground hover:text-destructive" />
                  </button>
                </div>
              </div>
            );
          })}
        </div>
      )}

      {/* Empty state */}
      {connections.length === 0 && (
        <div className="flex-1 flex flex-col items-center justify-center gap-3 p-4 text-center">
          <PlugZap className="w-8 h-8 text-muted-foreground/50" />
          <div>
            <p className="text-sm font-medium">No saved connections</p>
            <p className="text-xs text-muted-foreground mt-1">
              Create a new connection to get started
            </p>
          </div>
        </div>
      )}
    </div>
  );
}
