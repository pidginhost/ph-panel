export interface Zone {
  id: string;
  name: string;
  status: string;
  nameservers: string[];
  record_count: number;
}

export interface DNSRecord {
  id: string;
  type: string;
  name: string;
  content: string;
  ttl: number;
  priority: number;
  proxied: boolean;
  comment: string;
}

export interface RecordInput {
  type: string;
  name: string;
  content: string;
  ttl: number;
  priority?: number;
  proxied?: boolean;
  comment?: string;
}

export interface Connection {
  id: string;
  name: string;
  provider:
    | "cloudflare"
    | "powerdns"
    | "route53"
    | "digitalocean"
    | "hetzner"
    | "vultr"
    | "panel";
  api_key: string;
  api_token: string;
  email: string;
  api_endpoint: string;
  access_key_id: string;
  secret_access_key: string;
  region: string;
  panel_url: string;
  last_used: string;
}

export interface Preferences {
  confirm_before_delete: boolean;
  default_ttl: number;
  theme: string;
  sidebar_width: number;
}

export const RECORD_TYPES = [
  "A",
  "AAAA",
  "CNAME",
  "MX",
  "TXT",
  "NS",
  "SRV",
  "CAA",
  "SOA",
] as const;

export type RecordType = (typeof RECORD_TYPES)[number];

export interface SkippedRecord {
  type: string;
  name: string;
  content: string;
  reason: string;
}

export interface ImportPreview {
  // The import deletes the zone's current records first.
  replaces: boolean;
  // False when the provider cannot tell the numbers below.
  counted: boolean;
  import: number;
  replace: number;
  skipped: SkippedRecord[] | null;
}
