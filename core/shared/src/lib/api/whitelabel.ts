import { apiGet, apiPut } from "./client";

export interface WhitelabelSettings {
  id?: string;
  user_id?: string;
  brand_name: string;
  logo_url: string;
  logo_preview?: string;
  primary_color: string;
  contact_email: string;
  contact_phone: string;
  contact_url: string;
  client_url_path: string;
  /** Hostname customers use to reach the panel under this brand. Empty when not set. */
  client_hostname?: string;
}

async function unwrap<T>(promise: Promise<{ data?: T; error?: string }>): Promise<T> {
  const res = await promise;
  if (res.error) throw new Error(res.error);
  return res.data as T;
}

export interface BrandingSettings {
  name: string;
  logo_url: string;
  logo_preview?: string;
  primary_color: string;
  contact_email: string;
  contact_phone: string;
  contact_url: string;
}

export const whitelabel = {
  getEffective: () => unwrap(apiGet<WhitelabelSettings>("/api/whitelabel/effective")),
  getBranding: () => unwrap(apiGet<BrandingSettings>("/api/branding")),
  getOwn: () => unwrap(apiGet<WhitelabelSettings>("/api/whitelabel")),
  update: (data: Partial<WhitelabelSettings>) => unwrap(apiPut<WhitelabelSettings>("/api/whitelabel", data)),
};
