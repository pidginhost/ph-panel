import { apiGet, apiPost, apiPut, apiPatch, apiDelete } from "@phpanel/core-shared/lib/api/client";
import type { AccountKind } from "@phpanel/core-shared/lib/account-kind";
import { createCpanelMigrationsApi } from "@phpanel/core-shared/lib/api/cpanel-migrations";
import type {
  Plan,
  User,
  Account,
  AuditLog,
  Node,
  NodeService,
  Domain,
  EmailAccount,
  WebhookDelivery,
  WebhookEndpoint,
} from "@phpanel/core-shared/lib/types";

import { apiErrorCode } from "@phpanel/core-shared/lib/api/client";

/**
 * apiErrorDetail returns the server's own reason for a failed call, to show
 * under a translated headline. Handlers that proxy a node answer with
 * "<code>: <reason>", and the code is noise to the operator. Undefined when
 * the server sent only a code that has no translation.
 */
export function apiErrorDetail(err: unknown): string | undefined {
  if (!(err instanceof Error)) return undefined;
  const code = apiErrorCode(err);
  if (!code) return err.message || undefined;
  if (/^[a-z0-9_]+$/.test(code)) return err.message === code ? undefined : err.message;
  return code.replace(/^[a-z0-9_]+: /, "");
}

export const plans = {
  list: (page = 1) => apiGet<Plan[]>(`/api/admin/plans?page=${page}`),
  get: (id: string) => apiGet<Plan & { account_count: number }>(`/api/admin/plans/${id}`),
  create: (data: Partial<Plan>) => apiPost<Plan>("/api/admin/plans", data),
  update: (id: string, data: Partial<Plan>) => apiPut<Plan>(`/api/admin/plans/${id}`, data),
  delete: (id: string) => apiDelete(`/api/admin/plans/${id}`),
};

export interface ResellerWhitelabel {
  id?: string;
  user_id?: string;
  brand_name: string;
  logo_url: string;
  primary_color: string;
  contact_email: string;
  contact_phone: string;
  contact_url: string;
  client_url_path: string;
  client_hostname: string;
}

export const resellers = {
  list: (page = 1) => apiGet<User[]>(`/api/admin/resellers?page=${page}`),
  get: (id: string) => apiGet<User>(`/api/admin/resellers/${id}`),
  create: (data: { username: string; email: string; password: string; display_name: string; plan_id?: string; allowed_node_ids?: string[] }) =>
    apiPost<User>("/api/admin/resellers", data),
  update: (id: string, data: Record<string, unknown>) => apiPut<User>(`/api/admin/resellers/${id}`, data),
  delete: (id: string) => apiDelete(`/api/admin/resellers/${id}`),
  getWhitelabel: (id: string) => apiGet<ResellerWhitelabel>(`/api/admin/resellers/${id}/whitelabel`),
  updateWhitelabel: (id: string, data: Partial<ResellerWhitelabel>) =>
    apiPut<ResellerWhitelabel>(`/api/admin/resellers/${id}/whitelabel`, data),
};

export interface MoveDNS {
  names: string[];
  unresolved: string[];
}

export const accounts = {
  moveDNS: (id: string) => apiGet<MoveDNS>(`/api/admin/accounts/${id}/move-dns`),
  listAll: (page = 1) => apiGet<Account[]>(`/api/admin/accounts?page=${page}`),
  get: (id: string) => apiGet<Account>(`/api/admin/accounts/${id}`),
  create: (data: {
    username: string; email: string; first_name?: string; last_name?: string; password: string; display_name?: string;
    plan_id?: string; node_id?: string; reseller_id?: string; main_domain: string;
  }) => apiPost<{ account: Account; user: User }>("/api/admin/accounts", data),
  update: (id: string, data: Record<string, unknown>) => apiPut<Account>(`/api/admin/accounts/${id}`, data),
  changePlan: (id: string, planId: string) =>
    apiPut<{ account: Account; plan: Plan }>(`/api/admin/accounts/${id}/plan`, { plan_id: planId }),
  suspend: (id: string) => apiPost<{ status: string }>(`/api/admin/accounts/${id}/suspend`, {}),
  activate: (id: string) => apiPost<{ status: string }>(`/api/admin/accounts/${id}/activate`, {}),
  migrate: (id: string, toNodeId: string) =>
    apiPost<{ migration: AccountMigration }>(`/api/admin/accounts/${id}/migrate`, { to_node_id: toNodeId }),
  migrations: (id: string, page = 1) =>
    apiGet<AccountMigration[]>(`/api/admin/accounts/${id}/migrations?page=${page}`),
  terminate: (id: string) => apiDelete<{ status: string }>(`/api/admin/accounts/${id}`),
};

export interface AccountMigration {
  id: string;
  account_id: string;
  source_node_id: string;
  dest_node_id: string;
  backup_id?: string;
  status: "running" | "success" | "failed" | string;
  phase: string;
  error?: string;
  started_at: string;
  finished_at?: string;
  created_at: string;
  updated_at: string;
  username?: string;
  main_domain?: string;
  source_node_name?: string;
  dest_node_name?: string;
}

// cPanel account imports. The factory is shared with the reseller panel; only
// the base path differs, and the server serves both from one handler set.
export const cpanelMigrations = createCpanelMigrationsApi("/api/admin");

export const accountMigrations = {
  list: (params: { page?: number; accountId?: string } = {}) => {
    const query = new URLSearchParams();
    query.set("page", String(params.page || 1));
    if (params.accountId) query.set("account_id", params.accountId);
    return apiGet<AccountMigration[]>(`/api/admin/account-migrations?${query.toString()}`);
  },
};

export interface OperationalReport {
  id: string;
  report_date: string;
  period_start: string;
  period_end: string;
  node_count: number;
  event_count: number;
  error_event_count: number;
  warning_event_count: number;
  unresolved_event_count: number;
  service_down_count: number;
  backup_failure_count: number;
  event_type_counts: Record<string, number>;
  severity_counts: Record<string, number>;
  generated_at: string;
}

export const operationalReports = {
  list: (days = 14) =>
    apiGet<{ reports: OperationalReport[]; days: number }>(`/api/admin/operational-reports?days=${days}`),
};

