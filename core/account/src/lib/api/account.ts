import type { AccountKind } from "@phpanel/core-shared/lib/account-kind";
import { apiDelete, apiGet, apiGetBlob, apiPatch, apiPost, apiPostForm, apiPut } from "@phpanel/core-shared/lib/api/client";
import type {
  Domain,
  DomainRedirect,
  DomainErrorPage,
  Subdomain,
  EmailAccount,
  EmailFilter,
  EmailForwarder,
  MailboxSuspension,
  MailboxUsage,
  Account,
  Plan,
  ProtectedDirectory,
  WebhookDelivery,
  WebhookEndpoint,
} from "@phpanel/core-shared/lib/types";

// One signed-in browser. ip and user_agent are those of its latest
// sign-in or refresh; expires_at is when it ends if it is not refreshed.
export interface Session {
  id: string;
  ip: string;
  user_agent: string;
  issued_at: string;
  last_seen_at: string;
  expires_at: string;
  current: boolean;
}

// /api/auth/me serves every signed-in role; /api/account/* refuses resellers.
export const sessions = {
  list: () => apiGet<Session[]>("/api/auth/me/sessions"),
  revoke: (id: string) => apiDelete(`/api/auth/me/sessions/${encodeURIComponent(id)}`),
};

// /api/auth/me serves every signed-in role; /api/account/* refuses resellers.
export const profile = {
  get: () => apiGet<Record<string, unknown>>("/api/auth/me"),
  // Changing email or password needs current_password; a password
  // change ends every session, the caller's included.
  update: (data: { display_name?: string; email?: string; password?: string; current_password?: string }) =>
    apiPut("/api/auth/me", data),
};

export const accountProfile = () => apiGet<{ id: string; kind?: AccountKind; billing_hold?: boolean }>("/api/account/profile");

export interface QuotaUsage {
  used: number;
  limit: number;
  unlimited: boolean;
  percent: number;
}

export interface QuotaSummary {
  disk: QuotaUsage;
  bandwidth: QuotaUsage;
  domains: QuotaUsage;
  subdomains: QuotaUsage;
  email_accounts: QuotaUsage;
  email_forwarders: QuotaUsage;
  databases: QuotaUsage;
  database_users: QuotaUsage;
  parked_domains: QuotaUsage;
  redis: QuotaUsage;
}

export interface QuotaWarning {
  resource: string;
  used_mb: number;
  limit_mb: number;
  percent: number;
  level: "warning" | "critical";
}

export interface AccountUsageResponse {
  account: Account;
  plan?: Plan | null;
  domain_count: number;
  subdomain_count: number;
  email_count: number;
  forwarder_count: number;
  database_count: number;
  db_user_count: number;
  parked_domain_count: number;
  redis_used_mb: number;
  quota_summary: QuotaSummary;
  quota_warnings: QuotaWarning[];
}

export const usage = {
  get: () => apiGet<AccountUsageResponse>("/api/account/usage"),
};

export type SpamFilterMode = "standard" | "strict" | "relaxed";

export interface MailSpamPolicy {
  spam_filter_mode: SpamFilterMode;
  spam_subject_prefix: string;
  spam_allowlist: string[];
  spam_blocklist: string[];
  spam_score_threshold: number;
}

// MailServer and MailClientSettings mirror core/internal/mailclient: the
// servers a mail client uses for a domain's mailboxes. A remotely routed
// domain has none.
export interface MailServer {
  protocol: string;
  host: string;
  port: number;
  security: "tls" | "starttls";
}

export interface MailClientSettings {
  domain: string;
  mail_routing: "local" | "remote";
  incoming?: MailServer;
  outgoing?: MailServer;
}

export const mailSettings = {
  getSpamPolicy: () => apiGet<MailSpamPolicy>("/api/account/mail/spam-policy"),
  updateSpamPolicy: (data: MailSpamPolicy) => apiPut<MailSpamPolicy>("/api/account/mail/spam-policy", data),
};

