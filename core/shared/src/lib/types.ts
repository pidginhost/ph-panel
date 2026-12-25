import type { AccountKind } from "./account-kind";

export type UserRole = "owner" | "reseller" | "account";

export interface User {
  id: string;
  email: string;
  username: string;
  role: UserRole;
  parent_id?: string;
  display_name: string;
  status: string;
  plan_id?: string;
  totp_enabled: boolean;
  allowed_node_ids?: string[];
  last_login_at?: string;
  created_at: string;
  updated_at: string;
}

export interface Plan {
  kind?: AccountKind;
  id: string;
  name: string;
  description: string;
  disk_space_mb: number;
  bandwidth_mb: number;
  memory_mb: number;
  cpu_cores: number;
  max_domains: number;
  max_subdomains: number;
  max_parked_domains: number;
  max_email_accounts: number;
  max_email_forwarders: number;
  max_email_lists: number;
  email_quota_mb: number;
  outbound_mail_per_hour: number;
  redis_max_memory_mb: number;
  max_databases: number;
  max_database_users: number;
  apps_enabled: string[];
  is_default: boolean;
  cpu_limit: number;
  pmem_mb: number;
  vmem_mb: number;
  max_entry_procs: number;
  nproc: number;
  io_limit: number;
  iops_limit: number;
  inodes_soft: number;
  inodes_hard: number;
  mysql_cpu_limit: number;
  mysql_io_limit: number;
  dedicated_ip: boolean;
  created_by?: string;
  created_at: string;
}

export interface Node {
  id: string;
  name: string;
  hostname: string;
  ip_address: string;
  // Empty when the node has no IPv6 address.
  ipv6_address: string;
  // A dns_only node serves DNS zones and never hosts accounts.
  node_type: "static" | "hosting" | "dns_only";
  mode: "all_in_one" | "independent";
  status: "active" | "provisioning" | "disabled";
  max_accounts: number;
  notes: string;
  agent_url: string;
  agent_token?: string;
  revoked_at?: string;
  dns_enabled: boolean;
  mail_enabled: boolean;
  apps_enabled: boolean;
  redis_enabled: boolean;
  postgresql_enabled: boolean;
  mysql_enabled: boolean;
  // Provider-driven auto-provisioning (migration #48). Manual
  // nodes leave provider_id null and provision_state = "ready";
  // auto-provisioned nodes walk pending → creating → cloud_init
  // → registering → ready, with `error` for terminal-pending-retry.
  provider_id?: string;
  provider_vm_id?: string;
  provision_state?: "ready" | "pending" | "creating" | "cloud_init" | "registering" | "error";
  provision_error?: string;
  labels?: string[];
  created_at: string;
  updated_at: string;
}

export interface NodeService {
  id: string;
  node_id: string;
  service_type: "file_manager" | "database" | "mail";
  engine?: string;
  protocol: string;
  host: string;
  port: number;
  root_path: string;
  extra_config: Record<string, unknown>;
  is_default: boolean;
  created_at: string;
  updated_at: string;
}

export interface Account {
  billing_hold?: boolean;
  kind?: AccountKind;
  id: string;
  user_id: string;
  reseller_id: string;
  plan_id?: string;
  node_id?: string;
  main_domain: string;
  home_dir: string;
  status: string;
  // Addresses from the node's pool the account holds, IPv4 first.
  dedicated_ips?: string[];
  suspension_reason?: string;
  disk_used_mb: number;
  bandwidth_used_mb: number;
  cpu_pct_5min: number;
  concurrent_procs: number;
  error_count_5min: number;
  memory_used_mb: number;
  memory_limit_mb: number;
  override_disk_space_mb?: number | null;
  override_bandwidth_mb?: number | null;
  override_max_domains?: number | null;
  override_max_subdomains?: number | null;
  override_max_email_accounts?: number | null;
  override_max_databases?: number | null;
  override_redis_max_memory_mb?: number | null;
  redis_used_mb?: number;
  runtime_name?: string;
  runtime_version?: string;
  spam_filter_mode?: "standard" | "strict" | "relaxed";
  spam_subject_prefix?: string;
  spam_allowlist?: string[];
  spam_blocklist?: string[];
  spam_score_threshold?: number;
  created_at: string;
}