export interface MirrorVersion {
  version: string;
  released_at: string;
  sha256: string;
  changelog_url?: string;
  severity: string;
}

export interface NodeVersionRow {
  node_id: string;
  node_name: string;
  running_version: string;
}

export interface UpdatesResponse {
  pinned_version: string;
  channel: string;
  // The saved setting is channel; listed_channel is the one the version lists were read from.
  listed_channel: string;
  last_fetched_at: string;
  apt_available: MirrorVersion[];
  rpm_available: MirrorVersion[];
  node_versions: NodeVersionRow[];
}

export const updates = {
  get: (channel?: string) =>
    apiGet<UpdatesResponse>(`/api/admin/updates${channel ? `?channel=${encodeURIComponent(channel)}` : ""}`),
  // Pin is set via the existing settings PUT endpoint — agent.update.target_version
  // + agent.update.channel are allowed prefixes there; the panel's
  // FleetConfigService picks them up and pushes via SetFleetConfig.
  pin: (version: string, channel: string) =>
    apiPut("/api/admin/settings", {
      "agent.update.target_version": version,
      "agent.update.channel": channel,
    }),
};

export const webhooks = {
  events: () => apiGet<string[]>("/api/admin/webhook-events"),
  list: () => apiGet<WebhookEndpoint[]>("/api/admin/webhooks"),
  create: (data: { name: string; url: string; secret?: string; event_types: string[]; enabled?: boolean }) =>
    apiPost<WebhookEndpoint>("/api/admin/webhooks", data),
  update: (id: string, data: { name: string; url: string; secret?: string; event_types: string[]; enabled?: boolean }) =>
    apiPut<WebhookEndpoint>(`/api/admin/webhooks/${id}`, data),
  delete: (id: string) => apiDelete(`/api/admin/webhooks/${id}`),
  deliveries: (id: string) => apiGet<WebhookDelivery[]>(`/api/admin/webhooks/${id}/deliveries`),
};

export interface PreflightCheck {
  name: string;
  status: "ok" | "warn" | "fail" | "pending";
  detail?: string;
  hint?: string;
}

export interface BootstrapTokenResponse {
  token: string;
  ca_fingerprint: string;
  ttl_seconds: number;
  node_id: string;
  agent_url: string;
  install_snippet: string;
}

export const nodes = {
  installer: () => apiGet<{ static: boolean }>("/api/admin/nodes/installer"),
  list: (page = 1) => apiGet<(Node & { account_count: number })[]>(`/api/admin/nodes?page=${page}`),
  get: (id: string) => apiGet<{ node: Node; services: NodeService[]; account_count: number }>(`/api/admin/nodes/${id}`),
  create: (data: Partial<Node>) => apiPost<Node>("/api/admin/nodes", data),
  update: (id: string, data: Partial<Node>) => apiPut<Node>(`/api/admin/nodes/${id}`, data),
  delete: (id: string) => apiDelete(`/api/admin/nodes/${id}`),
  push: (id: string) => apiPost<{ status: string }>(`/api/admin/nodes/${id}/push`, {}),
  createService: (nodeId: string, data: Partial<NodeService>) =>
    apiPost<NodeService>(`/api/admin/nodes/${nodeId}/services`, data),
  updateService: (nodeId: string, serviceId: string, data: Partial<NodeService>) =>
    apiPut<NodeService>(`/api/admin/nodes/${nodeId}/services/${serviceId}`, data),
  deleteService: (nodeId: string, serviceId: string) =>
    apiDelete(`/api/admin/nodes/${nodeId}/services/${serviceId}`),
  issueBootstrapToken: (nodeId: string) =>
    apiPost<BootstrapTokenResponse>(`/api/admin/nodes/${nodeId}/bootstrap/token`, {}),
  runBootstrap: (nodeId: string, token: string) =>
    apiPost<null>(`/api/admin/nodes/${nodeId}/bootstrap`, { token }),
  retryProvision: (nodeId: string) =>
    apiPost<{ node_id: string; install_url: string; install_command: string }>(
      `/api/admin/nodes/${nodeId}/provision/retry`,
      {},
    ),
  setPTR: (nodeId: string) =>
    apiPost<{ ip: string; hostname: string }>(`/api/admin/nodes/${nodeId}/ptr`, {}),
  installCommand: (nodeId: string) =>
    apiGet<{ node_id: string; install_url: string; install_command: string }>(
      `/api/admin/nodes/${nodeId}/install-command`,
    ),
  preflight: (nodeId: string) =>
    apiGet<PreflightCheck[]>(`/api/admin/nodes/${nodeId}/preflight`),
  // Mints a fresh token for a manual node (used by the existing
  // bootstrap flow and surfaced from the NodeDetailPage as a
  // shortcut for re-installing an agent).
  issueInstallCommand: (nodeId: string) =>
    apiPost<{ node_id: string; install_url: string; install_command: string; ttl_seconds: number; hostname: string }>(
      `/api/admin/nodes/${nodeId}/install-command`,
      {},
    ),
  // Phase B: per-node label set used by runtime push scoping.
  // Empty array clears, the panel re-pushes runtime catalog after
  // saving so the node converges immediately.
  updateLabels: (nodeId: string, labels: string[]) =>
    apiPatch<{ id: string; labels: string[] }>(`/api/admin/nodes/${nodeId}/labels`, { labels }),
  dnsCluster: (nodeId: string) => apiGet<NodeDnsClusterStatus>(`/api/admin/nodes/${nodeId}/dns-cluster`),
  // pin is the pending pin the operator reviewed; a newer one is refused with 409.
  approveDnsPin: (nodeId: string, pin: string) =>
    apiPost<NodeDnsClusterStatus>(`/api/admin/nodes/${nodeId}/dns-cluster/approve-pin`, { pin }),
  ipAddresses: (nodeId: string) => apiGet<NodeIPAddress[]>(`/api/admin/nodes/${nodeId}/ip-addresses`),
  addIPAddress: (nodeId: string, address: string, hostname: string) =>
    apiPost<NodeIPAddress>(`/api/admin/nodes/${nodeId}/ip-addresses`, { address, hostname }),
  updateIPAddress: (nodeId: string, ipId: string, hostname: string) =>
    apiPut<NodeIPAddress>(`/api/admin/nodes/${nodeId}/ip-addresses/${ipId}`, { hostname }),
  deleteIPAddress: (nodeId: string, ipId: string) => apiDelete(`/api/admin/nodes/${nodeId}/ip-addresses/${ipId}`),
  setIPAddressPTR: (nodeId: string, ipId: string) =>
    apiPost<{ ip: string; hostname: string }>(`/api/admin/nodes/${nodeId}/ip-addresses/${ipId}/ptr`, {}),
};