export const domains = {
  staticList: () => apiGet<Domain[]>("/api/account/domains?static_sites=true"),
  follow: (id: string, target: string) =>
    apiPatch<Domain>(`/api/account/domains/${id}/document-root`, { alias_target_domain_id: target }),
  list: () => apiGet<Domain[]>("/api/account/domains"),
  get: (id: string) => apiGet<{
    domain: Domain;
    subdomains: Subdomain[];
    emails: EmailAccount[];
    forwarders: EmailForwarder[];
    redirects: DomainRedirect[];
    // True when the owning node has dns_enabled=true. When false,
    // DNS records are still stored in the panel and pushed to the
    // agent, but the agent's DNS provisioner is not configured so
    // they are not served.
    dns_supported: boolean;
    // False also when the server could not look the zone up.
    has_dns_zone: boolean;
  }>(`/api/account/domains/${id}`),
  add: (data: { name: string; type?: string; document_root?: string; alias_target_domain_id?: string; ssl_enabled?: boolean }) =>
    apiPost<Domain>("/api/account/domains", data),
  updateDocumentRoot: (id: string, documentRoot: string) =>
    apiPatch<Domain>(`/api/account/domains/${id}/document-root`, { document_root: documentRoot }),
  updateMailRouting: (id: string, mailRouting: "local" | "remote") =>
    apiPatch<Domain>(`/api/account/domains/${id}/mail-routing`, { mail_routing: mailRouting }),
  mailClientSettings: (id: string) => apiGet<MailClientSettings>(`/api/account/domains/${id}/mail-client-settings`),
  updateMTASTSMode: (id: string, mode: "none" | "testing" | "enforce") =>
    apiPatch<Domain>(`/api/account/domains/${id}/mta-sts`, { mta_sts_mode: mode }),
  remove: (id: string, opts?: { keepFiles?: boolean }) =>
    apiDelete<{ status: string; files?: "wiped" | "scheduled" | "shared" | "kept" | "failed" }>(
      opts?.keepFiles
        ? `/api/account/domains/${id}?keep_files=true`
        : `/api/account/domains/${id}`,
    ),
  setCAA: (id: string, enabled: boolean) =>
    apiPatch<Domain>(`/api/account/domains/${id}/caa`, { enabled }),
  setSSL: (id: string, enabled: boolean) =>
    apiPatch<Domain>(`/api/account/domains/${id}/ssl`, { enabled }),
  // Custom SSL pin (GitLab #30). Replaces the ACME-issued cert for
  // this domain with a tenant-supplied one — used by tenants who
  // bring an EV/wildcard cert from a CA the agent can't ACME against.
  uploadCustomSSL: (id: string, cert: string, key: string) =>
    apiPut<Domain>(`/api/account/domains/${id}/ssl/custom`, { cert, key }),
  deleteCustomSSL: (id: string) =>
    apiDelete<Domain>(`/api/account/domains/${id}/ssl/custom`),
};

export type DelegationStatus = "pointed" | "partial" | "not_pointed" | "not_delegated" | "unknown";

// One domain's last parent-zone NS check. stale means the check is missing
// or outdated and the panel has queued a new one; checked_at is null until
// the first check finishes.
export interface DelegationView {
  domain_id: string;
  name: string;
  status: DelegationStatus;
  observed_ns: string[];
  sole_parent: boolean;
  checked_at: string | null;
  stale: boolean;
  error: string;
}

export interface NameserversResponse {
  configured: boolean;
  nameservers: string[];
  domains: DelegationView[];
}

export const nameservers = {
  list: () => apiGet<NameserversResponse>("/api/account/dns/nameservers"),
  get: (domainId: string) => apiGet<DelegationView>(`/api/account/domains/${domainId}/delegation`),
  // A refused check throws an ApiError with status 429 and retryAfter set.
  checkNow: (domainId: string) =>
    apiPost<DelegationView>(`/api/account/domains/${domainId}/delegation/check`, {}),
};

// Whether the account's ownership of a domain is verified, and the TXT
// record that verifies it. The domain's mail stays off until it is.
export interface OwnershipView {
  domain_id: string;
  name: string;
  verified: boolean;
  via: string;
  verified_at: string | null;
  txt_name: string;
  txt_value: string;
}

export const ownership = {
  get: (domainId: string) => apiGet<OwnershipView>(`/api/account/domains/${domainId}/ownership`),
  // A refused check throws an ApiError with status 429 and retryAfter set.
  checkNow: (domainId: string) =>
    apiPost<OwnershipView>(`/api/account/domains/${domainId}/ownership/check`, {}),
};

export interface OnboardingStep {
  key: string;
  label: string;
  complete: boolean;
  href: string;
}

export interface OnboardingResponse {
  state: Record<string, unknown> | null;
  steps: OnboardingStep[];
  completed: boolean;
  skipped: boolean;
}

export const onboarding = {
  get: () => apiGet<OnboardingResponse>("/api/account/onboarding"),
  skip: () => apiPost<OnboardingResponse>("/api/account/onboarding/skip", {}),
  resume: () => apiPost<OnboardingResponse>("/api/account/onboarding/resume", {}),
  complete: () => apiPost<OnboardingResponse>("/api/account/onboarding/complete", {}),
};

export const protectedDirectories = {
  list: (domainId: string) => apiGet<ProtectedDirectory[]>(`/api/account/domains/${domainId}/protected-directories`),
  create: (domainId: string, data: { path: string; realm?: string; users: Array<{ username: string; password: string }> }) =>
    apiPost<ProtectedDirectory>(`/api/account/domains/${domainId}/protected-directories`, data),
  update: (id: string, data: { path: string; realm?: string; users: Array<{ username: string; password: string }> }) =>
    apiPut<ProtectedDirectory>(`/api/account/protected-directories/${id}`, data),
  delete: (id: string) => apiDelete(`/api/account/protected-directories/${id}`),
};

