// DAV base URL helpers. The canonical CalDAV / CardDAV data lives on
// the agent and the SPA reaches it through the same-origin reverse
// proxy at /dav-proxy/{kind}/...
//
// /api/info exposes storage_locality. Cache the parsed value per
// session so the SPA does not refetch on every call.

export type DAVKind = "calendar" | "contacts";

type StorageLocality = "panel" | "agent";

interface ServerInfo {
  version?: string;
  storage_locality?: string;
}

let cachedLocality: StorageLocality | null = null;
let pendingFetch: Promise<StorageLocality> | null = null;

/**
 * resetDAVLocalityCache clears the per-session cache. Tests use this
 * to drive multiple fetches; production code never calls it.
 */
export function resetDAVLocalityCache(): void {
  cachedLocality = null;
  pendingFetch = null;
}

async function fetchServerLocality(): Promise<StorageLocality> {
  const res = await fetch("/api/info", { credentials: "same-origin" });
  if (!res.ok) {
    throw new Error(`api/info: HTTP ${res.status}`);
  }
  const body = (await res.json()) as ServerInfo;
  const raw =
    typeof body.storage_locality === "string"
      ? body.storage_locality.trim().toLowerCase()
      : "";
  if (raw === "agent") return "agent";
  return "panel";
}

/**
 * loadDAVLocality returns the panel's storage_locality, caching the
 * result for the lifetime of the SPA. Use this when calling code
 * needs the raw mode (e.g. composer reading from the index under
 * agent locality). Most callers should reach for getDAVProxyBase.
 */
export async function loadDAVLocality(): Promise<StorageLocality> {
  if (cachedLocality !== null) return cachedLocality;
  if (pendingFetch !== null) return pendingFetch;
  pendingFetch = fetchServerLocality()
    .then((mode) => {
      cachedLocality = mode;
      return mode;
    })
    .finally(() => {
      pendingFetch = null;
    });
  return pendingFetch;
}

/**
 * getDAVProxyBase returns the panel-side reverse-proxy base path for
 * kind ("calendar" or "contacts") when /api/info reports agent
 * locality. The returned path is suitable for fetch() against the
 * same origin; the caller appends the agent-relative tail
 * (e.g. `${base}/default/event.ics`).
 */
export async function getDAVProxyBase(
  kind: DAVKind,
): Promise<string | null> {
  const mode = await loadDAVLocality();
  if (mode !== "agent") return null;
  return `/dav-proxy/${kind}`;
}

/**
 * attachmentBlobBase returns the panel-side reverse-proxy base path
 * for the agent's per-tenant attachment blob store, or null when the
 * panel keeps the legacy panel-Postgres canonical store wired (no
 * blob proxy is mounted in that mode). The caller appends the
 * lowercase-hex SHA-256 digest as a single path segment to form the
 * final URL: `${base}/<sha256>`.
 *
 * D4 hash-first compose: the SPA HEADs this URL to ask whether the
 * agent already has a blob and PUTs to it to upload one. The
 * Draft/set RPC carries only hashes, never bytes; bytes only ever
 * travel through this route.
 */
export async function attachmentBlobBase(): Promise<string | null> {
  const mode = await loadDAVLocality();
  if (mode !== "agent") return null;
  return "/dav-proxy/blob";
}