// An address in a node's dedicated IP pool. on_host is null when the agent
// could not be asked which addresses the node holds.
export interface NodeIPAddress {
  id: string;
  node_id: string;
  address: string;
  hostname: string;
  account_id?: string;
  account_domain?: string;
  on_host: boolean | null;
  reverse_dns: PreflightCheck;
  dnsbl: PreflightCheck;
}

// What the node's agent last reported for DNS clustering. Pins are base64.
export interface NodeDnsIdentity {
  node_id: string;
  reported_pin: string | null;
  approved_pin: string | null;
  pending_pin: string | null;
  knot_version: string;
  knot_tls: boolean;
  csm_tcp_in_allow: boolean;
  csm_firewall_active: boolean;
  csm_ipv6_filtering: boolean;
  state: string;
  reason: string;
  desired_generation: number;
  applied_generation: number;
  tls_listen_addresses: string[] | null;
  csm_warnings: string[] | null;
  reported_at: string;
  pin_approved_at: string | null;
  pin_approved_by: string | null;
}

export interface NodeDnsClusterStatus {
  // null until the node first reports.
  identity: NodeDnsIdentity | null;
  prerequisites: { met: boolean; reasons: string[] | null };
  pending_deletions: number;
}

// Runtime catalog. Pinned by accounts.runtime_name +
// accounts.runtime_version; saving a row triggers a panel→agent
// fan-out push to every label-matching node.
export interface RuntimeHealthCheckSpec {
  type: string;
  timeout: string;
  path: string;
}
export interface Runtime {
  id: string;
  name: string;
  version: string;
  binary: string;
  args: string[];
  socket_type: string;
  packages: Record<string, string[]>;
  config_template: string;
  nsjail_profile: string;
  env: Record<string, string>;
  health_check: RuntimeHealthCheckSpec;
  scope: string[];
  created_at?: string;
  updated_at?: string;
  // built_in marks a read-only entry for a runtime the agent ships
  // embedded (php/node/python/static). These are synthesized by the API
  // (zero id) and cannot be edited/migrated/deleted — they exist so the
  // admin sees the same stacks tenants can already pick.
  built_in?: boolean;
}

export interface RuntimeMigrationRequest {
  target_name: string;
  target_version: string;
  mode?: "all" | "outside_scope";
  candidate_scope?: string[];
  dry_run?: boolean;
}

export interface RuntimeMigrationAccount {
  id: string;
  username: string;
  main_domain: string;
  status: string;
  node_id?: string;
  node_name?: string;
  block_reason?: string;
}

export interface RuntimeMigrationResponse {
  source_name: string;
  source_version: string;
  target_name: string;
  target_version: string;
  mode: string;
  dry_run: boolean;
  matched: number;
  migrated: number;
  accounts: RuntimeMigrationAccount[];
  blocked: RuntimeMigrationAccount[];
}

export const runtimes = {
  list: (nodeId?: string) => apiGet<Runtime[]>(`/api/admin/runtimes${nodeId ? `?node_id=${encodeURIComponent(nodeId)}` : ""}`),
  listLabels: () => apiGet<string[]>("/api/admin/runtimes/labels"),
  push: () => apiPost<{ success: boolean; succeeded: number; errors: string[] }>("/api/admin/runtimes/push", {}),
  create: (data: Partial<Runtime>) => apiPost<Runtime>("/api/admin/runtimes", data),
  update: (id: string, data: Partial<Runtime>) => apiPut<Runtime>(`/api/admin/runtimes/${id}`, data),
  migrate: (id: string, data: RuntimeMigrationRequest) =>
    apiPost<RuntimeMigrationResponse>(`/api/admin/runtimes/${id}/migrate`, data),
  delete: (id: string) => apiDelete(`/api/admin/runtimes/${id}`),
};

// Cloud-provider integration. The panel keeps a registry of
// provider credentials and drives VM creation when an operator
// clicks "Add Node from Provider" in the Nodes UI. Each provider
// type has its own Capabilities — the SPA gates buttons (Set PTR,
// list sizes, etc.) on these so adapters that don't implement a
// feature don't surface broken controls.
export interface ProviderCapabilities {
  set_rdns?: boolean;
  list_sizes?: boolean;
  list_images?: boolean;
  list_regions?: boolean;
}
export interface Provider {
  id: string;
  type: string;
  name: string;
  enabled: boolean;
  config?: Record<string, unknown>;
  capabilities?: ProviderCapabilities;
}
export interface ProviderOption {
  id: string;
  label: string;
  description?: string;
}

export interface ProviderCreateInput {
  type: "pidginhost" | string;
  name: string;
  enabled: boolean;
  config?: Record<string, unknown>;
  // Per-type credential payload — only the matching one is read.
  pidginhost?: { api_token: string; base_url?: string };
}

export interface ProvisionSpec {
  node_type?: Node["node_type"];
  provider_id: string;
  hostname: string;
  image: string;
  size: string;
  region?: string;
  ssh_key_id?: string;
  extras?: Record<string, string>;
  agent_binary_url?: string;
}

export const providers = {
  list: () => apiGet<Provider[]>("/api/admin/providers"),
  create: (data: ProviderCreateInput) => apiPost<Provider>("/api/admin/providers", data),
  delete: (id: string) => apiDelete(`/api/admin/providers/${id}`),
  listImages: (id: string) => apiGet<ProviderOption[]>(`/api/admin/providers/${id}/images`),
  listSizes: (id: string) => apiGet<ProviderOption[]>(`/api/admin/providers/${id}/sizes`),
  listRegions: (id: string) => apiGet<ProviderOption[]>(`/api/admin/providers/${id}/regions`),
  launchNode: (id: string, body: { name: string; spec: ProvisionSpec }) =>
    apiPost<{ node_id: string; install_url: string; install_command: string }>(
      `/api/admin/providers/${id}/nodes`,
      body,
    ),
};