export const domainLogs = {
  errors: (domainId: string, lines = 200) =>
    apiGet<{ domain: string; lines: string[] }>(`/api/account/domains/${domainId}/logs/errors?lines=${lines}`),
  downloadAccess: (domainId: string) =>
    apiGetBlob(`/api/account/domains/${domainId}/logs/access/download`),
};

export const domainRedirects = {
  list: (domainId: string) => apiGet<DomainRedirect[]>(`/api/account/domains/${domainId}/redirects`),
  create: (domainId: string, data: { source_path: string; target_url: string; status_code?: number; preserve_path?: boolean }) =>
    apiPost<DomainRedirect>(`/api/account/domains/${domainId}/redirects`, data),
  delete: (id: string) => apiDelete(`/api/account/redirects/${id}`),
};

export const errorPages = {
  list: (domainId: string) => apiGet<DomainErrorPage[]>(`/api/account/domains/${domainId}/error-pages`),
  set: (domainId: string, code: number, content_html: string) =>
    apiPut<DomainErrorPage>(`/api/account/domains/${domainId}/error-pages/${code}`, { content_html }),
  delete: (domainId: string, code: number) => apiDelete(`/api/account/domains/${domainId}/error-pages/${code}`),
};

export interface DomainHotlinkProtection {
  id?: string;
  domain_id?: string;
  enabled: boolean;
  allowed_hosts: string[];
  protected_extensions: string[];
  allow_empty_referer: boolean;
  redirect_url: string;
}

export interface DomainIPRule {
  id: string;
  domain_id: string;
  cidr: string;
  action: "allow" | "deny";
  created_at?: string;
}

export const hotlinkProtection = {
  get: (domainId: string) => apiGet<DomainHotlinkProtection>(`/api/account/domains/${domainId}/hotlink-protection`),
  set: (domainId: string, data: DomainHotlinkProtection) =>
    apiPut<DomainHotlinkProtection>(`/api/account/domains/${domainId}/hotlink-protection`, data),
  clear: (domainId: string) => apiDelete(`/api/account/domains/${domainId}/hotlink-protection`),
};

export const ipRules = {
  list: (domainId: string) => apiGet<DomainIPRule[]>(`/api/account/domains/${domainId}/ip-rules`),
  create: (domainId: string, data: { cidr: string; action: "allow" | "deny" }) =>
    apiPost<DomainIPRule>(`/api/account/domains/${domainId}/ip-rules`, data),
  delete: (id: string) => apiDelete(`/api/account/ip-rules/${id}`),
};

export const directoryIndex = {
  get: (domainId: string) => apiGet<{ mode: string }>(`/api/account/domains/${domainId}/directory-index`),
  set: (domainId: string, mode: string) =>
    apiPut<{ mode: string }>(`/api/account/domains/${domainId}/directory-index`, { mode }),
};

export interface DomainPHPVersionInfo {
  // Stored override; empty inherits the account default.
  php_version: string;
  // Account runtime family; the selector only renders for "php".
  runtime_name: string;
  // Account-level version inherited while the override is empty.
  default_version: string;
  choices: string[];
}

export type DomainWAFMode = "off" | "on" | "detect";

export interface DomainWAFInfo {
  waf_mode: DomainWAFMode;
  // The client fails closed when an older or malformed response omits this.
  available?: boolean;
}

export const domainWaf = {
  get: (domainId: string) =>
    apiGet<DomainWAFInfo>(`/api/account/domains/${domainId}/waf`),
  set: (domainId: string, mode: DomainWAFMode) =>
    apiPut<{ waf_mode: DomainWAFMode }>(`/api/account/domains/${domainId}/waf`, { waf_mode: mode }),
};

export const domainPhpVersion = {
  get: (domainId: string) =>
    apiGet<DomainPHPVersionInfo>(`/api/account/domains/${domainId}/php-version`),
  set: (domainId: string, version: string) =>
    apiPut<{ php_version: string }>(`/api/account/domains/${domainId}/php-version`, { php_version: version }),
};

export interface DomainDirectoryIndexRule {
  id: string;
  account_id: string;
  domain_id: string;
  path: string;
  mode: "enabled" | "disabled";
  created_at?: string;
}

export const directoryIndexRules = {
  list: (domainId: string) =>
    apiGet<DomainDirectoryIndexRule[]>(`/api/account/domains/${domainId}/directory-index-rules`),
  create: (domainId: string, data: { path: string; mode: "enabled" | "disabled" }) =>
    apiPost<DomainDirectoryIndexRule>(`/api/account/domains/${domainId}/directory-index-rules`, data),
  delete: (id: string) => apiDelete(`/api/account/directory-index-rules/${id}`),
};

