import { create } from "zustand";
import type { Connection } from "../lib/types";
import { getDatabaseAPI, getConnectionsAPI } from "../lib/client";
import { isDesktop } from "../lib/runtime";
import { useDatabaseStore } from "./database.store";
import { useTableStore } from "./table.store";
import { useQueryStore } from "./query.store";

interface ConnectionState {
  connections: Connection[];
  activeConnection: Connection | null;
  connected: boolean;
  driverName: string;
  error: string | null;

  loadConnections: () => Promise<void>;
  connect: (connection: Connection) => Promise<void>;
  disconnect: () => void;
  setConnected: (conn: Connection, driver: string) => void;
  setError: (error: string | null) => void;
}

export const useConnectionStore = create<ConnectionState>((set, get) => ({
  connections: [],
  activeConnection: null,
  connected: false,
  driverName: "",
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
      const api = getDatabaseAPI();
      if (get().connected) {
        await api.disconnect();
      }

      switch (connection.driver) {
        case "mysql":
          await api.connectMySQL(connection.host, connection.port, connection.username, connection.password);
          break;
        case "postgresql":
          await api.connectPostgreSQL(
            connection.host,
            connection.port,
            connection.username,
            connection.password,
            connection.ssl_mode || "disable",
          );
          break;
        case "sqlite":
          await api.connectSQLite(connection.file_path);
          break;
        default:
          throw new Error(`Driver "${connection.driver}" not supported`);
      }

      set({ activeConnection: connection, connected: true, driverName: connection.driver, error: null });
    } catch (err) {
      set({ error: err instanceof Error ? err.message : String(err) });
    }
  },

  disconnect: () => {
    getDatabaseAPI().disconnect();
    useDatabaseStore.getState().reset();
    useTableStore.getState().reset();
    useQueryStore.getState().reset();
    set({ activeConnection: null, connected: false, driverName: "", error: null });
  },

  setConnected: (conn, driver) => {
    set({ activeConnection: conn, connected: true, driverName: driver, error: null });
  },

  setError: (error) => set({ error }),
}));