export interface DnsZoneDetail {
  id: string;
  domain_name: string;
  domain_type: string;
  account_kind: AccountKind;
  zone: {
    id: string;
    status: string;
    nameservers: string[];
    admin_email: string;
    serial: number;
    refresh: number;
    retry: number;
    expire: number;
    minimum_ttl: number;
    created_at: string;
    updated_at: string;
  } | null;
  record_count: number;
}

export interface DnsRecord {
  id: string;
  zone_id: string;
  type: string;
  name: string;
  content: string;
  ttl: number;
  priority: number;
  comment: string;
  created_at: string;
  updated_at: string;
}

// One zone copy as the last health poll stored it. Numbers are null when
// the poll did not observe them; expiry values are seconds.
export interface DnsZoneHealth {
  node_id: string;
  zone: string;
  type: string;
  state: "equal" | "behind" | "ahead" | "missing" | "expired" | "unknown";
  serial: number | null;
  primary_serial: number | null;
  expires_in: number | null;
  last_ok_serial: number | null;
  last_ok_expires_in: number | null;
  last_ok_at: string | null;
  last_apply_generation: number | null;
  last_apply_state: string;
  reason: string;
  first_lag_at: string | null;
  checked_at: string;
}

// The node's last cluster snapshot apply.
export interface DnsClusterApply {
  desired_generation: number;
  applied_generation: number;
  applied_at: string | null;
  state: string;
  reason: string;
  conflict_count: number;
  failed_zones: number;
  conflicts: { zone: string; reason: string }[] | null;
  incompatible: boolean;
  attempts: number;
  problem_since: string | null;
  last_result_at: string | null;
}

export interface DnsPendingDeletion {
  zone: string;
  primary_delete: "pending" | "deleted" | "none";
  attempts: number;
  last_error: string;
  created_at: string;
}

export interface DnsNodeHealth {
  node: Node;
  status: "healthy" | "degraded" | "configuring" | "empty" | "error";
  // The reason for the status, when one is known.
  error?: string;
  apply: DnsClusterApply | null;
  // Peers that have not applied a snapshot since this node's new key was approved.
  transfers_interrupted_by: string[];
  pending_deletions: DnsPendingDeletion[];
  zones: DnsZoneHealth[];
}

export interface DnsPublicationStatus {
  zone: string;
  primary_node_id: string | null;
  wait_reason: string;
  last_error: string;
  attempts: number;
}

export interface DnsClusterHealth {
  // When the response was built; last_poll_at is when the data was sampled.
  checked_at: string;
  last_poll_at: string | null;
  next_poll_at: string | null;
  poll_error?: string;
  cluster_error?: string;
  // Two or more nodes publish or are staged now.
  clustered?: boolean;
  nodes: DnsNodeHealth[];
  publications: DnsPublicationStatus[] | null;
}

export interface DnsPromoteZoneRequest {
  node_id: string;
  zone: string;
  notify_remotes: string[];
  acl: string;
}

export interface DnsPromoteZoneResult {
  node_id: string;
  zone: string;
  success: boolean;
  message: string;
  serial: number;
}

export interface DnssecStatus {
  node_id: string;
  zone: string;
  enabled: boolean;
  policy?: string;
  ds_records: string[];
  key_summary: string[];
}

export interface DnssecActionResult {
  node_id: string;
  zone: string;
  success: boolean;
  message: string;
}

export const domains = {
  list: (page = 1) => apiGet<Domain[]>(`/api/admin/domains?page=${page}`),
  getDnsZone: (domainId: string) => apiGet<DnsZoneDetail>(`/api/admin/domains/${domainId}/dns`),
  getDnsRecords: (domainId: string) => apiGet<DnsRecord[]>(`/api/admin/domains/${domainId}/dns/records`),
  // Gives a static site its zone. Repeating it adds what the zone lacks.
  enableDns: (domainId: string) => apiPost<DnsZoneDetail>(`/api/admin/domains/${domainId}/dns/enable`, {}),
  // Marks the domain as owned by its account, which turns its mail on.
  verifyOwnership: (domainId: string) => apiPost<Domain>(`/api/admin/domains/${domainId}/ownership/verify`, {}),
};

// Fleet nameservers: the names every zone lists in its apex NS set, each
// served by one node. revision 0 with no entries means not configured.
export interface FleetNameserverEntry {
  name: string;
  node_id: string;
  node_name: string;
  warnings: string[];
}

export interface FleetNameservers {
  revision: number;
  entries: FleetNameserverEntry[];
  // Set when a save added nameservers: they are staged, not yet published.
  stage?: NSStage;
}

// A staged nameserver change. Candidates are the nodes being added; the
// zone counts track their copies.
export interface NSStage {
  id: string;
  base_revision: number;
  entries: { name: string; node_id: string }[];
  candidates: string[];
  phase: "staging" | "canceling" | "activated" | "canceled";
  blocked_reason: string;
  zones_total: number;
  zones_ready: number;
  activated_revision: number | null;
  converged_at: string | null;
  created_at: string;
  updated_at: string;
  checked_at: string | null;
  activated_at: string | null;
  cancel_requested_at: string | null;
  canceled_at: string | null;
}

export interface NSApplyJob {
  id: string;
  settings_revision: number;
  nameservers: string[];
  phase: "apply" | "verify" | "done" | "canceled";
  changed: number;
  unchanged: number;
  failed: number;
  verified: number;
  // Zones not yet seen serving the job's nameservers.
  pending: number;
  // Zones left unchecked: their account is on a node without DNS, or on none.
  not_served: number;
  last_error: string;
  created_at: string;
  updated_at: string;
}

export interface NSApplyStatus {
  job: NSApplyJob | null;
  // Zones whose node served other names at the last check, capped server side.
  pending_zones: { domain: string; served: string }[];
  pending_zones_total: number;
}