export type SiteRuleKind = "header" | "deny" | "front_controller";
export type CanonicalName = "" | "www" | "apex";

export interface DomainSiteRule {
  id: string;
  domain_id: string;
  kind: SiteRuleKind;
  path: string;
  name?: string;
  value?: string;
  created_at?: string;
}

export interface DomainSiteRules {
  rules: DomainSiteRule[];
  asset_cache: boolean;
  canonical_name: CanonicalName;
}

export const siteRules = {
  list: (domainId: string) => apiGet<DomainSiteRules>(`/api/account/domains/${domainId}/site-rules`),
  create: (domainId: string, data: { kind: SiteRuleKind; path: string; name?: string; value?: string }) =>
    apiPost<DomainSiteRule>(`/api/account/domains/${domainId}/site-rules`, data),
  delete: (id: string) => apiDelete(`/api/account/site-rules/${id}`),
  setSettings: (domainId: string, data: { asset_cache: boolean; canonical_name: CanonicalName }) =>
    apiPut<{ asset_cache: boolean; canonical_name: CanonicalName }>(`/api/account/domains/${domainId}/site-settings`, data),
};

export interface AccessStatCount {
  key: string;
  count: number;
}

export interface AccessStatDay {
  day: string;
  requests: number;
  bytes: number;
}

export interface DomainAccessStats {
  total_requests: number;
  unique_visitors: number;
  total_bytes: number;
  parsed_lines: number;
  skipped_lines: number;
  log_present: boolean;
  truncated: boolean;
  top_paths: AccessStatCount[];
  top_referrers: AccessStatCount[];
  status_classes: AccessStatCount[];
  per_day: AccessStatDay[];
}

export const analytics = {
  get: (domainId: string) => apiGet<DomainAccessStats>(`/api/account/domains/${domainId}/analytics`),
};

export interface DeliverabilityCheck {
  record: string;
  status: "ok" | "missing" | "mismatch" | "error";
  expected?: string;
  found?: string;
  detail?: string;
}

export interface DomainDeliverability {
  domain: string;
  zone_managed: boolean;
  checks: DeliverabilityCheck[];
}

export const deliverability = {
  get: (domainId: string) =>
    apiGet<DomainDeliverability>(`/api/account/domains/${domainId}/deliverability`),
};

export interface GitRepository {
  id: string;
  account_id: string;
  name: string;
  repo_path: string;
  clone_url: string;
  deploy_path: string;
  default_branch: string;
  last_commit: string;
  last_commit_message: string;
  last_commit_at?: string;
  created_at: string;
  updated_at: string;
}

export const gitRepositories = {
  list: () => apiGet<GitRepository[]>(`/api/account/git/repositories`),
  create: (data: { name: string; repo_path: string; clone_url?: string; deploy_path?: string; branch?: string }) =>
    apiPost<GitRepository>(`/api/account/git/repositories`, data),
  pull: (id: string) => apiPost<GitRepository>(`/api/account/git/repositories/${id}/pull`, {}),
  deploy: (id: string, data: { deploy_path?: string; branch?: string }) =>
    apiPost<GitRepository>(`/api/account/git/repositories/${id}/deploy`, data),
  delete: (id: string) => apiDelete(`/api/account/git/repositories/${id}`),
};

// DNS records belong to a zone scoped to a single domain. The panel
// auto-creates a zone on first access (with NS + A defaults derived
// from the fleet's DNS-enabled nodes) so the frontend doesn't need a
// separate zone-create step.
export interface DnsRecord {
  id: string;
  zone_id: string;
  type: string;
  name: string;
  content: string;
  ttl: number;
  priority: number;
  comment: string;
  // True for a row the panel publishes and keeps up to date itself.
  managed?: boolean;
  created_at: string;
  updated_at: string;
}

export interface DnsZoneSummary {
  id: string;
  name: string;
  status: string;
  nameservers: string[];
  record_count: number;
  soa: {
    admin_email: string;
    serial: number;
    refresh: number;
    retry: number;
    expire: number;
    minimum_ttl: number;
  };
}

export interface DnsRecordInput {
  type: string;
  name: string;
  content: string;
  ttl?: number;
  priority?: number;
  comment?: string;
}

export const dns = {
  zone: (domainId: string) =>
    apiGet<DnsZoneSummary>(`/api/account/domains/${domainId}/dns`),
  listRecords: (domainId: string) =>
    apiGet<DnsRecord[]>(`/api/account/domains/${domainId}/dns/records`),
  createRecord: (domainId: string, data: DnsRecordInput) =>
    apiPost<DnsRecord>(`/api/account/domains/${domainId}/dns/records`, data),
  updateRecord: (domainId: string, recordId: string, data: DnsRecordInput) =>
    apiPut<DnsRecord>(`/api/account/domains/${domainId}/dns/records/${recordId}`, data),
  deleteRecord: (domainId: string, recordId: string) =>
    apiDelete(`/api/account/domains/${domainId}/dns/records/${recordId}`),
};

