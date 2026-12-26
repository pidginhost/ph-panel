import type { DNSManagerAPI, PreferencesAPI, ConnectionsAPI } from "./api";
import type { ImportPreview, Zone, DNSRecord, RecordInput, Connection, Preferences } from "./types";
import { callService } from "./runtime";

export function createDesktopDNSAPI(): DNSManagerAPI {
  return {
    isConnected: () => callService("DNSService.IsConnected"),
    providerName: () => callService("DNSService.ProviderName"),
    connectCloudflare: (apiKey, apiToken, email) =>
      callService("DNSService.ConnectCloudflare", apiKey, apiToken, email),
    connectPowerDNS: (apiEndpoint, apiKey) =>
      callService("DNSService.ConnectPowerDNS", apiEndpoint, apiKey),
    connectRoute53: (accessKeyID, secretAccessKey, region) =>
      callService("DNSService.ConnectRoute53", accessKeyID, secretAccessKey, region),
    connectDigitalOcean: (apiToken) =>
      callService("DNSService.ConnectDigitalOcean", apiToken),
    connectHetzner: (apiToken) => callService("DNSService.ConnectHetzner", apiToken),
    connectVultr: (apiKey) => callService("DNSService.ConnectVultr", apiKey),
    connectPanel: (panelURL, apiToken) =>
      callService("DNSService.ConnectPanel", panelURL, apiToken),
    disconnect: () => callService("DNSService.Disconnect"),

    listZones: (): Promise<Zone[]> => callService("DNSService.ListZones"),
    getZone: (zoneId): Promise<Zone> => callService("DNSService.GetZone", zoneId),
    listRecords: (zoneId): Promise<DNSRecord[]> =>
      callService("DNSService.ListRecords", zoneId),
    createRecord: (zoneId, input: RecordInput): Promise<DNSRecord> =>
      callService("DNSService.CreateRecord", zoneId, input),
    updateRecord: (zoneId, recordId, input: RecordInput): Promise<DNSRecord> =>
      callService("DNSService.UpdateRecord", zoneId, recordId, input),
    deleteRecord: (zoneId, recordId) =>
      callService("DNSService.DeleteRecord", zoneId, recordId),
    previewImport: (zoneId, bindData): Promise<ImportPreview> =>
      callService("DNSService.PreviewImport", zoneId, bindData),
    importZone: (zoneId, bindData, expectedReplace): Promise<DNSRecord[]> =>
      callService("DNSService.ImportZone", zoneId, bindData, expectedReplace),
    exportZone: (zoneId): Promise<string> =>
      callService("DNSService.ExportZone", zoneId),
  };
}

export function createDesktopPreferencesAPI(): PreferencesAPI {
  return {
    getPreferences: (): Promise<Preferences> =>
      callService("PreferenceService.GetPreferences"),
    setPreferences: (prefs: Preferences) =>
      callService("PreferenceService.SetPreferences", prefs),
  };
}

export function createDesktopConnectionsAPI(): ConnectionsAPI {
  return {
    listConnections: (): Promise<Connection[]> =>
      callService("ConnectionService.ListConnections"),
    getConnection: (id): Promise<Connection> =>
      callService("ConnectionService.GetConnection", id),
    saveConnection: (conn: Connection): Promise<Connection> =>
      callService("ConnectionService.SaveConnection", conn),
    deleteConnection: (id) =>
      callService("ConnectionService.DeleteConnection", id),
    testConnection: (conn: Connection) =>
      callService("ConnectionService.TestConnection", conn),
  };
}