// The operator's extra CAA issuers; defaults are published on every domain.
export interface CAAIssuers {
  issuers: string[];
  defaults: string[];
}

export const dns = {
  health: () => apiGet<DnsClusterHealth>("/api/admin/dns/health"),
  caaIssuers: () => apiGet<CAAIssuers>("/api/admin/dns/caa"),
  saveCAAIssuers: (issuers: string[]) => apiPut<CAAIssuers>("/api/admin/dns/caa", { issuers }),
  nameservers: () => apiGet<FleetNameservers>("/api/admin/dns/nameservers"),
  saveNameservers: (body: { revision: number; entries: { name: string; node_id: string }[] }) =>
    apiPut<FleetNameservers>("/api/admin/dns/nameservers", body),
  nameserverApply: () => apiGet<NSApplyStatus>("/api/admin/dns/nameservers/apply"),
  startNameserverApply: () => apiPost<NSApplyStatus>("/api/admin/dns/nameservers/apply", {}),
  cancelNameserverApply: () => apiPost<NSApplyStatus>("/api/admin/dns/nameservers/apply/cancel", {}),
  nameserverStage: () => apiGet<{ stage: NSStage | null }>("/api/admin/dns/nameservers/stage"),
  cancelNameserverStage: () =>
    apiPost<{ stage: NSStage | null }>("/api/admin/dns/nameservers/stage", { action: "cancel" }),
  promote: (body: DnsPromoteZoneRequest) => apiPost<DnsPromoteZoneResult>("/api/admin/dns/promote", body),
  dnssecStatus: (nodeId: string, zone: string) =>
    apiGet<DnssecStatus>(`/api/admin/dns/dnssec?node_id=${encodeURIComponent(nodeId)}&zone=${encodeURIComponent(zone)}`),
  setDnssec: (body: { node_id: string; zone: string; enabled: boolean; policy?: string }) =>
    apiPut<DnssecStatus>("/api/admin/dns/dnssec", body),
  rotateDnssecKey: (body: { node_id: string; zone: string; key_type: "ksk" | "zsk" }) =>
    apiPost<DnssecActionResult>("/api/admin/dns/dnssec/rollover", body),
  confirmDnssecKskSubmitted: (body: { node_id: string; zone: string; parent_ds_ttl_seconds?: number }) =>
    apiPost<DnssecActionResult>("/api/admin/dns/dnssec/ksk-submitted", body),
};

export const emails = {
  list: (page = 1) => apiGet<EmailAccount[]>(`/api/admin/emails?page=${page}`),
};

export const users = {
  list: (params?: { page?: number; role?: string }) => {
    const sp = new URLSearchParams();
    if (params?.page) sp.set("page", String(params.page));
    if (params?.role) sp.set("role", params.role);
    return apiGet<User[]>(`/api/admin/users?${sp.toString()}`);
  },
  impersonate: (id: string) => apiPost<{ handoff_code: string; account_url: string }>(`/api/admin/impersonate/${id}`, {}),
};

export const stats = {
  get: () => apiGet<{ total_accounts: number; total_resellers: number; total_disk_used_mb: number; total_bandwidth_used_mb: number }>("/api/admin/stats"),
};

// Per-node snapshot returned by /api/admin/fleet/health. Nullable
// Load fields distinguish "agent did not report load" (undefined) from
// "genuinely idle" (0) — the dashboard greys out progress bars for
// the former and renders a live bar for the latter.
export interface FleetHealthEntry {
  node_id: string;
  name: string;
  hostname: string;
  ip_address: string;
  status: string;
  agent_version?: string;
  build_hash?: string;
  bootstrapped: boolean;
  revoked: boolean;
  received_at?: string;
  agent_sent_at?: string;
  revoked_at?: string;
  uptime_seconds: number;
  tenant_count: number;
  cpu_pct?: number;
  mem_pct?: number;
  disk_pct?: number;
  cpu_count?: number;
  mem_total_bytes?: number;
  disk_total_bytes?: number;
  is_fresh: boolean;
}

// NodeEvent wire shape — mirrors models.NodeEvent. Metadata is raw
// JSON; the UI shallow-renders known keys and keeps the rest as
// JSON-stringified fallback.
export interface NodeEvent {
  id: string;
  node_id: string;
  event_id: string;
  event_type: string;
  severity: "info" | "warn" | "error" | string;
  resource_type: string;
  resource_id: string;
  message: string;
  metadata: Record<string, unknown>;
  occurred_at: string;
  received_at: string;
}

export interface FleetEventsResponse {
  events: NodeEvent[];
  total: number;
  limit: number;
  offset: number;
}

export interface FleetEventFilter {
  node_id?: string;
  event_type?: string;
  severity?: string;
  resource_type?: string;
  resource_id?: string;
  since?: string; // RFC3339
  until?: string; // RFC3339
  limit?: number;
  offset?: number;
  // Drops the info-severity events a converged fleet emits on a
  // schedule (drift_fixed, service_up, runtime_progress and friends).
  // They stay in the log; they are just not what the page opens on.
  hide_routine?: boolean;
}

// NodeMetric wire shape — mirrors models.NodeMetric. Periodic host
// samples live in node_metrics rather than node_events so they do not
// bury the operator-relevant rows in the events feed.
export interface NodeMetric {
  id: number;
  node_id: string;
  event_id: string;
  metric_type: string;
  metric_key: string;
  sampled_at: string;
  received_at: string;
  metadata: Record<string, unknown>;
}

export interface FleetMetricsResponse {
  metrics: NodeMetric[];
  metric_type: string;
}

export interface OrphanEntry {
  event_id: string;
  kind: "orphan_detected" | "resource_missing" | string;
  severity: string;
  node_id: string;
  tenant_id: string;
  resource_type: string;
  resource_id: string;
  message: string;
  occurred_at: string;
  received_at: string;
}

export interface OrphansResponse {
  orphans: OrphanEntry[];
  total: number;
}

export interface DeleteOrphanRequest {
  node_id: string;
  tenant_id: string;
  resource_type: string;
  resource_id: string;
}

