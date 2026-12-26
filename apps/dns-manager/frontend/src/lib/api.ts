import type { ImportPreview, Zone, DNSRecord, RecordInput, Connection, Preferences } from "./types";

export interface DNSManagerAPI {
  isConnected(): Promise<boolean>;
  providerName(): Promise<string>;
  connectCloudflare(apiKey: string, apiToken: string, email: string): Promise<void>;
  connectPowerDNS(apiEndpoint: string, apiKey: string): Promise<void>;
  connectRoute53(accessKeyID: string, secretAccessKey: string, region: string): Promise<void>;
  connectDigitalOcean(apiToken: string): Promise<void>;
  connectHetzner(apiToken: string): Promise<void>;
  connectVultr(apiKey: string): Promise<void>;
  connectPanel(panelURL: string, apiToken: string): Promise<void>;
  disconnect(): Promise<void>;

  listZones(): Promise<Zone[]>;
  getZone(zoneId: string): Promise<Zone>;
  listRecords(zoneId: string): Promise<DNSRecord[]>;
  createRecord(zoneId: string, input: RecordInput): Promise<DNSRecord>;
  updateRecord(zoneId: string, recordId: string, input: RecordInput): Promise<DNSRecord>;
  deleteRecord(zoneId: string, recordId: string): Promise<void>;
  previewImport(zoneId: string, bindData: string): Promise<ImportPreview>;
  importZone(zoneId: string, bindData: string, expectedReplace: number | null): Promise<DNSRecord[]>;
  exportZone(zoneId: string): Promise<string>;
}

export interface PreferencesAPI {
  getPreferences(): Promise<Preferences>;
  setPreferences(prefs: Preferences): Promise<void>;
}

export interface ConnectionsAPI {
  listConnections(): Promise<Connection[]>;
  getConnection(id: string): Promise<Connection>;
  saveConnection(conn: Connection): Promise<Connection>;
  deleteConnection(id: string): Promise<void>;
  testConnection(conn: Connection): Promise<void>;
}
