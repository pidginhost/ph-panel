import { toast } from "sonner";
import i18n from "../i18n";
import type { DNSManagerAPI, PreferencesAPI, ConnectionsAPI } from "./api";
import type { ImportPreview, Zone, DNSRecord } from "./types";
import { redirectToPanel } from "./web-session";
import { sessionRequest } from "./csrf";
import { apiPath } from "./api-path";

function createApiClient() {
  const base = apiPath("/api");

  async function request<T>(method: string, path: string, body?: unknown): Promise<T> {
    const url = `${base}${path}`;
    const opts = sessionRequest(method, {
      headers: { "Content-Type": "application/json" },
    });
    if (body !== undefined) {
      opts.body = JSON.stringify(body);
    }

    const resp = await fetch(url, opts);
    if (resp.status === 401) {
      redirectToPanel();
      throw new Error("Session expired");
    }
    if (resp.status === 204) {
      return undefined as T;
    }
    if (!resp.ok) {
      const err = await resp.json().catch(() => ({ error: resp.statusText }));
      if (err.error === "account_changed") {
        // The page stays open so that unsaved work can still be copied.
        const message = i18n.t("accountChanged");
        toast.error(message, { id: "account-changed", duration: Infinity });
        throw new Error(message);
      }
      throw new Error(err.error || resp.statusText);
    }
    return resp.json();
  }

  return {
    get: <T>(path: string) => request<T>("GET", path),
    post: <T>(path: string, body?: unknown) => request<T>("POST", path, body),
    put: <T>(path: string, body?: unknown) => request<T>("PUT", path, body),
    del: <T>(path: string) => request<T>("DELETE", path),
  };
}

export function createWebDNSAPI(): DNSManagerAPI {
  const api = createApiClient();

  return {
    isConnected: async () => true,
    providerName: async () => "web",
    connectCloudflare: async () => {},
    connectPowerDNS: async () => {},
    connectRoute53: async () => {},
    connectDigitalOcean: async () => {},
    connectHetzner: async () => {},
    connectVultr: async () => {},
    connectPanel: async () => {},
    disconnect: async () => {
      await api.post("/session/logout");
      redirectToPanel();
    },

    listZones: () => api.get<Zone[]>("/zones"),
    getZone: (zoneId) => api.get<Zone>(`/zones/${zoneId}`),
    listRecords: (zoneId) => api.get<DNSRecord[]>(`/zones/${zoneId}/records`),
    createRecord: (zoneId, input) => api.post<DNSRecord>(`/zones/${zoneId}/records`, input),
    updateRecord: (zoneId, recordId, input) =>
      api.put<DNSRecord>(`/zones/${zoneId}/records/${recordId}`, input),
    deleteRecord: (zoneId, recordId) => api.del(`/zones/${zoneId}/records/${recordId}`),
    previewImport: (zoneId, bindData) =>
      api.post<ImportPreview>(`/zones/${zoneId}/import/preview`, { bind_data: bindData }),
    importZone: async (zoneId, bindData, expectedReplace) => {
      const res = await api.post<{ records: DNSRecord[] }>(`/zones/${zoneId}/import`, { bind_data: bindData, expected_replace: expectedReplace });
      return res.records;
    },
    exportZone: async (zoneId) => {
      const res = await api.get<{ bind_data: string }>(`/zones/${zoneId}/export`);
      return res.bind_data;
    },
  };
}

export function createWebPreferencesAPI(): PreferencesAPI {
  return {
    getPreferences: async () => ({
      confirm_before_delete: true,
      default_ttl: 3600,
      theme: "auto",
      sidebar_width: 240,
    }),
    setPreferences: async () => {},
  };
}

export function createWebConnectionsAPI(): ConnectionsAPI {
  return {
    listConnections: async () => [],
    getConnection: async () => { throw new Error("Not available in web mode"); },
    saveConnection: async () => { throw new Error("Not available in web mode"); },
    deleteConnection: async () => { throw new Error("Not available in web mode"); },
    testConnection: async () => { throw new Error("Not available in web mode"); },
  };
}