export interface AdoptOrphanRequest {
  node_id: string;
  tenant_id: string;
  resource_type: string;
  resource_id: string;
  // Optional overrides — backend defaults to "addon" type and a
  // /home/<username>/<name> document_root when these are omitted.
  domain_type?: string;
  document_root?: string;
}

export interface AdoptOrphanResponse {
  id: string;
  account_id: string;
  name: string;
  type: string;
  document_root: string;
  status: string;
}

export const fleet = {
  health: () => apiGet<FleetHealthEntry[]>("/api/admin/fleet/health"),
  events: (filter: FleetEventFilter = {}) => {
    const sp = new URLSearchParams();
    for (const [k, v] of Object.entries(filter)) {
      if (v !== undefined && v !== null && v !== "") {
        sp.set(k, String(v));
      }
    }
    const q = sp.toString();
    return apiGet<FleetEventsResponse>(`/api/admin/fleet/events${q ? "?" + q : ""}`);
  },
  metrics: (metricType: string, limit?: number) => {
    const sp = new URLSearchParams({ metric_type: metricType });
    if (limit) sp.set("limit", String(limit));
    return apiGet<FleetMetricsResponse>(`/api/admin/fleet/metrics?${sp.toString()}`);
  },
  orphans: (nodeID?: string) => {
    const q = nodeID ? `?node_id=${encodeURIComponent(nodeID)}` : "";
    return apiGet<OrphansResponse>(`/api/admin/fleet/orphans${q}`);
  },
  deleteOrphan: (body: DeleteOrphanRequest) =>
    apiPost<null>("/api/admin/fleet/orphans/delete", body),
  adoptOrphan: (body: AdoptOrphanRequest) =>
    apiPost<AdoptOrphanResponse>("/api/admin/fleet/orphans/adopt", body),
};

export type MailQueueAction = "hold" | "release" | "delete" | "requeue";
export type MailLearnClass = "spam" | "ham";

export interface MailActionResult {
  success: boolean;
  message: string;
  stdout: string;
  stderr: string;
}

export const mailOps = {
  queueAction: (nodeID: string, queueID: string, action: MailQueueAction) =>
    apiPost<MailActionResult>("/api/admin/mail/queue/action", {
      node_id: nodeID,
      queue_id: queueID,
      action,
    }),
  learn: (nodeID: string, queueID: string, learnAs: MailLearnClass) =>
    apiPost<MailActionResult>("/api/admin/mail/queue/learn", {
      node_id: nodeID,
      queue_id: queueID,
      learn_as: learnAs,
    }),
};

// Alerts API — derives operator-visible alerts from node_events +
// pki_material and dispatches them to configured channels.
export interface AlertEntry {
  id: string;
  rule: string;
  scope_key: string;
  node_id?: string | null;
  severity: "warn" | "error";
  state: "firing" | "resolved";
  message: string;
  metadata: Record<string, unknown> | null;
  first_fired_at: string;
  last_fired_at: string;
  resolved_at?: string | null;
  silenced_reason?: string | null;
  last_notified_at?: string | null;
  notify_count: number;
}

export interface AlertsListResponse {
  alerts: AlertEntry[];
  total: number;
  limit: number;
  offset: number;
}

export interface AlertFilter {
  rule?: string;
  severity?: string;
  state?: "firing" | "resolved" | "";
  node_id?: string;
  since?: string;
  until?: string;
  limit?: number;
  offset?: number;
}

// "" posts the generic JSON payload; "slack" posts a Slack message.
export type AlertChannelFormat = "" | "slack";

export interface AlertChannelEntry {
  id: string;
  name: string;
  kind: "webhook";
  url?: string;
  secret_set: boolean;
  format?: AlertChannelFormat;
  enabled: boolean;
  min_severity: "warn" | "error";
  created_at: string;
  updated_at: string;
}

export interface AlertChannelInput {
  name: string;
  kind: "webhook";
  enabled: boolean;
  min_severity: "warn" | "error";
  config: { url: string; secret?: string; format?: AlertChannelFormat };
}

export interface AlertDeliveryEntry {
  ID: number;
  AlertID: string;
  ChannelID: string;
  State: "firing" | "resolved";
  DeliveredAt: string;
  Status: "sent" | "failed";
  HTTPStatus?: number | null;
  Error?: string | null;
}

export const alerts = {
  list: (filter: AlertFilter = {}) => {
    const sp = new URLSearchParams();
    for (const [k, v] of Object.entries(filter)) {
      if (v !== undefined && v !== null && v !== "") {
        sp.set(k, String(v));
      }
    }
    const q = sp.toString();
    return apiGet<AlertsListResponse>(`/api/admin/fleet/alerts${q ? "?" + q : ""}`);
  },
  silence: (id: string, reason: string) =>
    apiPost<null>(`/api/admin/fleet/alerts/${id}/silence`, { reason }),
  deliveries: (id: string) =>
    apiGet<AlertDeliveryEntry[]>(`/api/admin/fleet/alerts/${id}/deliveries`),
};

export const alertChannels = {
  list: () => apiGet<AlertChannelEntry[]>("/api/admin/fleet/alert-channels"),
  create: (data: AlertChannelInput) =>
    apiPost<AlertChannelEntry>("/api/admin/fleet/alert-channels", data),
  update: (id: string, data: Partial<AlertChannelInput>) =>
    apiPatch<null>(`/api/admin/fleet/alert-channels/${id}`, data),
  delete: (id: string) =>
    apiDelete(`/api/admin/fleet/alert-channels/${id}`),
  test: (id: string) =>
    apiPost<{ status: string; http_status?: number; error?: string }>(
      `/api/admin/fleet/alert-channels/${id}/test`,
      {}
    ),
};

// CSM security API. Severities are CSM's integers: 0 warning, 1 high,
// 2 critical. The node routes reach CSM through the agent and answer
// 409 csm_not_enabled / 503 csm_unavailable when they cannot.
export interface SecurityList<T> {
  items: T[];
  total: number;
  limit: number;
  offset: number;
}

