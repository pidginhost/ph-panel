import { create } from "zustand";
import type { Connection } from "../lib/types";
import { getDNSAPI, getConnectionsAPI } from "../lib/client";

interface ConnectionState {
  connections: Connection[];
  activeConnection: Connection | null;
  connected: boolean;
  isConnecting: boolean;
  providerName: string;
  error: string | null;

  loadConnections: () => Promise<void>;
  connect: (connection: Connection) => Promise<void>;
  disconnect: () => void;
  setConnected: (conn: Connection, provider: string) => void;
  setError: (error: string | null) => void;
  reset: () => void;
}

export const useConnectionStore = create<ConnectionState>((set) => ({
  connections: [],
  activeConnection: null,
  connected: false,
  isConnecting: false,
  providerName: "",
  error: null,

  loadConnections: async () => {
    try {
      const conns = await getConnectionsAPI().listConnections();
      set({ connections: conns });
    } catch {
      // ignore in web mode
    }
  },

  connect: async (connection) => {
    set({ isConnecting: true, error: null });
    try {
      const api = getDNSAPI();
      switch (connection.provider) {
        case "cloudflare":
          await api.connectCloudflare(
            connection.api_key,
            connection.api_token,
            connection.email,
          );
          break;
        case "powerdns":
          await api.connectPowerDNS(
            connection.api_endpoint,
            connection.api_key,
          );
          break;
        case "route53":
          await api.connectRoute53(
            connection.access_key_id,
            connection.secret_access_key,
            connection.region,
          );
          break;
        case "digitalocean":
          await api.connectDigitalOcean(connection.api_token);
          break;
        case "hetzner":
          await api.connectHetzner(connection.api_token);
          break;
        case "vultr":
          await api.connectVultr(connection.api_key);
          break;
        case "panel":
          await api.connectPanel(connection.panel_url, connection.api_token);
          break;
      }
      set({
        activeConnection: connection,
        connected: true,
        isConnecting: false,
        providerName: connection.provider,
        error: null,
      });
    } catch (err) {
      set({ isConnecting: false, error: err instanceof Error ? err.message : "Connection failed" });
    }
  },

  disconnect: () => {
    getDNSAPI().disconnect().catch(() => {});
    set({
      activeConnection: null,
      connected: false,
      providerName: "",
      error: null,
    });
  },

  setConnected: (conn, provider) =>
    set({
      activeConnection: conn,
      connected: true,
      providerName: provider,
      error: null,
    }),

  setError: (error) => set({ error }),

  reset: () =>
    set({
      activeConnection: null,
      connected: false,
      providerName: "",
      error: null,
    }),
}));