export interface Domain {
  alias_target_domain_id?: string;
  id: string;
  account_id: string;
  name: string;
  type: string;
  document_root: string;
  status: string;
  mail_routing: "local" | "remote";
  mta_sts_mode?: "none" | "testing" | "enforce";
  // Whether the panel publishes CAA records for its certificate issuers.
  caa_enabled?: boolean;
  directory_index_mode?: "default" | "enabled" | "disabled";
  php_version?: string;
  ssl_enabled: boolean;
  ssl_expires_at?: string;
  ssl_issuer?: string;
  ssl_fingerprint?: string;
  // "acme" (default) or "custom" — drives the SSL panel UI: in
  // "custom" mode we hide the ACME copy and show the cert details
  // + a "Replace / remove cert" pair of actions.
  ssl_mode?: string;
  // Set once the account's ownership is verified; until then the domain's
  // mail stays off. via says how: legacy, delegation, txt, parent, owner
  // or import.
  ownership_verified_at?: string;
  ownership_verified_via?: string;
  username?: string;
  created_at: string;
}

export interface DomainRedirect {
  id: string;
  account_id: string;
  domain_id: string;
  source_path: string;
  target_url: string;
  status_code: number;
  preserve_path: boolean;
  created_at: string;
  updated_at: string;
}

export interface ProtectedDirectoryUser {
  id: string;
  protected_directory_id: string;
  username: string;
  created_at: string;
  updated_at: string;
}

export interface ProtectedDirectory {
  id: string;
  account_id: string;
  domain_id: string;
  path: string;
  realm: string;
  users?: ProtectedDirectoryUser[];
  not_applied?: boolean;
  created_at: string;
  updated_at: string;
}

export interface DomainErrorPage {
  id: string;
  account_id: string;
  domain_id: string;
  status_code: number;
  content_html: string;
  created_at: string;
  updated_at: string;
}

export interface Subdomain {
  id: string;
  domain_id: string;
  prefix: string;
  document_root: string;
  status: string;
}

export interface EmailAccount {
  id: string;
  domain_id: string;
  local_part: string;
  quota_mb: number;
  used_mb: number;
  status: string;
  autoresponder_enabled: boolean;
  autoresponder_subject: string;
  autoresponder_body: string;
  filters: EmailFilter[];
  login_suspended?: boolean;
  incoming_suspended?: boolean;
  outgoing_suspended?: boolean;
  domain_name?: string;
}

// MailboxSuspension names the parts of a mailbox's service that are
// withdrawn; all false is a mailbox in full service.
export interface MailboxSuspension {
  login: boolean;
  incoming: boolean;
  outgoing: boolean;
}

export interface MailboxFolderUsage {
  folder: string;
  display_name: string;
  bytes: number;
  messages: number;
}

export interface MailboxUsage {
  address: string;
  total_bytes: number;
  total_messages: number;
  folders: MailboxFolderUsage[];
}

export interface WebhookEndpoint {
  id: string;
  account_id?: string;
  created_by?: string;
  name: string;
  url: string;
  secret_set: boolean;
  event_types: string[];
  enabled: boolean;
  created_at: string;
  updated_at: string;
}

export interface WebhookDelivery {
  id: string;
  endpoint_id: string;
  event_type: string;
  scope_account_id?: string;
  payload: Record<string, unknown>;
  status: string;
  attempts: number;
  http_status?: number;
  error: string;
  delivered_at?: string;
  created_at: string;
  updated_at: string;
}

export interface EmailFilter {
  id: string;
  name: string;
  enabled: boolean;
  field: "from" | "to" | "cc" | "subject" | "body";
  operator: "contains" | "is";
  value: string;
  action: "keep" | "discard" | "redirect" | "fileinto";
  destination?: string;
}

export interface EmailForwarder {
  id: string;
  domain_id: string;
  source: string;
  destination: string;
}

export interface AuditLog {
  actor_type?: string;
  actor_credential_id?: string;
  on_behalf_of?: string;
  id: string;
  user_id: string | null;
  username?: string;
  user_email?: string;
  role: string;
  action: string;
  resource_type: string;
  resource_id: string;
  ip_address: string;
  details: Record<string, unknown> | null;
  created_at: string;
}

export interface ApiResponse<T> {
  data?: T;
  error?: string;
  meta?: { page: number; per_page: number; total: number };
}