export interface SecurityFinding {
  id: string;
  node_id: string;
  node_hostname: string;
  remote_finding_id: string;
  hostname: string;
  check: string;
  severity: number;
  message: string;
  details?: string;
  source_ip?: string;
  attacker?: string;
  tenant_id?: string;
  account_id?: string;
  account_username?: string;
  domain?: string;
  mailbox?: string;
  payload: unknown;
  occurred_at: string;
  first_seen_at: string;
  last_seen_at: string;
  occurrences: number;
}

export interface SecurityFindingFilter {
  node_id?: string;
  account_id?: string;
  min_severity?: number;
  check?: string;
  attacker?: string;
  since?: string; // RFC3339, on last_seen_at
  limit?: number;
  offset?: number;
}

export interface SecurityAttacker {
  attacker: string;
  node_count: number;
  findings: number;
  occurrences: number;
  max_severity: number;
  first_seen: string;
  last_seen: string;
  checks: string[];
}

export interface SecurityVerdict {
  id: string;
  node_id: string;
  node_hostname: string;
  ip: string;
  reason: string;
  severity?: string;
  source?: string;
  verdict: "block" | "allow";
  tenant_id?: string;
  note?: string;
  nonce?: string;
  payload: unknown;
  created_at: string;
}

export interface CSMBlock {
  address: string;
  subnet: boolean;
  reason: string;
  source: string;
  blocked_at: string | null;
  expires_at: string | null; // null: permanent
}

function toQuery(params: object): string {
  const sp = new URLSearchParams();
  for (const [k, v] of Object.entries(params)) {
    if (v !== undefined && v !== null && v !== "") sp.set(k, String(v));
  }
  const q = sp.toString();
  return q ? `?${q}` : "";
}

export const security = {
  findings: (filter: SecurityFindingFilter) =>
    apiGet<SecurityList<SecurityFinding>>(`/api/admin/security/findings${toQuery(filter)}`),
  attackers: (params: { since?: string; limit?: number; offset?: number }) =>
    apiGet<SecurityList<SecurityAttacker> & { since: string }>(`/api/admin/security/attackers${toQuery(params)}`),
  verdicts: (params: { node_id?: string; limit?: number; offset?: number }) =>
    apiGet<SecurityList<SecurityVerdict>>(`/api/admin/security/verdicts${toQuery(params)}`),
  blocks: (nodeId: string) =>
    apiGet<{ firewall_enabled: boolean; blocks: CSMBlock[] }>(`/api/admin/nodes/${nodeId}/csm/blocks`),
  checkBlock: (nodeId: string, ip: string) =>
    apiGet<{ ip: string; covering: CSMBlock[] }>(
      `/api/admin/nodes/${nodeId}/csm/blocks/check${toQuery({ ip })}`,
    ),
  unban: (nodeId: string, ip: string) =>
    apiPost<{ ip: string; removed: CSMBlock[] }>(`/api/admin/nodes/${nodeId}/csm/unban`, { ip }),
};

export const connectionLogs = {
  list: (params?: { page?: number; level?: string; node_id?: string; since?: string; until?: string }) => {
    const sp = new URLSearchParams();
    if (params?.page) sp.set("page", String(params.page));
    if (params?.level) sp.set("level", params.level);
    if (params?.node_id) sp.set("node_id", params.node_id);
    if (params?.since) sp.set("since", params.since);
    if (params?.until) sp.set("until", params.until);
    return apiGet<{ id: string; level: string; node_id?: string; node_name: string; target: string; method: string; path: string; status: number; duration_ms: number; message: string; error?: string; created_at: string }[]>(`/api/admin/connection-logs?${sp}`);
  },
  stats: () => apiGet<{ total: number; success: number; warning: number; errors: number }>("/api/admin/connection-logs/stats"),
};

// Backups (ROADMAP #19). Per-node config + fleet-wide catalog.
// Credential round-trip is asymmetric: PUT accepts plaintext keys
// + passphrase, GET returns booleans (`*_set`) so the SPA can show
// "credentials configured" without surfacing the secret.
export interface BackupConfig {
  node_id: string;
  enabled: boolean;
  s3_endpoint: string;
  s3_bucket: string;
  s3_region: string;
  repo_url: string;
  s3_access_key_set: boolean;
  s3_secret_key_set: boolean;
  passphrase_set: boolean;
  retention_daily_days: number;
  retention_weekly_days: number;
  retention_monthly_days: number;
}

export interface BackupConfigInput {
  enabled: boolean;
  s3_endpoint: string;
  s3_bucket: string;
  s3_region: string;
  repo_url: string;
  s3_access_key?: string;
  s3_secret_key?: string;
  repo_passphrase?: string;
  retention_daily_days: number;
  retention_weekly_days: number;
  retention_monthly_days: number;
}

export interface Backup {
  last_restore?: BackupRestore;
  id: string;
  tenant_id: string;
  node_id: string;
  restic_snapshot_id: string;
  bytes: number;
  sha256: string;
  retention_class: string;
  status: string;
  error?: string;
  taken_at: string;
  finished_at?: string;
}

export interface RestoreBackupInput {
  auto_suspend?: boolean;
  auto_resume?: boolean;
}

// A full restore runs in the background; the API answers 202 with the
// queued row. The catalog exposes its latest lifecycle status; agent events
// supply step progress while data is being restored.
export interface BackupRestore {
  id: string;
  tenant_id: string;
  backup_id?: string;
  snapshot_id: string;
  status: "running" | "success" | "failed" | string;
  phase: string;
  error?: string;
  left_suspended: boolean;
  started_at: string;
  finished_at?: string;
  updated_at: string;
}

export interface RestoreBackupResponse {
  restore: BackupRestore;
}

