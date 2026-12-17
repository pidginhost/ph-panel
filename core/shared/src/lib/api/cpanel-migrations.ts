import i18n from "../../i18n";
import { apiDelete, apiGet, apiPost, apiPostBinary, fetchAllPages } from "./client";

export type CpanelMigrationStatus = "pending" | "running" | "success" | "failed" | "canceled";

export type CpanelMigrationPhase =
  | "validating"
  | "preparing_source"
  | "staging"
  | "parsing"
  | "awaiting_review"
  | "applying"
  | "transferring"
  | "completed";

export type CpanelMigrationSource = "remote" | "upload";

/** One thing the import did, or refused to do, to a single resource. */
export interface CpanelImportAction {
  kind: string;
  name: string;
  status: string;
  detail?: string;
}

/** What the import run recorded. The generated passwords are stripped from
 *  this before it is stored: result_json is read back on every view of the
 *  job, and a plaintext copy here would outlive their one reveal. */
export interface CpanelImportResult {
  apply: boolean;
  account_id?: string;
  actions?: CpanelImportAction[];
  warnings?: string[];
  summary?: Record<string, number>;
}

/** Mirrors models.CpanelMigration. The source token and the sealed
 *  credentials have no JSON representation and never reach the browser. */
export interface CpanelMigration {
  id: string;
  created_by: string;
  reseller_id: string;
  source_kind: CpanelMigrationSource;
  source_host?: string;
  source_port?: number;
  source_username?: string;
  insecure_skip_tls: boolean;
  account_id?: string;
  node_id?: string;
  plan_id?: string;
  auto_apply: boolean;
  staging_id?: string;
  archive_bytes?: number;
  result_json?: CpanelImportResult;
  credentials_revealed_at?: string;
  status: CpanelMigrationStatus;
  phase: CpanelMigrationPhase;
  error?: string;
  started_at?: string;
  finished_at?: string;
  created_at: string;
  updated_at: string;
}

/** "unknown" is a real answer, not a failure: a cPanel too old to implement
 *  Features::has_feature cannot say, and that must not block a migration
 *  which would otherwise work. */
export type CpanelBackupFeature = "on" | "off" | "unknown";

export interface CpanelProbeResult {
  main_domain: string;
  backup_feature: CpanelBackupFeature;
  quota_mb_used: number;
  quota_mb_limit: number;
  quota_unlimited: boolean;
  /** ready is the verdict the validating phase would reach, so a source that
   *  probes ready does not fail its first tick for a reason shown here. */
  ready: boolean;
  /** Code for what would stop a job: "backup_feature_off" or
   *  "source_quota_too_small". Translate as errors.<reason>. */
  reason?: string;
  /** Sent with "source_quota_too_small": the quota the account has left and
   *  the room its backup needs, in MB. */
  quota_free_mb?: number;
  backup_needed_mb?: number;
}

export interface CpanelPlanDomain {
  name: string;
  type: string;
  document_root?: string;
}

export interface CpanelPlanDatabase {
  name: string;
  engine: string;
}

export interface CpanelPlanEmail {
  address: string;
  quota_mb?: number;
}

export interface CpanelPlanForwarder {
  source: string;
  destination: string;
}

/** How PH Panel handles one .htaccess rule the site used. */
export type CpanelHtaccessStatus = "covered" | "equivalent" | "manual" | "unsupported";

/** One .htaccess rule as it applies to one site. line is 0 for a finding
 *  about the whole file; feature is translated as
 *  cpanelMigrations.htaccess.feature.<feature>. */
export interface CpanelHtaccessFinding {
  domain: string;
  file: string;
  line: number;
  directive: string;
  text: string;
  status: CpanelHtaccessStatus;
  feature: string;
}

export interface CpanelMigrationPlan {
  username: string;
  main_domain: string;
  plan?: string;
  contact_email?: string;
  domains?: CpanelPlanDomain[];
  databases?: CpanelPlanDatabase[];
  email_accounts?: CpanelPlanEmail[];
  forwarders?: CpanelPlanForwarder[];
  dns_zones?: string[];
  htaccess?: CpanelHtaccessFinding[];
  warnings?: string[];
}

/** One password the import generated. cPanel hashes are not portable, so every
 *  account, database and mailbox gets a new one. */
export interface CpanelCredential {
  kind: string;
  identity: string;
  password: string;
}