export const subdomains = {
  list: (domainId: string) => apiGet<Subdomain[]>(`/api/account/domains/${domainId}/subdomains`),
  add: (domainId: string, data: { prefix: string; document_root?: string }) =>
    apiPost<Subdomain>(`/api/account/domains/${domainId}/subdomains`, data),
  remove: (id: string) => apiDelete(`/api/account/subdomains/${id}`),
};

export const emailAccounts = {
  list: (domainId: string) => apiGet<EmailAccount[]>(`/api/account/domains/${domainId}/email-accounts`),
  listAll: () => apiGet<EmailAccount[]>("/api/account/email-accounts"),
  get: (id: string) => apiGet<EmailAccount>(`/api/account/email-accounts/${id}`),
  create: (domainId: string, data: { local_part: string; password: string; quota_mb?: number }) =>
    apiPost<EmailAccount>(`/api/account/domains/${domainId}/email-accounts`, data),
  updateQuota: (id: string, data: { quota_mb: number }) =>
    apiPatch<EmailAccount>(`/api/account/email-accounts/${id}/quota`, data),
  updateSuspension: (id: string, data: MailboxSuspension) =>
    apiPatch<EmailAccount>(`/api/account/email-accounts/${id}/suspension`, data),
  resetPassword: (id: string, data: { password: string }) =>
    apiPatch<EmailAccount>(`/api/account/email-accounts/${id}/password`, data),
  updateAutoresponder: (id: string, data: { enabled: boolean; subject: string; body: string }) =>
    apiPatch<EmailAccount>(`/api/account/email-accounts/${id}/autoresponder`, data),
  updateFilters: (id: string, filters: EmailFilter[]) =>
    apiPut<EmailAccount>(`/api/account/email-accounts/${id}/filters`, { filters }),
  exportMailbox: (id: string) => apiGetBlob(`/api/account/email-accounts/${id}/export`),
  importMailbox: (id: string, file: File) => {
    const body = new FormData();
    body.append("file", file);
    return apiPostForm<MailboxImportResponse>(`/api/account/email-accounts/${id}/import`, body);
  },
  usage: (id: string) => apiGet<MailboxUsage>(`/api/account/email-accounts/${id}/usage`),
  cleanup: (id: string, data: { action: "empty_folder" | "delete_older_than"; folder: string; older_than_days?: number }) =>
    apiPost<{
      success: boolean;
      message: string;
      removed_messages: number;
      removed_bytes: number;
      usage: MailboxUsage;
    }>(`/api/account/email-accounts/${id}/cleanup`, data),
  delete: (id: string) => apiDelete(`/api/account/email-accounts/${id}`),
};

export const webhooks = {
  events: () => apiGet<string[]>("/api/account/webhook-events"),
  list: () => apiGet<WebhookEndpoint[]>("/api/account/webhooks"),
  create: (data: { name: string; url: string; secret?: string; event_types: string[]; enabled?: boolean }) =>
    apiPost<WebhookEndpoint>("/api/account/webhooks", data),
  update: (id: string, data: { name: string; url: string; secret?: string; event_types: string[]; enabled?: boolean }) =>
    apiPut<WebhookEndpoint>(`/api/account/webhooks/${id}`, data),
  delete: (id: string) => apiDelete(`/api/account/webhooks/${id}`),
  deliveries: (id: string) => apiGet<WebhookDelivery[]>(`/api/account/webhooks/${id}/deliveries`),
};

export interface MailboxImportResponse {
  success: boolean;
  message: string;
  bytes_imported: number;
}

export const emailForwarders = {
  list: (domainId: string) => apiGet<EmailForwarder[]>(`/api/account/domains/${domainId}/email-forwarders`),
  listAll: () => apiGet<EmailForwarder[]>("/api/account/email-forwarders"),
  create: (domainId: string, data: { source?: string; destination: string; catch_all?: boolean }) =>
    apiPost<EmailForwarder>(`/api/account/domains/${domainId}/email-forwarders`, data),
  update: (id: string, data: { source?: string; destination: string; catch_all?: boolean }) =>
    apiPatch<EmailForwarder>(`/api/account/email-forwarders/${id}`, data),
  delete: (id: string) => apiDelete(`/api/account/email-forwarders/${id}`),
};

// Database is the account-facing record of a provisioned database.
// Password never appears on the wire except on create, where it is
// returned once for the operator to copy — the panel never persists
// it.
export interface Database {
  id: string;
  account_id: string;
  name: string;
  engine: string;
  username: string;
  // Where an app connects: set on the list and create responses. port is
  // absent when the engine's default port applies.
  host?: string;
  port?: number;
  created_at: string;
  updated_at: string;
}