export const backups = {
  getNodeConfig: (nodeID: string) => apiGet<BackupConfig>(`/api/admin/nodes/${nodeID}/backup-config`),
  putNodeConfig: (nodeID: string, data: BackupConfigInput) => apiPut<BackupConfig>(`/api/admin/nodes/${nodeID}/backup-config`, data),
  initNodeRepo: (nodeID: string) => apiPost<{ success: boolean; already_initialised: boolean; message: string }>(`/api/admin/nodes/${nodeID}/backup-config/init`, {}),
  list: (params?: { node_id?: string; account_id?: string; limit?: number }) => {
    const sp = new URLSearchParams();
    if (params?.node_id) sp.set("node_id", params.node_id);
    if (params?.account_id) sp.set("account_id", params.account_id);
    if (params?.limit) sp.set("limit", String(params.limit));
    const qs = sp.toString();
    return apiGet<Backup[]>(`/api/admin/backups${qs ? `?${qs}` : ""}`);
  },
  events: (params?: { backup_id?: string; limit?: number }) => {
    const sp = new URLSearchParams();
    if (params?.backup_id) sp.set("backup_id", params.backup_id);
    if (params?.limit) sp.set("limit", String(params.limit));
    const qs = sp.toString();
    return apiGet<FleetEventsResponse>(`/api/admin/backups/events${qs ? `?${qs}` : ""}`);
  },
  runNow: () => apiPost<{ accepted: boolean }>("/api/admin/backups/run-now", {}),
  restore: (id: string, data: RestoreBackupInput = {}) =>
    apiPost<RestoreBackupResponse>(`/api/admin/backups/${id}/restore`, data),
  forget: (id: string) => apiDelete(`/api/admin/backups/${id}`),
};

// Granular restore (E3+E4). Maps to /api/admin/tenants/:id/backups/...
// The five RestoreKind enum strings match the agent's proto values
// verbatim — the panel deliberately does NOT define its own enum so
// the wire contract stays single-sourced.
export type RestoreKind =
  | "RESTORE_KIND_MAILDIR_FOLDER"
  | "RESTORE_KIND_VCARD"
  | "RESTORE_KIND_CALENDAR"
  | "RESTORE_KIND_DATABASE"
  | "RESTORE_KIND_SITE_FILES";

export type RestoreMode = "RESTORE_MODE_STAGING" | "RESTORE_MODE_OVERWRITE";

export interface RestoreSnapshot {
  id: string;
  time?: string;
  host?: string;
  tags?: string[];
}

export interface RestoreSnapshotsResponse {
  snapshots: RestoreSnapshot[];
}

export interface RestoreEntry {
  path: string;
  size: number;
  mtime?: string;
  is_dir: boolean;
}

export interface RestoreBrowseResponse {
  entries: RestoreEntry[];
}

export interface RestorePathsInput {
  snapshot_id: string;
  paths: string[];
  restore_kind: RestoreKind;
  mode: RestoreMode;
}

export interface RestorePathsResponse {
  job_id: string;
  tenant_suspended: boolean;
}

export const restore = {
  listSnapshots: (tenantID: string) =>
    apiGet<RestoreSnapshotsResponse>(`/api/admin/tenants/${tenantID}/backups/snapshots`),
  browse: (tenantID: string, snapshotID: string, path: string) => {
    const sp = new URLSearchParams();
    if (path) sp.set("path", path);
    const qs = sp.toString();
    return apiGet<RestoreBrowseResponse>(
      `/api/admin/tenants/${tenantID}/backups/snapshots/${encodeURIComponent(snapshotID)}${qs ? `?${qs}` : ""}`,
    );
  },
  submit: (tenantID: string, input: RestorePathsInput) =>
    apiPost<RestorePathsResponse>(`/api/admin/tenants/${tenantID}/backups/restore`, input),
};

export const auditLogs = {
  list: (params?: { page?: number; action?: string; resource_type?: string; user_id?: string; since?: string; until?: string }) => {
    const sp = new URLSearchParams();
    if (params?.page) sp.set("page", String(params.page));
    if (params?.action) sp.set("action", params.action);
    if (params?.resource_type) sp.set("resource_type", params.resource_type);
    if (params?.user_id) sp.set("user_id", params.user_id);
    if (params?.since) sp.set("since", params.since);
    if (params?.until) sp.set("until", params.until);
    return apiGet<AuditLog[]>(`/api/admin/audit-logs?${sp.toString()}`);
  },
};

// --- Database HA clusters (Patroni) ---

export interface DbCluster {
  id: string;
  name: string;
  engine: string;
  endpoint_host: string;
  write_port: number;
  read_port: number;
  max_databases: number;
  sync_mode: string;
  etcd_topology: string;
  status: string;
  created_at: string;
  updated_at: string;
}

export interface DbClusterMember {
  cluster_id: string;
  node_id: string;
  patroni_name: string;
  rest_url: string;
  role: string;
  // Health fields cached by the Phase E reconciler; absent until first
  // successful poll (rendered as "unknown" in the UI).
  state?: string | null;
  lag_bytes?: number | null;
  last_seen_at?: string | null;
  created_at: string;
  updated_at: string;
}

export const dbClusters = {
  list: () => apiGet<DbCluster[]>("/api/admin/db-clusters"),
  get: (id: string) =>
    apiGet<{ cluster: DbCluster; members: DbClusterMember[] }>(`/api/admin/db-clusters/${id}`),
};

// App catalog. Owner-authored app manifests that are pushed to all
// nodes so tenants can install them from their account panel. The
// manifest is a free-form JSON blob validated by the backend
// (slug/name/version/fetch.url+sha256/setup are required). All
// catalog columns are derived from the manifest on the backend;
// only enabled is a separate field.
export interface AppCatalog {
  id: string;
  slug: string;
  name: string;
  version: string;
  category?: string;
  icon?: string;
  description?: string;
  enabled: boolean;
  manifest: Record<string, unknown>;
  created_at?: string;
  updated_at?: string;
}

export const apps = {
  list: () => apiGet<AppCatalog[]>("/api/admin/apps"),
  create: (data: { manifest: unknown; enabled?: boolean }) =>
    apiPost<AppCatalog>("/api/admin/apps", data),
  update: (id: string, data: { manifest: unknown; enabled?: boolean }) =>
    apiPut<AppCatalog>(`/api/admin/apps/${id}`, data),
  delete: (id: string) => apiDelete(`/api/admin/apps/${id}`),
  // Push returns the number of nodes the catalog was sent to plus any
  // per-node errors. When no push service is wired the backend responds
  // with {pushed:0} (success:true, errors:[]).
  push: () =>
    apiPost<{ success: boolean; succeeded?: number; pushed?: number; errors?: string[] }>(
      "/api/admin/apps/push",
      {},
    ),
};