export interface CpanelProbeRequest {
  source_host: string;
  source_username: string;
  source_token: string;
  source_port?: number;
  insecure_skip_tls?: boolean;
}

export interface CpanelCreateRequest {
  source_kind: CpanelMigrationSource;
  source_host?: string;
  source_username?: string;
  source_token?: string;
  source_port?: number;
  insecure_skip_tls?: boolean;
  node_id?: string;
  plan_id?: string;
  auto_apply?: boolean;
  /** reseller_id is read by the owner mount only. The reseller mount forces
   *  the job's owner to the caller whatever the body says, so the reseller
   *  wizard does not collect it. */
  reseller_id?: string;
}

/** How much of the archive the node already holds. */
export interface CpanelArchiveOffset {
  offset: number;
  total: number;
}

export interface CpanelMigrationsApi {
  probe(body: CpanelProbeRequest): Promise<CpanelProbeResult>;
  /** list reads every page: the screen has no pager. */
  list(): Promise<CpanelMigration[]>;
  get(id: string): Promise<CpanelMigration>;
  plan(id: string): Promise<CpanelMigrationPlan>;
  create(body: CpanelCreateRequest): Promise<CpanelMigration>;
  apply(id: string): Promise<void>;
  cancel(id: string, reason?: string): Promise<void>;
  credentials(id: string): Promise<CpanelCredential[]>;
  remove(id: string): Promise<void>;
  /** archiveOffset reports where a resumed upload continues from. */
  archiveOffset(id: string): Promise<CpanelArchiveOffset>;
  /** uploadArchiveRange forwards one slice. start is inclusive, end exclusive. */
  uploadArchiveRange(
    id: string,
    slice: Blob,
    range: { start: number; end: number; total: number },
  ): Promise<CpanelArchiveOffset>;
}

export type CpanelMigrationsBase = "/api/admin" | "/api/reseller";

/**
 * createCpanelMigrationsApi builds the client for one mount.
 *
 * One factory rather than two clients: the owner and reseller surfaces serve
 * the same routes and differ only in base path, and a second copy would be
 * free to drift from the server's single handler set.
 */
export function createCpanelMigrationsApi(base: CpanelMigrationsBase): CpanelMigrationsApi {
  const root = `${base}/cpanel-migrations`;

  return {
    async probe(body) {
      const res = await apiPost<CpanelProbeResult>(`${root}/probe`, body);
      return res.data as CpanelProbeResult;
    },
    list() {
      // fetchAllPages turns the absent data of an empty list into [].
      return fetchAllPages((page) => apiGet<CpanelMigration[]>(`${root}?page=${page}&per_page=100`));
    },
    async get(id) {
      const res = await apiGet<CpanelMigration>(`${root}/${id}`);
      return res.data as CpanelMigration;
    },
    async plan(id) {
      const res = await apiGet<CpanelMigrationPlan>(`${root}/${id}/plan`);
      return res.data as CpanelMigrationPlan;
    },
    async create(body) {
      const res = await apiPost<CpanelMigration>(root, body);
      return res.data as CpanelMigration;
    },
    async apply(id) {
      await apiPost<{ phase: string }>(`${root}/${id}/apply`, {});
    },
    async cancel(id, reason) {
      await apiPost<{ status: string }>(`${root}/${id}/cancel`, reason ? { reason } : {});
    },
    async credentials(id) {
      const res = await apiGet<CpanelCredential[]>(`${root}/${id}/credentials`);
      return res.data ?? [];
    },
    async remove(id) {
      await apiDelete<{ status: string }>(`${root}/${id}`);
    },
    async archiveOffset(id) {
      const res = await apiGet<CpanelArchiveOffset>(`${root}/${id}/archive`);
      if (!res.data) throw new Error(i18n.t("cpanelMigrations.offsetNotReported"));
      return res.data;
    },
    async uploadArchiveRange(id, slice, range) {
      // The slice is sent as-is rather than wrapped in JSON or a form: the
      // panel streams the body straight into the node's staging slot, and any
      // encoding here would put the archive back through the panel's memory.
      const res = await apiPostBinary<CpanelArchiveOffset>(
        `${root}/${id}/archive`,
        slice,
        `bytes ${range.start}-${range.end - 1}/${range.total}`,
      );
      if (!res.data) throw new Error(i18n.t("cpanelMigrations.uploadNotAcknowledged"));
      return res.data;
    },
  };
}
