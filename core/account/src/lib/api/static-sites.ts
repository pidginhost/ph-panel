import { apiDelete, apiGet, apiPost, apiPut } from "@phpanel/core-shared/lib/api/client";
import type { DeployFailure, DeployState, DeployTicket, SiteLimits } from "@phpanel/core-shared/lib/api/static-deploys";

export type SPAMode = "auto" | "on" | "off";
interface Version {
  id: string;
  note: string;
  bytes: number;
  files: number;
  created_at: string;
}
export interface SiteStatus {
  available: boolean;
  enabled: boolean;
  spa_mode: SPAMode;
  document_root: string;
  live: Version | null;
  settings: {
    spa: { value: boolean; source: string };
    not_found: string;
    redirects: number;
    header_rules: number;
    has_file: boolean;
  } | null;
  warning: string;
  limits: SiteLimits;
  unlinked_parked: string[] | null;
}
export interface Release extends Version {
  live: boolean;
  previous: boolean;
  /** The space an earlier version takes by itself; 0 when the server does not say. */
  stored_bytes: number;
  /** Some files of the version can no longer be brought back. */
  incomplete: boolean;
  activation?: { state: "running" | "failed"; error?: DeployFailure };
}

/** The account's choice to keep earlier versions, over all its static sites. */
export interface EarlierVersions {
  available: boolean;
  enabled: boolean;
  keep: number;
  /** The server has not confirmed the choice yet. */
  pending: boolean;
  /** Null when the server did not say. */
  versions: number | null;
  bytes: number | null;
}

export interface SiteNames {
  names: string[];
  canonical: string;
  ipv4: string;
  ipv6: string;
}

const earlierVersions = "/api/account/static-revisions";
const base = (id: string) => "/api/account/domains/" + encodeURIComponent(id) + "/static-site";
const version = (id: string, release: string) => base(id) + "/releases/" + encodeURIComponent(release);
const namePath = (id: string, name: string) => base(id) + "/names/" + encodeURIComponent(name);
export const staticSites = {
  earlierVersions: () => apiGet<EarlierVersions>(earlierVersions),
  keepEarlierVersions: () => apiPut<EarlierVersions>(earlierVersions, { enabled: true }),
  /** Turns the choice off, which deletes the versions there are. */
  deleteEarlierVersions: () => apiPut<EarlierVersions>(earlierVersions, { enabled: false, delete_versions: true }),
  names: (id: string) => apiGet<SiteNames>(base(id) + "/names"),
  addName: (id: string, name: string) => apiPut(namePath(id, name), {}),
  removeName: (id: string, name: string) => apiDelete(namePath(id, name)),
  setCanonical: (id: string, name: string) => apiPut(base(id) + "/canonical", { name }),
  status: (id: string) => apiGet<SiteStatus>(base(id)),
  change: (id: string, spa: SPAMode) => apiPut<SiteStatus>(base(id), { spa }),
  disable: (id: string, remove: boolean) =>
    apiDelete<{ releases_deleted: boolean }>(base(id) + "?delete_releases=" + remove),
  releases: (id: string) => apiGet<Release[]>(base(id) + "/releases"),
  activate: (id: string, release: string) =>
    apiPost<Release & { notices: string[] }>(version(id, release) + "/activate", {}),
  /** Makes a version live although some of its files are gone or changed. */
  activateIncomplete: (id: string, release: string) =>
    apiPost<Release & { notices: string[] }>(version(id, release) + "/activate", { accept_incomplete: true }),
  remove: (id: string, release: string) => apiDelete(version(id, release)),
  open: (id: string, note: string) => apiPost<DeployTicket>(base(id) + "/deploys", { note }),
  state: (id: string, deploy: string) => apiGet<DeployState>(base(id) + "/deploys/" + encodeURIComponent(deploy)),
};