export interface CreateDatabaseResponse {
  database: Database;
  // Present only when the panel generated the password. When the
  // operator supplied their own, the panel does not echo it back.
  password?: string;
}

export interface DatabasePasswordResponse {
  database: Database;
  // Present only when the panel generated the rotated password.
  password?: string;
}

// DatabaseNaming carries the prefix every new database and database-user
// name must start with ("<account username>_"). The panel refuses names
// without it, so the form shows it instead of deriving it locally.
export interface DatabaseNaming {
  prefix: string;
}

export interface DatabaseImportResponse {
  success: boolean;
  message: string;
  bytes_imported: number;
}

export const databases = {
  list: () => apiGet<Database[]>("/api/account/databases"),
  create: (data: { name: string; engine: string; username: string; password?: string }) =>
    apiPost<CreateDatabaseResponse>("/api/account/databases", data),
  naming: () => apiGet<DatabaseNaming>("/api/account/databases/naming"),
  exportDump: (id: string) => apiGetBlob(`/api/account/databases/${id}/export`),
  importDump: (id: string, file: File) => {
    const body = new FormData();
    body.append("file", file);
    return apiPostForm<DatabaseImportResponse>(`/api/account/databases/${id}/import`, body);
  },
  rotatePassword: (id: string, data: { password?: string }) =>
    apiPatch<DatabasePasswordResponse>(`/api/account/databases/${id}/password`, data),
  delete: (id: string) => apiDelete(`/api/account/databases/${id}`),
};

export interface DatabaseGrant {
  database_id: string;
  database_name: string;
  privileges: string[];
  created_at?: string;
  updated_at?: string;
}

export interface DatabaseUser {
  id: string;
  account_id: string;
  engine: string;
  username: string;
  grants?: DatabaseGrant[];
  created_at: string;
  updated_at: string;
}

export interface DatabaseUserPasswordResponse {
  user: DatabaseUser;
  password?: string;
}

export const databaseUsers = {
  list: () => apiGet<DatabaseUser[]>("/api/account/database-users"),
  create: (data: { engine: string; username: string; password?: string }) =>
    apiPost<DatabaseUserPasswordResponse>("/api/account/database-users", data),
  updateGrants: (id: string, grants: { database_id: string; privileges: string[] }[]) =>
    apiPut<DatabaseUser>(`/api/account/database-users/${id}/grants`, { grants }),
  rotatePassword: (id: string, data: { password?: string }) =>
    apiPatch<DatabaseUserPasswordResponse>(`/api/account/database-users/${id}/password`, data),
  delete: (id: string) => apiDelete(`/api/account/database-users/${id}`),
};

