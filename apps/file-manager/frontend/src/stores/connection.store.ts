import { create } from "zustand";
import type { Connection, FileCapabilities } from "../lib/types";
import { getFileAPI, getConnectionsAPI } from "../lib/client";
import { isDesktop } from "../lib/runtime";

interface ConnectionState {
  connections: Connection[];
  activeConnection: Connection | null;
  connected: boolean;
  capabilities: FileCapabilities;
  error: string | null;

  loadConnections: () => Promise<void>;
  connect: (connection: Connection) => Promise<void>;
  disconnect: () => void;
  setError: (error: string | null) => void;
}

export const useConnectionStore = create<ConnectionState>((set, get) => ({
  connections: [],
  activeConnection: null,
  connected: false,
  capabilities: { directory_usage: false },
  error: null,

  loadConnections: async () => {
    if (!isDesktop) return;
    try {
      const conns = await getConnectionsAPI().listConnections();
      set({ connections: conns || [] });
    } catch {
      // No connections yet
    }
  },

  connect: async (connection) => {
    try {
      const api = getFileAPI();
      if (get().connected) {
        await api.disconnect();
      }

      switch (connection.protocol) {
        case "local":
          await api.connectLocal(connection.root_path);
          break;
        case "ftp":
          await api.connectFTP(
            connection.host,
            connection.port,
            connection.username,
            connection.password,
            connection.root_path,
            connection.use_tls,
          );
          break;
        case "webdav": {
          const url = buildWebDAVUrl(connection.host, connection.port);
          await api.connectWebDAV(
            url,
            connection.username,
            connection.password,
            connection.root_path,
          );
          break;
        }
        case "cpanel":
          await api.connectCPanel(
            connection.host,
            connection.port || 2083,
            connection.username,
            connection.password,
            connection.root_path,
          );
          break;
        default:
          throw new Error(`Protocol "${connection.protocol}" not yet supported`);
      }

      const capabilities = await api.getCapabilities();
      set({ activeConnection: connection, connected: true, capabilities, error: null });
    } catch (err) {
      set({ error: err instanceof Error ? err.message : String(err) });
    }
  },

  disconnect: () => {
    getFileAPI().disconnect();
    set({
      activeConnection: null,
      connected: false,
      capabilities: { directory_usage: false },
      error: null,
    });
  },

  setError: (error) => set({ error }),
}));

function buildWebDAVUrl(host: string, port: number): string {
  // If host already includes scheme, use it directly
  const h = host.replace(/\/+$/, ""); // strip trailing slashes
  if (h.startsWith("https://") || h.startsWith("http://")) {
    // Already has scheme — append port only if not in the URL
    if (!h.match(/:\d+$/)) {
      return `${h}:${port}`;
    }
    return h;
  }
  // No scheme — determine from port
  const proto = port === 443 ? "https" : "http";
  return `${proto}://${h}:${port}`;
}