export interface Backup {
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

// A full restore runs in the background and signs the tenant out while it
// runs; this row is how they learn the outcome afterwards.
export interface BackupRestore {
  id: string;
  tenant_id: string;
  backup_id?: string;
  snapshot_id: string;
  status: "running" | "success" | "failed" | string;
  phase: string;
  error?: string;
  // True when the restore ended with the account suspended, e.g. because it
  // stopped after it had started replacing files.
  left_suspended: boolean;
  started_at: string;
  finished_at?: string;
  updated_at: string;
}

export interface AccountBackupsResponse {
  enabled: boolean;
  backups: Backup[];
  limit: number;
  last_restore?: BackupRestore | null;
}

export const backups = {
  list: (limit = 50) => apiGet<AccountBackupsResponse>(`/api/account/backups?limit=${limit}`),
  // Answers 202 once the restore is queued; it has not run yet.
  restore: (id: string) => apiPost<{ restore: BackupRestore }>(`/api/account/backups/${id}/restore`, {}),
  download: (id: string) => apiGetBlob(`/api/account/backups/${id}/download`),
};

export const apps = {
  list: () => apiGet<{ app: string; enabled: boolean }[]>("/api/account/apps"),
  getSession: (app: string) => apiGet<{ token: string; app_url: string; preferences: Record<string, unknown>; credentials: Record<string, unknown> }>(`/api/account/apps/${app}/session`),
};

export interface APIToken {
  id: string;
  name: string;
  // `token` is only present in create/rotate responses — never on list.
  // The frontend shows it exactly once, then clears it from state.
  token?: string;
  scopes: string[];
  allowed_ips: string[];
  last_used_at: string | null;
  expires_at: string | null;
  rotated_at: string | null;
  created_at: string;
}

// InstallRecord is the installed_apps row returned immediately (202) by the
// async install endpoint. Poll GET …/installs/{id} until status is "ready"
// (url present), "failed" (message set) or "unconfirmed" (nobody can tell how
// it ended; the site may work and its database is kept).
export interface InstallRecord {
  id: string;
  status: string;
  url?: string;
  message?: string;
  app_slug?: string;
  agent_job_id?: string;
  database_id?: string;
  // True when the install created its database.
  database_owned?: boolean;
  // True when the folder has the files of an earlier install, so nothing was installed.
  wrote_nothing?: boolean;
}

// One-click app installer. Today: WordPress only. The endpoint
// provisions a fresh DB on the agent + installs WP in one
// synchronous call; expect ~10-15s on a healthy node so callers
// must NOT use a tight HTTP timeout.
export interface InstallWordPressInput {
  // Optional sub-path under the domain's docroot. "" or "/" installs
  // at the domain root; "/blog" installs into <docroot>/blog.
  path?: string;
  title: string;
  admin_user: string;
  admin_email: string;
  admin_password: string;
}
export interface InstallWordPressResult {
  success: boolean;
  already_installed: boolean;
  path: string;
  login_url: string;
  site_url: string;
  db_name: string;
  db_user: string;
  message: string;
}
export interface WordPressInstallEntry {
  path: string;
  site_url: string;
  login_url: string;
  db_name: string;
  db_user: string;
  installed: boolean;
  plugins?: WordPressExtension[];
  themes?: WordPressExtension[];
  inventory_error?: string;
  ssl_pending?: boolean;
  // Installed from the app catalog: the server uninstalls it only as an app.
  managed_as_app?: boolean;
  // An install that did not finish, or that found a WordPress already there.
  // Its uninstall deletes no files.
  status?: "failed";
  wrote_nothing?: boolean;
}
export interface WordPressExtension {
  name: string;
  title: string;
  version: string;
  status: string;
  update_available: boolean;
  update_version: string;
}
export interface WordPressStatus {
  // True when an install exists at the domain root specifically.
  // Multi-install consumers should iterate `installs` instead.
  installed: boolean;
  site_url?: string;
  login_url?: string;
  db_name?: string;
  db_user?: string;
  installs?: WordPressInstallEntry[];
  can_install?: boolean;
}
export interface UninstallWordPressInput {
  // Empty / "/" targets the root install. Otherwise the sub-path
  // exactly as it appears in WordPressInstallEntry.path
  // (e.g. "/blog").
  path?: string;
}
export interface UninstallWordPressResult {
  // partial: an earlier try may have deleted some.
  files?: "wiped" | "kept" | "partial";
  success: boolean;
  already_uninstalled: boolean;
  path: string;
  message: string;
}
export interface UpdateWordPressResult {
  success: boolean;
  pending?: boolean;
  path: string;
  backup_id: string;
  backup_snapshot_id: string;
  message: string;
}
export const apps_installer = {
  installWordPress: (domainID: string, body: InstallWordPressInput) =>
    apiPost<InstallWordPressResult>(`/api/account/domains/${domainID}/install/wordpress`, body),
  // With background the server answers pending and a backup_id. Repeat the call
  // with that id until pending is gone.
  updateWordPress: (domainID: string, body: { path?: string; background?: boolean; backup_id?: string }) =>
    apiPost<UpdateWordPressResult>(`/api/account/domains/${domainID}/install/wordpress/update`, body),
  // keepFiles removes only the database and the entry in the panel. The server
  // accepts it only for an uninstall it refuses with app_folder_unknown,
  // app_folder_shared or wordpress_files_not_found.
  uninstallWordPress: (domainID: string, body: UninstallWordPressInput, opts?: { keepFiles?: boolean }) =>
    apiDelete<UninstallWordPressResult>(
      `/api/account/domains/${domainID}/install/wordpress${opts?.keepFiles ? "?keep_files=true" : ""}`,
      body,
    ),
  wordPressStatus: (domainID: string) =>
    apiGet<WordPressStatus>(`/api/account/domains/${domainID}/install/wordpress`),
  // Generic app installer (Plan 2 / app-installer backend).
  listInstallableApps: () =>
    apiGet<{ apps: InstallableApp[] }>("/api/account/installable-apps"),
  // Returns 202 with an InstallRecord (status:"installing"). Poll
  // installStatus until status is "ready", "failed" or "unconfirmed".
  installApp: (
    domainID: string,
    slug: string,
    body: {
      inputs: Record<string, string>;
      path?: string;
      sizing_level?: string;
      database?: { source: "new" | "existing"; database_id?: string; password?: string };
    },
  ) =>
    apiPost<InstallRecord>(
      `/api/account/domains/${domainID}/apps/${slug}/install`,
      body,
    ),
  // Poll this endpoint after a 202 install. Returns the install row;
  // status transitions: "installing" → "ready" (url set) | "failed"
  // (message set) | "unconfirmed". Stop polling on any terminal state.
  installStatus: (domainID: string, installID: string) =>
    apiGet<InstallRecord>(`/api/account/domains/${domainID}/apps/installs/${installID}`),
  listInstalledApps: (domainID: string) =>
    apiGet<{ apps: InstalledAppEntry[] }>(`/api/account/domains/${domainID}/apps`),
  // keepFiles removes the app from the panel, its own database and cron jobs
  // included, without deleting any file. For an app the panel can remove itself
  // the server accepts it only after app_folder_unknown or app_folder_shared.
  uninstallApp: (domainID: string, installID: string, opts?: { keepFiles?: boolean }) =>
    apiDelete<{ status: string; files?: "wiped" | "kept" }>(
      `/api/account/domains/${domainID}/apps/installs/${installID}${opts?.keepFiles ? "?keep_files=true" : ""}`,
    ),
};

// Generic app-installer types (Plan 2 backend).
export interface InstallableAppField {
  key: string;
  label: string;
  type: "text" | "password" | "email" | "number" | "select" | "radio" | "checkbox";
  required?: boolean;
  default?: string;
  options?: { value: string; label: string }[];
  validation?: string;
  secret?: boolean;
}

export interface InstallableApp {
  slug: string;
  name: string;
  version: string;
  icon?: string;
  description?: string;
  category?: string;
  inputs: InstallableAppField[];
  sizing?: { default: string; presets: { level: string; note: string }[] };
  needs_db?: boolean;
  db_engine?: string;
  db_shareable?: boolean;
}

export interface InstalledAppEntry {
  id: string;
  app_slug: string;
  app_version: string;
  install_path: string;
  // Set for an install on a subdomain of the domain.
  subdomain_id?: string;
  database_id?: string;
  // True when the install created its database; uninstall removes only such a database.
  database_owned?: boolean;
  // True when the folder had the files of an earlier install; uninstall then deletes no files.
  wrote_nothing?: boolean;
  status: string;
  url: string;
}

// What keeps the panel from emptying an app's folder: data.blocked_by of app_folder_shared.
export interface AppFolderBlocker {
  kind: "site" | "app" | "app_unknown_folder";
  name: string;
  app?: string;
}

// Runtime selector — current account runtime + the panel-supplied
// allowlist of (name, version) pairs the SPA renders into a select.
// Choices are server-driven so the SPA picks up new versions on
// agent rollouts without a frontend deploy.
export interface RuntimeSettings {
  name: string;
  version: string;
  choices: Record<string, string[]>;
}

export const runtime = {
  get: () => apiGet<RuntimeSettings>("/api/account/runtime"),
  update: (data: { name: string; version: string }) =>
    apiPut<RuntimeSettings>("/api/account/runtime", data),
};

// Per-tenant php.ini overrides (GitLab #40). Backend whitelists keys
// + caps values; SPA renders one row per `allowed[key]`, prefilled
// from `overrides[key]`. Empty values clear an override.
export interface PHPIniSetting {
  kind: "size" | "duration_seconds" | "int" | "bool" | "timezone";
  max?: number;
}

export interface PHPIniOverridesPayload {
  overrides: Record<string, string>;
  allowed: Record<string, PHPIniSetting>;
}

// Per-tenant cron jobs (GitLab #42). Schedule is either a 5-field
// cron expression or one of @hourly, @daily, @weekly, @monthly,
// @yearly, @reboot.
export interface CronJob {
  id: string;
  account_id: string;
  schedule: string;
  command: string;
  comment: string;
  enabled: boolean;
  created_at: string;
  updated_at: string;
}

export interface CronJobInput {
  schedule: string;
  command: string;
  comment?: string;
  enabled?: boolean;
}

export const cronJobs = {
  list: () => apiGet<CronJob[]>("/api/account/cron-jobs"),
  create: (data: CronJobInput) => apiPost<CronJob>("/api/account/cron-jobs", data),
  update: (id: string, data: CronJobInput) => apiPut<CronJob>(`/api/account/cron-jobs/${id}`, data),
  remove: (id: string) => apiDelete(`/api/account/cron-jobs/${id}`),
};

export const phpIni = {
  get: () => apiGet<PHPIniOverridesPayload>("/api/account/runtime/ini-overrides"),
  update: (overrides: Record<string, string>) =>
    apiPut<PHPIniOverridesPayload>("/api/account/runtime/ini-overrides", { overrides }),
};

export const apiTokens = {
  list: () => apiGet<APIToken[]>("/api/account/api-tokens"),
  create: (data: { name: string; scopes: string[]; expires_in_days?: number; allowed_ips?: string[] }) =>
    apiPost<APIToken & { token: string }>("/api/account/api-tokens", data),
  rotate: (id: string) =>
    apiPost<APIToken & { token: string }>(`/api/account/api-tokens/${id}/rotate`, {}),
  delete: (id: string) => apiDelete(`/api/account/api-tokens/${id}`),
};
