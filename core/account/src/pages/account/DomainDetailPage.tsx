import { useAccountKind } from "@phpanel/core-shared/lib/account-kind";
import { StaticNames } from "./StaticNames";
import { useCallback, useEffect, useRef, useState } from "react";
import { useNavigate, useParams } from "react-router";
import { useTranslation } from "react-i18next";
import { DomainDelegationPanel } from "../../components/DomainDelegationPanel";
import { DomainOwnershipPanel } from "../../components/DomainOwnershipPanel";
import {
  domains as domainsApi,
  subdomains as subdomainsApi,
  domainRedirects as domainRedirectsApi,
  protectedDirectories as protectedDirectoriesApi,
  errorPages as errorPagesApi,
  hotlinkProtection as hotlinkApi,
  ipRules as ipRulesApi,
  directoryIndex as directoryIndexApi,
  domainPhpVersion as domainPhpVersionApi,
  domainWaf as domainWafApi,
  type DomainWAFMode,
  type DomainPHPVersionInfo,
  directoryIndexRules as directoryIndexRulesApi,
  analytics as analyticsApi,
  domainLogs as domainLogsApi,
  dns as dnsApi,
  apps_installer,
} from "../../lib/api/account";
import type { DnsRecord, WordPressInstallEntry, DomainHotlinkProtection, DomainIPRule, DomainDirectoryIndexRule, DomainAccessStats, InstallableApp, InstalledAppEntry, AppFolderBlocker } from "../../lib/api/account";
import { AppInstallForm } from "../../components/AppInstallForm";
import type { Domain, DomainRedirect, DomainErrorPage, Subdomain, EmailAccount, EmailForwarder, ProtectedDirectory } from "@phpanel/core-shared/lib/types";
import { Textarea } from "@phpanel/ui/components/textarea";
import { toast } from "sonner";
import { apiErrorCode } from "@phpanel/core-shared/lib/api/client";
import { DomainEmailSummary } from "../../components/email/DomainEmailSummary";
import { DomainCAASwitch } from "../../components/DomainCAASwitch";
import { ApiError } from "@phpanel/core-shared/lib/api/client";
import { Button } from "@phpanel/ui/components/button";
import { IconButton } from "@phpanel/core-shared/components/ui/icon-button";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";
import { formatBytes, formatCount, formatDate, NO_VALUE } from "@phpanel/core-shared/lib/format";
import { StatusBadge, statusLabel } from "@phpanel/core-shared/components/ui/status-badge";
import { domainTypeLabel } from "./DomainsPage";
import { Input } from "@phpanel/ui/components/input";
import { Label } from "@phpanel/ui/components/label";
import { Checkbox } from "@phpanel/ui/components/checkbox";
import { Badge } from "@phpanel/ui/components/badge";
import { Card, CardContent, CardHeader, CardTitle } from "@phpanel/ui/components/card";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@phpanel/ui/components/tabs";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@phpanel/ui/components/table";
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@phpanel/ui/components/alert-dialog";
import {
  Dialog,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@phpanel/ui/components/dialog";
import { ArrowLeft, Plus, Trash2, AlertTriangle, Download, Pencil, RefreshCw, Lock, FileText } from "lucide-react";
import {
  Select, SelectContent, SelectItem, SelectTrigger, SelectValue,
} from "@phpanel/ui/components/select";
import { StaticSiteTab } from "./StaticSiteTab";
import { SiteRulesTab } from "./SiteRulesTab";
import { staticSites, type SiteStatus } from "../../lib/api/static-sites";
import { useQuota } from "../../hooks/useQuota";

export const ERROR_PAGE_MAX_CONTENT_BYTES = 64 * 1024;

const errorPageTextEncoder = new TextEncoder();

export function errorPageContentByteLength(content: string): number {
  return errorPageTextEncoder.encode(content).length;
}

export function clampErrorPageContent(content: string): string {
  if (errorPageContentByteLength(content) <= ERROR_PAGE_MAX_CONTENT_BYTES) {
    return content;
  }

  let bytes = 0;
  let clamped = "";
  for (const char of content) {
    const charBytes = errorPageContentByteLength(char);
    if (bytes + charBytes > ERROR_PAGE_MAX_CONTENT_BYTES) break;
    bytes += charBytes;
    clamped += char;
  }
  return clamped;
}

function errorPageForCode(pages: DomainErrorPage[], code: string): DomainErrorPage | undefined {
  return pages.find((page) => String(page.status_code) === code);
}

function upsertErrorPage(pages: DomainErrorPage[], page: DomainErrorPage): DomainErrorPage[] {
  return [...pages.filter((existing) => existing.status_code !== page.status_code), page]
    .sort((a, b) => a.status_code - b.status_code);
}

// What each delete removes, in the customer's words. Other types use the generic text.
const deleteDescriptionKeys: Record<string, string> = {
  wp_install: "domainDetail.deleteAppDescription",
  protected_dir: "domainDetail.deleteProtectedDirDescription",
  error_page: "domainDetail.deleteErrorPageDescription",
  ip_rule: "domainDetail.deleteIPRuleDescription",
  dir_index_rule: "domainDetail.deleteDirRuleDescription",
};

// What an app uninstall does to the files. The panel deletes them only for an
// install the server has confirmed; a listed "installing" may have ended since.
function uninstallFilesKey(status?: string, wroteNothing?: boolean): string {
  if (wroteNothing) return "domainDetail.uninstallAppNothing";
  if (status === "ready") return "domainDetail.uninstallAppReady";
  if (status === "unconfirmed") return "domainDetail.uninstallAppUnconfirmed";
  return status === "installing" ? "domainDetail.uninstallAppInstalling" : "domainDetail.uninstallAppFailed";
}

// What else it removes. A site whose install is not confirmed may work, and stops without its database.
function uninstallRemovesKey(status?: string, databaseOwned?: boolean): string {
  if (!databaseOwned) return "domainDetail.appKeepFilesRemovesNoDatabase";
  return status === "installing" || status === "unconfirmed" ? "domainDetail.uninstallAppRemovesDatabase" : "domainDetail.appKeepFilesRemoves";
}

// The address of an install: the server's, or, as an unconfirmed install has
// none, the site's. Empty when its subdomain is gone.
function installURL(install: InstalledAppEntry, domain: Domain, subs: Subdomain[]): string {
  if (install.url || install.status !== "unconfirmed") return install.url;
  const prefix = subs.find((sub) => sub.id === install.subdomain_id)?.prefix;
  if (install.subdomain_id && !prefix) return "";
  return `${domain.ssl_enabled ? "https" : "http"}://${prefix ? `${prefix}.` : ""}${domain.name}${install.install_path ?? ""}`;
}

function sortDirectoryIndexRules(rules: DomainDirectoryIndexRule[]): DomainDirectoryIndexRule[] {
  return [...rules].sort((a, b) => a.path.localeCompare(b.path));
}

// The answers to an app or WordPress uninstall that offer to keep the files.
const keepFilesReasonKeys = {
  app_folder_unknown: "domainDetail.appKeepFilesReasonUnknown",
  app_folder_shared: "domainDetail.appKeepFilesReasonShared",
  wordpress_files_not_found: "wpInstall.keepFilesReasonNotFound",
  wordpress_files_unreadable: "wpInstall.keepFilesReasonUnreadable",
  wordpress_uninstall_failed_on_agent: "wpInstall.keepFilesReasonIncomplete",
} as const;
type KeepFilesReason = keyof typeof keepFilesReasonKeys;
const KEEP_FILES_DELAY_MS = 1000;

const blockerReasonKeys: Record<AppFolderBlocker["kind"], string> = {
  site: "domainDetail.appKeepFilesReasonSite",
  app: "domainDetail.appKeepFilesReasonApp",
  app_unknown_folder: "domainDetail.appKeepFilesReasonAppUnknown",
};

function folderBlocker(err: unknown): AppFolderBlocker | undefined {
  const data = (err as { data?: { blocked_by?: AppFolderBlocker } } | null)?.data;
  return data?.blocked_by && data.blocked_by.kind in blockerReasonKeys ? data.blocked_by : undefined;
}

type DomainWAFState =
  | { domainID: string; status: "loading" | "error" }
  // available is what the node reported on its last heartbeat. A node whose
  // host cannot serve ModSecurity (no packaged nginx connector, or bootstrap
  // has not converged the rule tree) would fail the domain's provisioning,
  // so enabled modes are not offered. Off remains available for a domain
  // whose node lost the capability while WAF was enabled.
  | { domainID: string; status: "ready"; mode: DomainWAFMode; available: boolean };

function isDomainWAFMode(mode: unknown): mode is DomainWAFMode {
  return mode === "off" || mode === "on" || mode === "detect";
}

function dnsContentPlaceholder(type: string) {
  if (type === "A") return "1.2.3.4";
  if (type === "CAA") return '0 issue "letsencrypt.org"';
  return "";
}

export function DomainDetailPage() {
  const { t, i18n } = useTranslation();
  // Noon keeps a date-only day on the same calendar day in every time zone.
  const formatDay = (day: string) => {
    const date = new Date(`${day}T12:00:00`);
    return Number.isNaN(date.getTime()) ? day : formatDate(date);
  };
  const appStatusLabel = (status: string) =>
    i18n.exists(`domainDetail.appStatus.${status}`) ? t(`domainDetail.appStatus.${status}`) : statusLabel(status);
  const { id } = useParams();
  const navigate = useNavigate();
  const [domain, setDomain] = useState<Domain | null>(null);
  const [subs, setSubs] = useState<Subdomain[]>([]);
  const [emails, setEmails] = useState<EmailAccount[]>([]);
  const [forwarders, setForwarders] = useState<EmailForwarder[]>([]);
  const [redirects, setRedirects] = useState<DomainRedirect[]>([]);
  const [protectedDirs, setProtectedDirs] = useState<ProtectedDirectory[]>([]);
  const [errorPagesList, setErrorPagesList] = useState<DomainErrorPage[]>([]);
  const [hotlink, setHotlink] = useState<DomainHotlinkProtection>({
    enabled: false, allowed_hosts: [], protected_extensions: [], allow_empty_referer: true, redirect_url: "",
  });
  const [hotlinkHostsText, setHotlinkHostsText] = useState("");
  const [hotlinkExtsText, setHotlinkExtsText] = useState("");
  const [savingHotlinkDomains, setSavingHotlinkDomains] = useState<ReadonlySet<string>>(() => new Set());
  const savingHotlink = id ? savingHotlinkDomains.has(id) : false;
  // Saving sends the whole policy, so the form only shows once the domain's
  // stored policy has loaded; a form of defaults would overwrite it.
  const [hotlinkLoad, setHotlinkLoad] = useState<{ domainID: string; status: "loading" | "ready" } | { domainID: string; status: "error"; message: string } | null>(null);
  const hotlinkView = hotlinkLoad && hotlinkLoad.domainID === id ? hotlinkLoad : null;
  const [ipRulesList, setIpRulesList] = useState<DomainIPRule[]>([]);
  const [newRuleCidr, setNewRuleCidr] = useState("");
  const [newRuleAction, setNewRuleAction] = useState("deny");
  const [directoryIndexMode, setDirectoryIndexMode] = useState("default");
  const [wafState, setWafState] = useState<DomainWAFState | null>(null);
  const [savingWafDomains, setSavingWafDomains] = useState<ReadonlySet<string>>(() => new Set());
  const [savingDirectoryIndex, setSavingDirectoryIndex] = useState(false);
  const [directoryIndexRulesList, setDirectoryIndexRulesList] = useState<DomainDirectoryIndexRule[]>([]);
  const [newDirRulePath, setNewDirRulePath] = useState("");
  const [newDirRuleMode, setNewDirRuleMode] = useState("enabled");
  const [analytics, setAnalytics] = useState<DomainAccessStats | null>(null);
  const [analyticsLoading, setAnalyticsLoading] = useState(false);
  const [analyticsLoadedFor, setAnalyticsLoadedFor] = useState<string | null>(null);
  const [analyticsError, setAnalyticsError] = useState(false);
  const staticAccount = useAccountKind() === "static";
  const [activeTab, setActiveTab] = useState(staticAccount ? "static" : "subdomains");
  const [errorLogLines, setErrorLogLines] = useState<string[]>([]);
  const [dnsRecords, setDnsRecords] = useState<DnsRecord[]>([]);
  // A hosting domain always has a zone; a static site only when an owner turned DNS on.
  const [staticZone, setStaticZone] = useState(false);
  // The site's own tab replaces a DNS tab that is gone, as on a move to a site without a zone.
  const shownTab = staticAccount && activeTab === "dns" && !staticZone ? "static" : activeTab;
  const [dnsSupported, setDnsSupported] = useState(true);
  const [loading, setLoading] = useState(true);
  const [loadError, setLoadError] = useState("");
  // Per-section read failures, so a failed read is not shown as "nothing configured".
  const [sectionErrors, setSectionErrors] = useState<Record<string, string>>({});
  // Sections read at least once for the domain on screen.
  const loadedSectionsRef = useRef<Set<string>>(new Set());
  const [errorLogLoading, setErrorLogLoading] = useState(false);
  // The add form whose request is in flight; one add runs at a time.
  const [submittingForm, setSubmittingForm] = useState<string | null>(null);
  // keepFiles is the code the server refused an app uninstall with: the dialog
  // then offers to remove the app from the panel and keep its files.
  const [deleteTarget, setDeleteTarget] = useState<{
    type: string;
    id: string;
    label: string;
    databaseOwned?: boolean;
    wroteNothing?: boolean;
    status?: string;
    keepFiles?: KeepFilesReason;
    blockedBy?: AppFolderBlocker;
  } | null>(null);
  const [deleting, setDeleting] = useState(false);
  // The refusal comes back within milliseconds and the choice takes the place
  // of the button just clicked, so it opens for clicks only after a moment.
  const [keepFilesReady, setKeepFilesReady] = useState(false);
  const deleteCancelRef = useRef<HTMLButtonElement>(null);
  const keepFilesReason = deleteTarget?.keepFiles;
  useEffect(() => {
    if (!keepFilesReason) return;
    deleteCancelRef.current?.focus();
    const timer = setTimeout(() => setKeepFilesReady(true), KEEP_FILES_DELAY_MS);
    return () => {
      clearTimeout(timer);
      setKeepFilesReady(false);
    };
  }, [keepFilesReason]);
  useEffect(() => setDeleteTarget(null), [id]);
  const [aliasTargets, setAliasTargets] = useState<Domain[]>([]);
  const [aliasTarget, setAliasTarget] = useState("");
  const [docRootOpen, setDocRootOpen] = useState(false);
  const [docRootValue, setDocRootValue] = useState("");
  const [savingDocRoot, setSavingDocRoot] = useState(false);
  const [phpVersionState, setPhpVersionState] = useState<{
    domainID: string;
    info: DomainPHPVersionInfo;
  } | null>(null);
  const [savingPhpVersionDomains, setSavingPhpVersionDomains] = useState<ReadonlySet<string>>(() => new Set());
  const currentDomainIDRef = useRef<string | undefined>(id);
  currentDomainIDRef.current = id;
  const [site, setSite] = useState<{ domainID: string; status: SiteStatus }>();
  const staticStatus = site && site.domainID === id ? site.status : undefined;
  const siteRequest = useRef(0);
  const refreshSite = useCallback(() => {
    if (!id) return;
    const seq = ++siteRequest.current;
    staticSites.status(id).then(({ data }) => {
      if (!data || id !== currentDomainIDRef.current || seq !== siteRequest.current) return;
      setSectionError("staticSite");
      setSite({ domainID: id, status: data });
      setDomain(d => d?.id === id && data.document_root ? { ...d, document_root: data.document_root } : d);
    }).catch(() => {
      if (id === currentDomainIDRef.current && seq === siteRequest.current) {
        setSectionErrors(errors => ({ ...errors, staticSite: t("errors.static_site_lookup_failed") }));
      }
    });
  }, [id, t]);
  const eligible = domain?.id === id && (domain?.type === "main" || domain?.type === "addon");
  useEffect(() => { if (eligible) refreshSite(); }, [eligible, refreshSite]);
  const wafRequestRef = useRef(0);
  const phpInfoRequestRef = useRef(0);
  const hotlinkRequestRef = useRef(0);
  const currentWafState = wafState?.domainID === id ? wafState : null;
  const wafMode = currentWafState?.status === "ready" ? currentWafState.mode : undefined;
  // Only a node that reported the capability can serve a mode other than
  // off. Unknown reads as unavailable, matching the API's fail-closed gate.
  const wafAvailable = currentWafState?.status === "ready" && currentWafState.available;
  const savingWaf = id ? savingWafDomains.has(id) : false;
  const phpInfo = phpVersionState && phpVersionState.domainID === id ? phpVersionState.info : null;

  // Subdomain form
  const [subPrefix, setSubPrefix] = useState("");
  const [subDocRoot, setSubDocRoot] = useState("");
  // Redirect form
  const [redirectSource, setRedirectSource] = useState("/");
  const [redirectTarget, setRedirectTarget] = useState("");
  const [redirectStatus, setRedirectStatus] = useState("301");
  const [redirectPreservePath, setRedirectPreservePath] = useState(true);
  // Error page form
  const [errorPageCode, setErrorPageCode] = useState("404");
  const [errorPageContent, setErrorPageContent] = useState("");
  const [errorPageDirty, setErrorPageDirty] = useState(false);
  const [savingErrorPage, setSavingErrorPage] = useState(false);
  const errorPagesDomainRef = useRef<string | null>(null);
  // Directory privacy form
  const [privacyPath, setPrivacyPath] = useState("/private");
  const [privacyRealm, setPrivacyRealm] = useState("Protected Area");
  const [privacyUsername, setPrivacyUsername] = useState("");
  const [privacyPassword, setPrivacyPassword] = useState("");
  // DNS record form. priority is only meaningful for MX/SRV; the
  // backend ignores it for other types.
  const [dnsType, setDnsType] = useState("A");
  const [dnsName, setDnsName] = useState("");
  const [dnsContent, setDnsContent] = useState("");
  // A record the server refused for its content, shown under that field.
  const [dnsContentError, setDnsContentError] = useState("");
  const [dnsTTL, setDnsTTL] = useState(3600);
  const [dnsPriority, setDnsPriority] = useState(10);
  // WordPress installer state (update/uninstall actions still use legacy path per Spec 2)
  const [wpUpdatingPath, setWpUpdatingPath] = useState<string | null>(null);
  const [wpUpdateTarget, setWpUpdateTarget] = useState<WordPressInstallEntry | null>(null);
  const wpUpdateRequest = useRef(0);
  useEffect(() => {
    setWpUpdatingPath(null);
    setWpUpdateTarget(null);
    return () => { wpUpdateRequest.current += 1; };
  }, [id]);
  // installs is the live list of WordPress instances under this
  // domain — empty array means "nothing installed yet".
  const [wpInstalls, setWpInstalls] = useState<WordPressInstallEntry[]>([]);
  // Generic app installer catalog + selected app
  const [installableApps, setInstallableApps] = useState<InstallableApp[]>([]);
  const appName = (slug: string) => installableApps.find((a) => a.slug === slug)?.name ?? slug;
  const [selectedApp, setSelectedApp] = useState<InstallableApp | null>(null);
  // Installed generic apps list
  const [installedApps, setInstalledApps] = useState<InstalledAppEntry[]>([]);
  const [uninstallingAppID, setUninstallingAppID] = useState<string | null>(null);
  const { atLimit, remainingLabel, refresh: refreshQuota, error: quotaError } = useQuota();
  const subdomainsAtLimit = atLimit("subdomains");
  const errorPageBytes = errorPageContentByteLength(errorPageContent);
  // A clamped multibyte paste can stop up to 3 bytes short of the limit.
  const errorPageAtLimit = errorPageBytes > ERROR_PAGE_MAX_CONTENT_BYTES - 4;
  // The API rejects an empty folder, so a blank field sends the suggestion shown as its placeholder.
  const subDocRootDefault = `public_html/${subPrefix.trim() || "blog"}`;

  const loadWAFMode = useCallback((domainID: string) => {
    const request = ++wafRequestRef.current;
    setWafState({ domainID, status: "loading" });
    domainWafApi.get(domainID).then((response) => {
      if (wafRequestRef.current !== request || currentDomainIDRef.current !== domainID) return;
      const mode = response.data?.waf_mode;
      setWafState(isDomainWAFMode(mode)
        ? { domainID, status: "ready", mode, available: response.data?.available === true }
        : { domainID, status: "error" });
    }).catch(() => {
      if (wafRequestRef.current !== request || currentDomainIDRef.current !== domainID) return;
      setWafState({ domainID, status: "error" });
    });
  }, []);

  const loadHotlink = useCallback((domainID: string) => {
    const request = ++hotlinkRequestRef.current;
    setHotlinkLoad({ domainID, status: "loading" });
    hotlinkApi.get(domainID).then((r) => {
      if (hotlinkRequestRef.current !== request || currentDomainIDRef.current !== domainID) return;
      if (!r.data) {
        setHotlinkLoad({ domainID, status: "error", message: "" });
        return;
      }
      setHotlink(r.data);
      setHotlinkHostsText((r.data.allowed_hosts || []).join(", "));
      setHotlinkExtsText((r.data.protected_extensions || []).join(", "));
      setHotlinkLoad({ domainID, status: "ready" });
    }).catch((err: unknown) => {
      if (hotlinkRequestRef.current !== request || currentDomainIDRef.current !== domainID) return;
      setHotlinkLoad({ domainID, status: "error", message: err instanceof Error ? err.message : "" });
    });
  }, []);

  // Unrelated mutations refresh the domain lists. Reloading this editor there
  // would discard drafts or invalidate a newer domain's pending load.
  useEffect(() => {
    if (id) loadHotlink(id);
    return () => { hotlinkRequestRef.current += 1; };
  }, [id, loadHotlink]);

  function setSectionError(section: string, err?: unknown) {
    const message = err === undefined ? "" : err instanceof Error && err.message ? err.message : t("domainDetail.sectionLoadFailed");
    setSectionErrors((current) => (current[section] === message || (!message && !current[section]) ? current : { ...current, [section]: message }));
  }

  // keepOnFailure is false for a reload the customer asked for, which must report its failure.
  function loadSection<T>(section: string, request: Promise<T>, apply: (response: T) => void, keepOnFailure = true) {
    const domainID = id;
    return request.then((response) => {
      if (currentDomainIDRef.current !== domainID) return;
      apply(response);
      loadedSectionsRef.current.add(section);
      setSectionError(section);
    }).catch((err: unknown) => {
      if (currentDomainIDRef.current !== domainID) return;
      // A failed refresh after a change keeps the rows already shown.
      if (keepOnFailure && loadedSectionsRef.current.has(section)) return;
      setSectionError(section, err);
    });
  }

  // A section that could not be read has no count: "(0)" would say it is empty.
  function tabCount(section: string, count: number) {
    return sectionErrors[section] ? "" : ` (${count})`;
  }

  function sectionError(section: string, retry: () => void = fetchData) {
    return sectionErrors[section] ? <ErrorBanner message={sectionErrors[section]} onRetry={retry} /> : null;
  }

  function loadErrorLog(asked = false) {
    if (!id) return;
    setErrorLogLoading(true);
    void loadSection("errorLog", domainLogsApi.errors(id, 100), (r) => setErrorLogLines(r.data?.lines || []), !asked)
      .finally(() => setErrorLogLoading(false));
  }

  function loadStaticZone(domainID: string, hasZone: boolean) {
    setStaticZone(hasZone);
    if (!hasZone) {
      setDnsRecords([]);
      setSectionError("dns");
      return;
    }
    const records = dnsApi.listRecords(domainID).then((r) => r.data || []).catch((err: unknown) => {
      // The zone was removed after the page asked about it.
      if (apiErrorCode(err) === "dns_not_enabled") return null;
      throw err;
    });
    void loadSection("dns", records, (found) => {
      setDnsRecords(found ?? []);
      setStaticZone(found !== null);
    });
  }

  function fetchData() {
    if (!id) return;
    const domainID = id;
    if (errorPagesDomainRef.current !== domainID) {
      errorPagesDomainRef.current = domainID;
      loadedSectionsRef.current = new Set();
      setDocRootOpen(false);
      setAliasTarget("");
      setSite(undefined);
      setStaticZone(false);
      setSectionErrors({});
      setErrorPagesList([]);
      setErrorPageContent("");
      setErrorPageDirty(false);
    }
    setLoadError("");
    domainsApi.get(id).then((r) => {
      if (currentDomainIDRef.current !== domainID) return;
      if (r.data) {
        setDomain(r.data.domain);
        setSubs(r.data.subdomains || []);
        setEmails(r.data.emails || []);
        setForwarders(r.data.forwarders || []);
        setRedirects(r.data.redirects || []);
        setDnsSupported(r.data.dns_supported);
        if (staticAccount) loadStaticZone(domainID, r.data.has_dns_zone);
      }
      setLoading(false);
    }).catch((err: unknown) => {
      if (currentDomainIDRef.current !== domainID) return;
      setLoadError(err instanceof Error && err.message ? err.message : t("domainDetail.loadFailed"));
      setLoading(false);
    });
    void loadSection("protectedDirs", protectedDirectoriesApi.list(id), (r) => setProtectedDirs(r.data || []));
    void loadSection("errorPages", errorPagesApi.list(id), (r) => {
      if (errorPagesDomainRef.current === domainID) {
        setErrorPagesList(r.data || []);
      }
    });
    void loadSection("ipRules", ipRulesApi.list(id), (r) => setIpRulesList(r.data || []));
    loadWAFMode(domainID);
    loadErrorLog();
    if (staticAccount) return;
    void loadSection("dns", dnsApi.listRecords(id), (r) => setDnsRecords(r.data || []));
    void loadSection("directoryIndex", directoryIndexApi.get(id), (r) => setDirectoryIndexMode(r.data?.mode || "default"));
    const phpInfoRequest = ++phpInfoRequestRef.current;
    domainPhpVersionApi.get(id).then((r) => {
      if (phpInfoRequestRef.current !== phpInfoRequest || currentDomainIDRef.current !== domainID) return;
      setPhpVersionState(r.data ? { domainID, info: r.data } : null);
      loadedSectionsRef.current.add("phpVersion");
      setSectionError("phpVersion");
    }).catch((err: unknown) => {
      if (phpInfoRequestRef.current !== phpInfoRequest || currentDomainIDRef.current !== domainID) return;
      // A failed refresh keeps the selector already shown.
      if (!loadedSectionsRef.current.has("phpVersion")) setSectionError("phpVersion", err);
    });
    void loadSection("directoryIndexRules", directoryIndexRulesApi.list(id), (r) => setDirectoryIndexRulesList(sortDirectoryIndexRules(r.data || [])));
    // Pull WP install state so the Apps tab shows the post-install
    // panel (links to admin / site) when a previous install exists.
    void loadSection("wordpress", apps_installer.wordPressStatus(id), (r) => setWpInstalls(r.data?.installs || []));
    // Fetch the generic app catalog for the install picker.
    void loadSection("appCatalog", apps_installer.listInstallableApps(), (r) => setInstallableApps(r.data?.apps ?? []));
    // Fetch the list of already-installed generic apps.
    void loadSection("installedApps", apps_installer.listInstalledApps(id), (r) => setInstalledApps(r.data?.apps ?? []));
  }

  useEffect(fetchData, [id]);

  useEffect(() => {
    setAnalytics(null);
    setAnalyticsLoadedFor(null);
    setAnalyticsError(false);
    setAnalyticsLoading(false);
  }, [id]);

  // Analytics is loaded lazily when its tab is first opened because it
  // triggers an agent round trip to parse the access log.
  const loadAnalytics = useCallback((domainID: string) => {
    setAnalyticsLoading(true);
    setAnalyticsError(false);
    analyticsApi
      .get(domainID)
      .then((r) => {
        if (currentDomainIDRef.current !== domainID) return;
        setAnalytics(r.data ?? null);
        setAnalyticsLoadedFor(domainID);
      })
      .catch(() => {
        if (currentDomainIDRef.current !== domainID) return;
        setAnalytics(null);
        setAnalyticsLoadedFor(domainID);
        setAnalyticsError(true);
      })
      .finally(() => {
        if (currentDomainIDRef.current === domainID) {
          setAnalyticsLoading(false);
        }
      });
  }, []);

  useEffect(() => {
    if ((activeTab === "analytics" || (staticAccount && activeTab === "logs")) && id && analyticsLoadedFor !== id && !analyticsLoading) {
      loadAnalytics(id);
    }
  }, [staticAccount, activeTab, analyticsLoadedFor, analyticsLoading, id, loadAnalytics]);

  useEffect(() => {
    if (errorPageDirty) return;
    setErrorPageContent(errorPageForCode(errorPagesList, errorPageCode)?.content_html || "");
  }, [errorPageCode, errorPageDirty, errorPagesList]);

  async function addSubdomain(e: React.FormEvent) {
    e.preventDefault();
    if (!id || !subPrefix || submittingForm) return;
    setSubmittingForm("subdomain");
    try {
      await subdomainsApi.add(id, { prefix: subPrefix, document_root: subDocRoot.trim() || subDocRootDefault });
      toast.success(t("domainDetail.subdomainAdded"));
      setSubPrefix("");
      setSubDocRoot("");
      fetchData();
      refreshQuota();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t("domainDetail.subdomainAddFailed"));
    } finally {
      setSubmittingForm(null);
    }
  }

  function openDocRootEditor() {
    setDocRootValue(domain?.document_root || "public_html");
    setAliasTarget(domain?.alias_target_domain_id || "");
    setAliasTargets([]);
    if (domain?.type === "parked") {
      domainsApi.list().then(({ data }) => {
        if (domain.id === currentDomainIDRef.current) setAliasTargets((data ?? []).filter(d => d.type !== "parked"));
      }).catch(() => toast.error(t("errors.domains_list_failed")));
    }
    setDocRootOpen(true);
  }

  async function saveDocRoot() {
    if (!id) return;
    setSavingDocRoot(true);
    try {
      const r = domain?.type === "parked" && aliasTarget
        ? await domainsApi.follow(id, aliasTarget)
        : await domainsApi.updateDocumentRoot(id, docRootValue);
      if (id !== currentDomainIDRef.current) return;
      if (r.data) setDomain(r.data);
      toast.success(t("domainDetail.documentRootSaved"));
      setDocRootOpen(false);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t("domainDetail.documentRootSaveFailed"));
    } finally {
      setSavingDocRoot(false);
    }
  }

  async function confirmDelete() {
    if (!deleteTarget || !id || deleting) return;
    setDeleting(true);
    try {
      // These four toast and update their own list. False means the delete failed, so the dialog stays open.
      const own = deleteTarget.type === "protected_dir" ? deleteProtectedDirectory(deleteTarget.id)
        : deleteTarget.type === "error_page" ? deleteErrorPage(Number(deleteTarget.id))
        : deleteTarget.type === "ip_rule" ? deleteIPRule(deleteTarget.id)
        : deleteTarget.type === "dir_index_rule" ? deleteDirectoryIndexRule(deleteTarget.id)
        : null;
      if (own) {
        if (await own) setDeleteTarget(null);
        return;
      }
      let done = t("domainDetail.deletedSuccessfully");
      if (deleteTarget.type === "subdomain") await subdomainsApi.remove(deleteTarget.id);
      else if (deleteTarget.type === "redirect") await domainRedirectsApi.delete(deleteTarget.id);
      else if (deleteTarget.type === "dns_record") await dnsApi.deleteRecord(id, deleteTarget.id);
      else if (deleteTarget.type === "wp_install") {
        // For WP, deleteTarget.id carries the install path so the
        // panel handler can disambiguate root vs sub-path installs
        // on the same domain. Empty path is the domain root.
        const res = deleteTarget.keepFiles
          ? await apps_installer.uninstallWordPress(id, { path: deleteTarget.id }, { keepFiles: true })
          : await apps_installer.uninstallWordPress(id, { path: deleteTarget.id });
        if (res?.data?.files === "kept") done = t("domainDetail.uninstallAppFilesKept");
        else if (res?.data?.files === "partial") done = t("wpInstall.uninstalledFilesPartial");
      } else if (deleteTarget.type === "app_install") {
        setUninstallingAppID(deleteTarget.id);
        try {
          const res = deleteTarget.keepFiles
            ? await apps_installer.uninstallApp(id, deleteTarget.id, { keepFiles: true })
            : await apps_installer.uninstallApp(id, deleteTarget.id);
          if (res.data?.files === "kept") done = t("domainDetail.uninstallAppFilesKept");
        } finally {
          setUninstallingAppID(null);
        }
      }
      toast.success(done);
      setDeleteTarget(null);
      fetchData();
      refreshQuota();
    } catch (err) {
      const code = apiErrorCode(err)?.split(":")[0]; // a detail of the server can follow
      if (!deleteTarget.keepFiles && code && Object.hasOwn(keepFilesReasonKeys, code)) {
        // The choice to keep the files is offered only now, so it cannot be
        // picked by mistake for an app the panel can remove.
        // The page may have moved to another domain meanwhile.
        setDeleteTarget((current) => (current === deleteTarget ? { ...deleteTarget, keepFiles: code as KeepFilesReason, blockedBy: folderBlocker(err) } : current));
        return;
      }
      // The folder is free by now: start again from the normal uninstall.
      if (code === "app_keep_files_not_needed") setDeleteTarget(null);
      // Another tab, or an earlier try whose answer was lost, was faster.
      if (code === "wordpress_install_not_found") {
        setDeleteTarget(null);
        fetchData();
      }
      const user = code === "wordpress_database_in_use" ? folderBlocker(err) : undefined;
      // An app can start to use the database while the server removes the files.
      const filesGone = (err as { data?: { files?: string } } | null)?.data?.files === "wiped";
      toast.error(user ? t(filesGone ? "wpInstall.databaseInUseFilesGone" : "wpInstall.databaseInUse", { app: appName(user.app ?? ""), name: user.name }) : err instanceof Error ? err.message : t("domainDetail.deleteFailed"));
    } finally {
      setDeleting(false);
    }
  }

  async function updateWordPress(path: string) {
    if (!id) return;
    const request = ++wpUpdateRequest.current;
    const current = () => request === wpUpdateRequest.current && currentDomainIDRef.current === id;
    setWpUpdatingPath(path);
    try {
      let res = await apps_installer.updateWordPress(id, { path, background: true });
      while (current() && res.data?.pending) {
        await new Promise((resolve) => setTimeout(resolve, 5000));
        // Polling a completed backup starts the update.
        if (!current()) return;
        res = await apps_installer.updateWordPress(id, { path, backup_id: res.data.backup_id });
      }
      if (!current()) return;
      toast.success(t("wpInstall.updated"));
      setWpUpdateTarget(null);
      // The update is done; a failed read of the list must not look like a failed update.
      void loadSection("wordpress", apps_installer.wordPressStatus(id), (r) => setWpInstalls(r.data?.installs || []));
    } catch (err) {
      if (current()) toast.error(err instanceof Error ? err.message : t("wpInstall.updateFailed"));
    } finally {
      if (current()) setWpUpdatingPath(null);
    }
  }

  async function addRedirect(e: React.FormEvent) {
    e.preventDefault();
    if (!id || !redirectTarget || submittingForm) return;
    setSubmittingForm("redirect");
    try {
      await domainRedirectsApi.create(id, {
        source_path: redirectSource || "/",
        target_url: redirectTarget,
        status_code: Number(redirectStatus),
        preserve_path: redirectPreservePath,
      });
      toast.success(t("domainDetail.redirectCreated"));
      setRedirectSource("/");
      setRedirectTarget("");
      setRedirectStatus("301");
      setRedirectPreservePath(true);
      fetchData();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t("domainDetail.redirectCreateFailed"));
    } finally {
      setSubmittingForm(null);
    }
  }

  async function addDnsRecord(e: React.FormEvent) {
    e.preventDefault();
    if (!id || !dnsName || !dnsContent || submittingForm) return;
    setSubmittingForm("dns");
    setDnsContentError("");
    try {
      const payload: { type: string; name: string; content: string; ttl: number; priority?: number } = {
        type: dnsType, name: dnsName, content: dnsContent, ttl: dnsTTL,
      };
      if (dnsType === "MX" || dnsType === "SRV") payload.priority = dnsPriority;
      await dnsApi.createRecord(id, payload);
      toast.success(t("domainDetail.dnsRecordAdded"));
      setDnsName("");
      setDnsContent("");
      setDnsPriority(10);
      fetchData();
    } catch (err) {
      if (err instanceof ApiError && err.code === "invalid_caa_record") {
        setDnsContentError(err.message);
        return;
      }
      toast.error(err instanceof Error ? err.message : t("domainDetail.dnsRecordAddFailed"));
    } finally {
      setSubmittingForm(null);
    }
  }

  async function updatePHPVersion(value: string) {
    // The Select cannot carry an empty item value. Prefix real versions so
    // an operator-defined version named "inherit" cannot collide with the
    // value used to clear the override.
    const version = value === "inherit" ? "" : value.slice("version:".length);
    const domainID = id;
    if (!domainID || domain?.id !== domainID || !phpInfo || version === phpInfo.php_version) return;
    setSavingPhpVersionDomains((current) => new Set(current).add(domainID));
    try {
      const response = await domainPhpVersionApi.set(domainID, version);
      const savedVersion = response.data?.php_version ?? version;
      if (currentDomainIDRef.current === domainID) {
        // A completed write is newer than any GET that was already in
        // flight for this selector.
        phpInfoRequestRef.current += 1;
        setDomain((current) => current?.id === domainID
          ? { ...current, php_version: savedVersion }
          : current);
        setPhpVersionState((current) => current?.domainID === domainID
          ? { domainID, info: { ...current.info, php_version: savedVersion } }
          : current);
      }
      toast.success(t("domainDetail.phpVersionSaved"));
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t("domainDetail.phpVersionSaveFailed"));
    } finally {
      setSavingPhpVersionDomains((current) => {
        if (!current.has(domainID)) return current;
        const next = new Set(current);
        next.delete(domainID);
        return next;
      });
    }
  }

  async function addProtectedDirectory(e: React.FormEvent) {
    e.preventDefault();
    if (!id || !privacyPath || !privacyUsername || !privacyPassword || submittingForm) return;
    setSubmittingForm("privacy");
    try {
      await protectedDirectoriesApi.create(id, {
        path: privacyPath,
        realm: privacyRealm,
        users: [{ username: privacyUsername, password: privacyPassword }],
      });
      toast.success(t("domainDetail.privacySaved"));
      setPrivacyUsername("");
      setPrivacyPassword("");
      fetchData();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t("domainDetail.privacySaveFailed"));
    } finally {
      setSubmittingForm(null);
    }
  }

  async function deleteProtectedDirectory(dirID: string): Promise<boolean> {
    try {
      await protectedDirectoriesApi.delete(dirID);
      toast.success(t("domainDetail.privacyRemoved"));
      fetchData();
      return true;
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t("domainDetail.privacyRemoveFailed"));
      return false;
    }
  }

  async function saveErrorPage(e: React.FormEvent) {
    e.preventDefault();
    const content = clampErrorPageContent(errorPageContent);
    if (!id || !content.trim()) return;
    setSavingErrorPage(true);
    try {
      const response = await errorPagesApi.set(id, Number(errorPageCode), content);
      const savedPage = response.data;
      if (savedPage) {
        setErrorPagesList((pages) => upsertErrorPage(pages, savedPage));
        setErrorPageContent(savedPage.content_html);
      } else {
        setErrorPageContent(content);
      }
      setErrorPageDirty(false);
      toast.success(t("domainDetail.errorPageSaved"));
      fetchData();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t("domainDetail.errorPageSaveFailed"));
    } finally {
      setSavingErrorPage(false);
    }
  }

  async function deleteErrorPage(code: number): Promise<boolean> {
    if (!id) return false;
    try {
      await errorPagesApi.delete(id, code);
      setErrorPagesList((pages) => pages.filter((page) => page.status_code !== code));
      if (errorPageCode === String(code)) {
        setErrorPageContent("");
        setErrorPageDirty(false);
      }
      toast.success(t("domainDetail.errorPageDeleted"));
      fetchData();
      return true;
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t("domainDetail.errorPageDeleteFailed"));
      return false;
    }
  }

  function parseCommaList(text: string): string[] {
    return text
      .split(/[\s,]+/)
      .map((s) => s.trim())
      .filter((s) => s.length > 0);
  }

  async function saveHotlink(e: React.FormEvent) {
    e.preventDefault();
    if (!id || hotlinkView?.status !== "ready" || savingHotlink) return;
    const domainID = id;
    const request = hotlinkRequestRef.current;
    setSavingHotlinkDomains((current) => new Set(current).add(domainID));
    try {
      const payload: DomainHotlinkProtection = {
        enabled: hotlink.enabled,
        allowed_hosts: parseCommaList(hotlinkHostsText),
        protected_extensions: parseCommaList(hotlinkExtsText),
        allow_empty_referer: hotlink.allow_empty_referer,
        redirect_url: hotlink.redirect_url.trim(),
      };
      const res = await hotlinkApi.set(domainID, payload);
      // A later route visit owns its own policy, even on the same domain.
      if (currentDomainIDRef.current === domainID && hotlinkRequestRef.current === request) {
        const saved = res.data ?? payload;
        setHotlink(saved);
        setHotlinkHostsText((saved.allowed_hosts || []).join(", "));
        setHotlinkExtsText((saved.protected_extensions || []).join(", "));
      }
      toast.success(t("domainDetail.hotlinkSaved"));
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t("domainDetail.saveFailed"));
    } finally {
      setSavingHotlinkDomains((current) => {
        const next = new Set(current);
        next.delete(domainID);
        return next;
      });
    }
  }

  async function addIPRule(e: React.FormEvent) {
    e.preventDefault();
    if (!id || !newRuleCidr.trim() || submittingForm) return;
    setSubmittingForm("ipRule");
    try {
      const res = await ipRulesApi.create(id, { cidr: newRuleCidr.trim(), action: newRuleAction as "allow" | "deny" });
      const created = res.data;
      if (created) setIpRulesList((rules) => [...rules, created]);
      setNewRuleCidr("");
      toast.success(t("domainDetail.ipRuleAdded"));
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t("domainDetail.saveFailed"));
    } finally {
      setSubmittingForm(null);
    }
  }

  async function deleteIPRule(ruleID: string): Promise<boolean> {
    try {
      await ipRulesApi.delete(ruleID);
      setIpRulesList((rules) => rules.filter((r) => r.id !== ruleID));
      toast.success(t("domainDetail.ipRuleDeleted"));
      return true;
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t("domainDetail.deleteFailed"));
      return false;
    }
  }

  async function saveDirectoryIndex(mode: string) {
    if (!id) return;
    setSavingDirectoryIndex(true);
    try {
      const res = await directoryIndexApi.set(id, mode);
      setDirectoryIndexMode(res.data?.mode || mode);
      toast.success(t("domainDetail.directoryIndexSaved"));
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t("domainDetail.saveFailed"));
    } finally {
      setSavingDirectoryIndex(false);
    }
  }

  async function saveWAFMode(mode: DomainWAFMode) {
    const domainID = id;
    if (
      !domainID
      || currentWafState?.status !== "ready"
      || currentWafState.mode === mode
      || savingWaf
      || (mode !== "off" && !currentWafState.available)
    ) return;
    const wafRequest = wafRequestRef.current;
    setSavingWafDomains((current) => new Set(current).add(domainID));
    try {
      const res = await domainWafApi.set(domainID, mode);
      if (currentDomainIDRef.current === domainID && wafRequestRef.current === wafRequest) {
        // A completed write is newer than any GET that was already in
        // flight for this selector. A GET started after this save belongs
        // to a newer route visit and must win, including an away/back visit
        // to the same domain.
        wafRequestRef.current += 1;
        const confirmedMode = res.data?.waf_mode;
        setWafState({
          domainID,
          status: "ready",
          mode: isDomainWAFMode(confirmedMode) ? confirmedMode : mode,
          available: currentWafState.available,
        });
      }
      toast.success(t("domainDetail.wafSaved"));
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t("domainDetail.saveFailed"));
      if (currentDomainIDRef.current === domainID && wafRequestRef.current === wafRequest) {
        loadWAFMode(domainID);
      }
    } finally {
      setSavingWafDomains((current) => {
        if (!current.has(domainID)) return current;
        const next = new Set(current);
        next.delete(domainID);
        return next;
      });
    }
  }

  async function addDirectoryIndexRule(e: React.FormEvent) {
    e.preventDefault();
    if (!id || !newDirRulePath.trim() || submittingForm) return;
    setSubmittingForm("dirRule");
    try {
      const res = await directoryIndexRulesApi.create(id, {
        path: newDirRulePath.trim(),
        mode: newDirRuleMode as "enabled" | "disabled",
      });
      const created = res.data;
      if (created) setDirectoryIndexRulesList((rules) => sortDirectoryIndexRules([...rules, created]));
      setNewDirRulePath("");
      toast.success(t("domainDetail.dirIndexRuleAdded"));
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t("domainDetail.saveFailed"));
    } finally {
      setSubmittingForm(null);
    }
  }

  async function deleteDirectoryIndexRule(ruleID: string): Promise<boolean> {
    try {
      await directoryIndexRulesApi.delete(ruleID);
      setDirectoryIndexRulesList((rules) => rules.filter((r) => r.id !== ruleID));
      toast.success(t("domainDetail.dirIndexRuleDeleted"));
      return true;
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t("domainDetail.deleteFailed"));
      return false;
    }
  }

  async function downloadAccessLog() {
    if (!id) return;
    try {
      const res = await domainLogsApi.downloadAccess(id);
      const url = URL.createObjectURL(res.blob);
      const anchor = document.createElement("a");
      anchor.href = url;
      anchor.download = res.filename || `${domain?.name || "domain"}-access.log`;
      document.body.appendChild(anchor);
      anchor.click();
      anchor.remove();
      URL.revokeObjectURL(url);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t("domainDetail.accessLogFailed"));
    }
  }

  function selectErrorPageCode(code: string) {
    setErrorPageCode(code);
    setErrorPageContent(errorPageForCode(errorPagesList, code)?.content_html || "");
    setErrorPageDirty(false);
  }

  function updateErrorPageContent(content: string) {
    setErrorPageContent(clampErrorPageContent(content));
    setErrorPageDirty(true);
  }

  // The previous domain's forms would send their change to the new domain, so wait for the new one.
  if (loading || (domain && domain.id !== id && !loadError)) return <PageLoader />;
  const backButton = (
    <IconButton size="icon-sm" tooltip={t("common.back")} onClick={() => navigate("/domains")}>
      <ArrowLeft className="h-4 w-4" />
    </IconButton>
  );
  // A failed refresh keeps the loaded page; only a domain that never loaded shows the error.
  if (!domain || (loadError && domain.id !== id)) {
    return (
      <div>
        <div className="mb-4">{backButton}</div>
        {loadError
          ? <ErrorBanner message={loadError} onRetry={() => { setLoading(true); fetchData(); }} />
          : <div className="text-muted-foreground">{t("domainDetail.domainNotFound")}</div>}
      </div>
    );
  }

  const privacyContent = (
    <>
      <form onSubmit={addProtectedDirectory} className="flex items-end flex-wrap gap-2 mb-4">
        <div className="space-y-1">
          <Label htmlFor="privacy-path" className="text-xs">{t("domainDetail.path")}</Label>
          <Input id="privacy-path" value={privacyPath} onChange={(e) => setPrivacyPath(e.target.value)} placeholder="/private" className="w-40" />
        </div>
        <div className="space-y-1">
          <Label htmlFor="privacy-realm" className="text-xs">{t("domainDetail.privacyRealm")}</Label>
          <Input id="privacy-realm" value={privacyRealm} onChange={(e) => setPrivacyRealm(e.target.value)} className="w-44" />
        </div>
        <div className="space-y-1">
          <Label htmlFor="privacy-username" className="text-xs">{t("common.username")}</Label>
          <Input id="privacy-username" value={privacyUsername} onChange={(e) => setPrivacyUsername(e.target.value)} className="w-36" />
        </div>
        <div className="space-y-1">
          <Label htmlFor="privacy-password" className="text-xs">{t("common.password")}</Label>
          <Input id="privacy-password" type="password" autoComplete="new-password" value={privacyPassword} onChange={(e) => setPrivacyPassword(e.target.value)} className="w-36" />
        </div>
        <Button size="sm" type="submit" disabled={!privacyPath || !privacyUsername || !privacyPassword || submittingForm !== null}>
          <Lock className="h-3.5 w-3.5 mr-1" />{submittingForm === "privacy" ? t("common.saving") : t("domainDetail.privacyProtect")}
        </Button>
      </form>
      {sectionError("protectedDirs") ?? (
      <Table>
        <TableHeader><TableRow><TableHead>{t("domainDetail.path")}</TableHead><TableHead>{t("domainDetail.privacyRealm")}</TableHead><TableHead>{t("domainDetail.privacyUsers")}</TableHead><TableHead className="w-16">{t("common.actions")}</TableHead></TableRow></TableHeader>
        <TableBody>
          {protectedDirs.map((row) => (
            <TableRow key={row.id}>
              <TableCell className="text-xs">
                <span className="font-mono">{row.path}</span>
                {row.not_applied && <p className="text-destructive">{t("domainDetail.protectedDirNotApplied")}</p>}
              </TableCell>
              <TableCell>{row.realm}</TableCell>
              <TableCell>{row.users?.map((u) => u.username).join(", ") || NO_VALUE}</TableCell>
              <TableCell>
                <IconButton tooltip={t("common.delete")} onClick={() => setDeleteTarget({ type: "protected_dir", id: row.id, label: row.path })}>
                  <Trash2 className="h-3.5 w-3.5" />
                </IconButton>
              </TableCell>
            </TableRow>
          ))}
          {protectedDirs.length === 0 && <TableRow><TableCell colSpan={4} className="text-center text-muted-foreground">{t("domainDetail.noProtectedDirs")}</TableCell></TableRow>}
        </TableBody>
      </Table>
      )}
    </>
  );

  const errorPagesContent = (
    <>
      <p className="text-xs text-muted-foreground mb-3">{t("domainDetail.errorPageHint")}</p>
      <form onSubmit={saveErrorPage} className="flex items-end flex-wrap gap-2 mb-4">
        <div className="space-y-1">
          <Label htmlFor="error-page-code" className="text-xs">{t("domainDetail.errorPageCode")}</Label>
          <Select value={errorPageCode} onValueChange={selectErrorPageCode}>
            <SelectTrigger id="error-page-code" className="w-24"><SelectValue /></SelectTrigger>
            <SelectContent>
              <SelectItem value="403">403</SelectItem>
              <SelectItem value="404">404</SelectItem>
              <SelectItem value="500">500</SelectItem>
            </SelectContent>
          </Select>
        </div>
        <div className="space-y-1 flex-1 min-w-72">
          <Label htmlFor="error-page-content" className="text-xs">{t("domainDetail.errorPageContent")}</Label>
          <Textarea
            id="error-page-content"
            value={errorPageContent}
            onChange={(e) => updateErrorPageContent(e.target.value)}
            placeholder={t("domainDetail.errorPagePlaceholder")}
            className="font-mono text-xs min-h-24"
            maxLength={ERROR_PAGE_MAX_CONTENT_BYTES}
            aria-describedby="error-page-size"
          />
          <p id="error-page-size" className={`text-xs ${errorPageAtLimit ? "text-destructive" : "text-muted-foreground"}`}>
            {t("domainDetail.errorPageSize", { used: formatBytes(errorPageBytes), max: formatBytes(ERROR_PAGE_MAX_CONTENT_BYTES) })}
            {errorPageAtLimit && ` ${t("domainDetail.errorPageLimitReached")}`}
          </p>
        </div>
        <Button size="sm" type="submit" disabled={!errorPageContent.trim() || savingErrorPage}>
          <FileText className="h-3.5 w-3.5 mr-1" />{t("common.save")}
        </Button>
      </form>
      {sectionError("errorPages") ?? (
      <Table>
        <TableHeader><TableRow><TableHead className="w-24">{t("domainDetail.errorPageCode")}</TableHead><TableHead>{t("domainDetail.errorPageContent")}</TableHead><TableHead className="w-16">{t("domainDetail.actions")}</TableHead></TableRow></TableHeader>
        <TableBody>
          {errorPagesList.map((page) => (
            <TableRow key={page.id}>
              <TableCell>{page.status_code}</TableCell>
              <TableCell className="font-mono text-xs text-muted-foreground truncate max-w-md">{page.content_html.slice(0, 120)}</TableCell>
              <TableCell>
                <IconButton tooltip={t("common.delete")} onClick={() => setDeleteTarget({ type: "error_page", id: String(page.status_code), label: t("domainDetail.errorPageDeleteLabel", { code: page.status_code }) })}>
                  <Trash2 className="h-3.5 w-3.5" />
                </IconButton>
              </TableCell>
            </TableRow>
          ))}
          {errorPagesList.length === 0 && <TableRow><TableCell colSpan={3} className="text-center text-muted-foreground">{t("domainDetail.noErrorPages")}</TableCell></TableRow>}
        </TableBody>
      </Table>
      )}
    </>
  );

  const analyticsContent = (
    <>
      <div className="flex items-center justify-between">
        <p className="text-xs text-muted-foreground">
          {t("domainDetail.analyticsHint")}
          {analytics?.truncated && ` ${t("domainDetail.analyticsTruncated")}`}
        </p>
        <Button size="sm" variant="outline" disabled={analyticsLoading || !id} onClick={() => { if (id) loadAnalytics(id); }}>
          <RefreshCw className="h-3.5 w-3.5 mr-1" />{t("common.refresh")}
        </Button>
      </div>
      {analyticsLoading && <PageLoader />}
      {!analyticsLoading && analyticsError && id && (
        <ErrorBanner message={t("domainDetail.sectionLoadFailed")} onRetry={() => loadAnalytics(id)} />
      )}
      {!analyticsLoading && analytics && !analytics.log_present && (
        <p className="text-sm text-muted-foreground">{t("domainDetail.analyticsNoLog")}</p>
      )}
      {!analyticsLoading && analytics && analytics.log_present && (
        <>
          <div className="grid grid-cols-2 md:grid-cols-3 gap-3">
            <Card><CardContent className="pt-4"><div className="text-2xl font-semibold">{formatCount(analytics.unique_visitors)}</div><div className="text-xs text-muted-foreground">{t("domainDetail.analyticsVisitors")}</div></CardContent></Card>
            <Card><CardContent className="pt-4"><div className="text-2xl font-semibold">{formatCount(analytics.total_requests)}</div><div className="text-xs text-muted-foreground">{t("domainDetail.analyticsRequests")}</div></CardContent></Card>
            <Card><CardContent className="pt-4"><div className="text-2xl font-semibold">{formatBytes(analytics.total_bytes)}</div><div className="text-xs text-muted-foreground">{t("domainDetail.analyticsBandwidth")}</div></CardContent></Card>
          </div>

          <div className="grid grid-cols-1 lg:grid-cols-2 gap-4">
            <div>
              <h3 className="text-sm font-medium mb-2">{t("domainDetail.analyticsTopPages")}</h3>
              <Table>
                <TableHeader><TableRow><TableHead>{t("domainDetail.path")}</TableHead><TableHead className="w-24 text-right">{t("domainDetail.analyticsRequests")}</TableHead></TableRow></TableHeader>
                <TableBody>
                  {analytics.top_paths.map((p) => (
                    <TableRow key={p.key}><TableCell className="font-mono text-xs break-all">{p.key}</TableCell><TableCell className="text-right">{formatCount(p.count)}</TableCell></TableRow>
                  ))}
                  {analytics.top_paths.length === 0 && <TableRow><TableCell colSpan={2} className="text-center text-muted-foreground">{t("domainDetail.analyticsNoData")}</TableCell></TableRow>}
                </TableBody>
              </Table>
            </div>
            <div>
              <h3 className="text-sm font-medium mb-2">{t("domainDetail.analyticsTopReferrers")}</h3>
              <Table>
                <TableHeader><TableRow><TableHead>{t("domainDetail.analyticsReferrer")}</TableHead><TableHead className="w-24 text-right">{t("domainDetail.analyticsRequests")}</TableHead></TableRow></TableHeader>
                <TableBody>
                  {analytics.top_referrers.map((r) => (
                    <TableRow key={r.key}><TableCell className="font-mono text-xs break-all">{r.key}</TableCell><TableCell className="text-right">{formatCount(r.count)}</TableCell></TableRow>
                  ))}
                  {analytics.top_referrers.length === 0 && <TableRow><TableCell colSpan={2} className="text-center text-muted-foreground">{t("domainDetail.analyticsNoData")}</TableCell></TableRow>}
                </TableBody>
              </Table>
            </div>
          </div>

          <div>
            <h3 className="text-sm font-medium mb-2">{t("domainDetail.analyticsStatus")}</h3>
            <div className="flex flex-wrap gap-2">
              {analytics.status_classes.map((c) => (
                <Badge key={c.key} variant={c.key === "2xx" ? "secondary" : c.key === "5xx" ? "destructive" : "outline"}>
                  {c.key}: {formatCount(c.count)}
                </Badge>
              ))}
              {analytics.status_classes.length === 0 && <span className="text-sm text-muted-foreground">{t("domainDetail.analyticsNoData")}</span>}
            </div>
          </div>

          {analytics.per_day.length > 0 && (
            <div>
              <h3 className="text-sm font-medium mb-2">{t("domainDetail.analyticsByDay")}</h3>
              <Table>
                <TableHeader><TableRow><TableHead>{t("domainDetail.analyticsDay")}</TableHead><TableHead className="w-28 text-right">{t("domainDetail.analyticsRequests")}</TableHead><TableHead className="w-32 text-right">{t("domainDetail.analyticsBandwidth")}</TableHead></TableRow></TableHeader>
                <TableBody>
                  {analytics.per_day.map((d) => (
                    <TableRow key={d.day}><TableCell className="text-xs">{formatDay(d.day)}</TableCell><TableCell className="text-right">{formatCount(d.requests)}</TableCell><TableCell className="text-right">{formatBytes(d.bytes)}</TableCell></TableRow>
                  ))}
                </TableBody>
              </Table>
            </div>
          )}
        </>
      )}
    </>
  );

  return (
    <div>
      <div className="flex items-center gap-2 mb-4">
        {backButton}
        <h2 className="text-2xl font-bold break-all">{domain.name}</h2>
        <StatusBadge status={domain.status} />
      </div>

      <Card className="mb-6">
        <CardHeader><CardTitle>{t("domainDetail.domainInfo")}</CardTitle></CardHeader>
        <CardContent className="text-sm space-y-1">
          <div><span className="text-muted-foreground w-28 inline-block">{t("domainDetail.type")}</span> {domainTypeLabel(domain.type)}</div>
          <div className="flex items-center gap-2">
            <span className="text-muted-foreground w-28 inline-block">{t("domainDetail.documentRoot")}</span>
            <span className="min-w-0 break-all">{domain.document_root || NO_VALUE}</span>
            {!staticAccount && !staticStatus?.enabled && <IconButton tooltip={t("domainDetail.editDocumentRoot")} onClick={openDocRootEditor}>
              <Pencil className="h-3.5 w-3.5" />
            </IconButton>}
          </div>
          {domain.id === id && phpInfo?.runtime_name === "php" && (
            <div className="flex items-center gap-2">
              <span className="text-muted-foreground w-28 inline-block">{t("domainDetail.phpVersion")}</span>
              <Select value={phpInfo.php_version ? `version:${phpInfo.php_version}` : "inherit"} onValueChange={updatePHPVersion} disabled={savingPhpVersionDomains.has(domain.id)}>
                <SelectTrigger className="h-8 w-40" aria-label={t("domainDetail.phpVersion")}>
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="inherit">{t("domainDetail.phpVersionInherit", { version: phpInfo.default_version })}</SelectItem>
                  {phpInfo.php_version && !phpInfo.choices.includes(phpInfo.php_version) && (
                    <SelectItem value={`version:${phpInfo.php_version}`} disabled>
                      {t("domainDetail.phpVersionUnavailable", { value: phpInfo.php_version })}
                    </SelectItem>
                  )}
                  {phpInfo.choices.filter((v) => v !== "").map((v) => (
                    <SelectItem key={v} value={`version:${v}`}>{v}</SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>
          )}
          {sectionError("phpVersion")}
          <div><span className="text-muted-foreground w-28 inline-block">{t("domainDetail.ssl")}</span> {domain.ssl_enabled ? t("common.enabled") : t("common.disabled")}{domain.ssl_mode === "custom" && <Badge variant="secondary" className="ml-2">{t("domainDetail.sslCustomBadge")}</Badge>}</div>
          {domain.ssl_enabled && domain.ssl_issuer && (
            <div><span className="text-muted-foreground w-28 inline-block">{t("domainDetail.sslIssuer")}</span> {domain.ssl_issuer}</div>
          )}
          {domain.ssl_enabled && domain.ssl_expires_at && (
            <div><span className="text-muted-foreground w-28 inline-block">{t("domainDetail.sslExpires")}</span> {formatDate(domain.ssl_expires_at)}</div>
          )}
          {domain.ssl_enabled && domain.ssl_fingerprint && (
            <div><span className="text-muted-foreground w-28 inline-block">{t("domainDetail.sslFingerprint")}</span> <span className="font-mono text-xs">{domain.ssl_fingerprint}</span></div>
          )}
          {!staticAccount && <DomainCAASwitch domain={domain} records={dnsRecords} onChanged={fetchData} />}
        </CardContent>
      </Card>

      {!staticAccount && <>
        {!domain.ownership_verified_at && (
          <DomainOwnershipPanel
            key={domain.id}
            domainId={domain.id}
            onVerified={(at, via) => setDomain((d) => d?.id === domain.id
              ? { ...d, ownership_verified_at: at, ownership_verified_via: via }
              : d)}
          />
        )}
        <DomainEmailSummary domain={domain} mailboxCount={emails.length} forwarderCount={forwarders.length} />
        <CustomSSLCard domain={domain} onUpdated={setDomain} />
      </>}

      {sectionError("staticSite", refreshSite)}
      <Tabs value={!staticAccount && activeTab === "static" && !staticStatus?.available ? "subdomains" : shownTab} onValueChange={setActiveTab}>
        <TabsList className="h-auto group-data-[orientation=horizontal]/tabs:h-auto flex-wrap justify-start">
          {staticAccount ? <>
            <TabsTrigger value="static">{t("static.siteTab")}</TabsTrigger>
            <TabsTrigger value="names">{t("static.names")}</TabsTrigger>
            <TabsTrigger value="ssl">{t("static.sslTab")}</TabsTrigger>
            <TabsTrigger value="redirects">{t("domainDetail.redirects")}</TabsTrigger>
            <TabsTrigger value="site-controls">{t("static.protection")}</TabsTrigger>
            <TabsTrigger value="logs">{t("domainDetail.logs")}</TabsTrigger>
            {staticZone && <TabsTrigger value="dns">{t("domainDetail.dns")}{tabCount("dns", dnsRecords.length)}</TabsTrigger>}
          </> : <>
            <TabsTrigger value="subdomains">{t("domainDetail.subdomains")} ({subs.length})</TabsTrigger>
            <TabsTrigger value="redirects">{t("domainDetail.redirects")} ({redirects.length})</TabsTrigger>
            <TabsTrigger value="error-pages">{t("domainDetail.errorPages")}{tabCount("errorPages", errorPagesList.length)}</TabsTrigger>
            <TabsTrigger value="dns">{t("domainDetail.dns")}{tabCount("dns", dnsRecords.length)}</TabsTrigger>
            <TabsTrigger value="privacy">{t("domainDetail.privacy")}{tabCount("protectedDirs", protectedDirs.length)}</TabsTrigger>
            <TabsTrigger value="site-controls">{t("domainDetail.siteControls")}</TabsTrigger>
            <TabsTrigger value="site-rules">{t("siteRules.title")}</TabsTrigger>
            <TabsTrigger value="analytics">{t("domainDetail.analytics")}</TabsTrigger>
            <TabsTrigger value="logs">{t("domainDetail.logs")}</TabsTrigger>
            {staticStatus?.available && <TabsTrigger value="static">{t("static.title")}</TabsTrigger>}
            <TabsTrigger value="apps">{t("domainDetail.apps")}</TabsTrigger>
          </>}
        </TabsList>

        {staticAccount && <>
          <StaticNames key={domain.id} id={domain.id} domain={domain.name} hasZone={staticZone} showDNS={shownTab === "static" || shownTab === "names"} />
          <TabsContent value="ssl" className="mt-4">
            <CustomSSLCard domain={domain} onUpdated={setDomain} />
          </TabsContent>
          {!staticStatus?.available && !sectionErrors.staticSite && (
            <TabsContent value="static" className="mt-4">
              {!staticStatus ? <PageLoader /> : <ErrorBanner message={t("static.unavailable")} onRetry={refreshSite} />}
            </TabsContent>
          )}
        </>}
        <TabsContent value="subdomains" className="mt-4">
          <div className="mb-4">
            <form onSubmit={addSubdomain} className="flex items-end flex-wrap gap-2">
              <div className="space-y-1">
                <Label htmlFor="sub-prefix" className="text-xs">{t("domainDetail.prefix")}</Label>
                <Input id="sub-prefix" value={subPrefix} onChange={(e) => setSubPrefix(e.target.value)} placeholder="www" className="w-40" disabled={subdomainsAtLimit} />
              </div>
              <div className="space-y-1">
                <Label htmlFor="sub-docroot" className="text-xs">{t("domainDetail.documentRootLabel")}</Label>
                <Input id="sub-docroot" value={subDocRoot} onChange={(e) => setSubDocRoot(e.target.value)} placeholder={subDocRootDefault} className="w-48" disabled={subdomainsAtLimit} />
              </div>
              <Button size="sm" type="submit" disabled={!subPrefix || subdomainsAtLimit || submittingForm !== null} title={subdomainsAtLimit ? remainingLabel("subdomains") : undefined}><Plus className="h-3.5 w-3.5 mr-1" />{submittingForm === "subdomain" ? t("common.saving") : t("common.add")}</Button>
            </form>
            {subdomainsAtLimit && (
              <p className="mt-1.5 text-sm text-muted-foreground">
                {t("domainDetail.subdomainLimitReached")}: {remainingLabel("subdomains")}
              </p>
            )}
            {quotaError && <p className="mt-1.5 text-sm text-muted-foreground">{quotaError}</p>}
          </div>
          <Table>
            <TableHeader><TableRow><TableHead>{t("domainDetail.prefix")}</TableHead><TableHead>{t("domainDetail.documentRootLabel")}</TableHead><TableHead>{t("domainDetail.status")}</TableHead><TableHead className="w-16">{t("domainDetail.actions")}</TableHead></TableRow></TableHeader>
            <TableBody>
              {subs.map((s) => (
                <TableRow key={s.id}>
                  <TableCell className="font-medium">{s.prefix}.{domain.name}</TableCell>
                  <TableCell className="text-muted-foreground">{s.document_root || NO_VALUE}</TableCell>
                  <TableCell><StatusBadge status={s.status} /></TableCell>
                  <TableCell><IconButton tooltip={t("common.delete")} onClick={() => setDeleteTarget({ type: "subdomain", id: s.id, label: `${s.prefix}.${domain.name}` })}><Trash2 className="h-3.5 w-3.5" /></IconButton></TableCell>
                </TableRow>
              ))}
              {subs.length === 0 && <TableRow><TableCell colSpan={4} className="text-center text-muted-foreground">{t("domainDetail.noSubdomains")}</TableCell></TableRow>}
            </TableBody>
          </Table>
        </TabsContent>

        <TabsContent value="dns" className="mt-4">
          {/* Registrar instructions would contradict the "not served" warning,
              so the panel waits until this domain's node is known to serve DNS. */}
          {id && domain?.id === id && dnsSupported && <DomainDelegationPanel key={id} domainId={id} />}
          {!dnsSupported && (
            <div className="mb-4 rounded border border-amber-500/30 bg-amber-500/10 p-3 text-sm flex items-start gap-2">
              <AlertTriangle className="h-4 w-4 text-amber-600 mt-0.5 shrink-0" />
              <div>
                <p className="font-medium">{t("domainDetail.dnsNotServedTitle")}</p>
                <p className="text-muted-foreground">{t("domainDetail.dnsNotServedBody")}</p>
              </div>
            </div>
          )}
          <form onSubmit={addDnsRecord} className="flex items-end flex-wrap gap-2 mb-4">
            <div className="space-y-1">
              <Label htmlFor="dns-type" className="text-xs">{t("domainDetail.dnsType")}</Label>
              <Select value={dnsType} onValueChange={(value) => { setDnsType(value); setDnsContentError(""); }}>
                <SelectTrigger id="dns-type" className="w-24"><SelectValue /></SelectTrigger>
                <SelectContent>
                  {["A","AAAA","CNAME","MX","TXT","NS","SRV","CAA"].map((tp) => (
                    <SelectItem key={tp} value={tp}>{tp}</SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>
            <div className="space-y-1">
              <Label htmlFor="dns-name" className="text-xs">{t("domainDetail.dnsName")}</Label>
              <Input id="dns-name" value={dnsName} onChange={(e) => setDnsName(e.target.value)} placeholder="@" className="w-32" />
            </div>
            <div className="space-y-1">
              <Label htmlFor="dns-content" className="text-xs">{t("domainDetail.dnsContent")}</Label>
              <Input
                id="dns-content"
                value={dnsContent}
                onChange={(e) => { setDnsContent(e.target.value); setDnsContentError(""); }}
                placeholder={dnsContentPlaceholder(dnsType)}
                aria-invalid={dnsContentError ? true : undefined}
                aria-describedby={dnsContentError ? "dns-content-error" : undefined}
                className="w-56"
              />
              {dnsContentError && <p id="dns-content-error" className="w-56 text-xs text-destructive">{dnsContentError}</p>}
            </div>
            <div className="space-y-1">
              <Label htmlFor="dns-ttl" className="text-xs">{t("domainDetail.dnsTTL")}</Label>
              <Input id="dns-ttl" type="number" value={dnsTTL} onChange={(e) => setDnsTTL(Number(e.target.value))} className="w-24" />
            </div>
            {(dnsType === "MX" || dnsType === "SRV") && (
              <div className="space-y-1">
                <Label htmlFor="dns-priority" className="text-xs">{t("domainDetail.dnsPriority")}</Label>
                <Input id="dns-priority" type="number" value={dnsPriority} onChange={(e) => setDnsPriority(Number(e.target.value))} className="w-20" />
              </div>
            )}
            <Button size="sm" type="submit" disabled={!dnsName || !dnsContent || submittingForm !== null}>
              <Plus className="h-3.5 w-3.5 mr-1" />{submittingForm === "dns" ? t("common.saving") : t("common.add")}
            </Button>
          </form>
          {sectionError("dns") ?? (
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead className="w-20">{t("domainDetail.dnsType")}</TableHead>
                <TableHead>{t("domainDetail.dnsName")}</TableHead>
                <TableHead>{t("domainDetail.dnsContent")}</TableHead>
                <TableHead className="w-20">{t("domainDetail.dnsTTL")}</TableHead>
                <TableHead className="w-20">{t("domainDetail.dnsPriority")}</TableHead>
                <TableHead className="sticky right-0 z-10 w-16 bg-background">{t("domainDetail.actions")}</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {dnsRecords.map((rec) => (
                <TableRow key={rec.id} className="group">
                  <TableCell className="font-mono text-xs">{rec.type}</TableCell>
                  <TableCell className="max-w-xs whitespace-normal break-all font-mono">{rec.name === "@" ? `@ (${domain.name})` : rec.name}</TableCell>
                  <TableCell className="max-w-md whitespace-normal break-all font-mono">{rec.content}</TableCell>
                  <TableCell>{rec.ttl}</TableCell>
                  <TableCell>{(rec.type === "MX" || rec.type === "SRV") ? rec.priority : NO_VALUE}</TableCell>
                  <TableCell className="sticky right-0 z-10 bg-background transition-colors group-hover:bg-muted/50">
                    <IconButton tooltip={t("common.delete")} onClick={() => setDeleteTarget({ type: "dns_record", id: rec.id, label: `${rec.type} ${rec.name} ${rec.content.length > 60 ? `${rec.content.slice(0, 60)}...` : rec.content}` })}>
                      <Trash2 className="h-3.5 w-3.5" />
                    </IconButton>
                  </TableCell>
                </TableRow>
              ))}
              {dnsRecords.length === 0 && (
                <TableRow><TableCell colSpan={6} className="text-center text-muted-foreground">{t("domainDetail.noDnsRecords")}</TableCell></TableRow>
              )}
            </TableBody>
          </Table>
          )}
        </TabsContent>

        <TabsContent value="redirects" className="mt-4">
          <p className="text-xs text-muted-foreground mb-3">{t("domainDetail.redirectRulesHint")}</p>
          <form onSubmit={addRedirect} className="flex items-end flex-wrap gap-2 mb-4">
            <div className="space-y-1">
              <Label htmlFor="redirect-source" className="text-xs">{t("domainDetail.redirectSource")}</Label>
              <Input id="redirect-source" value={redirectSource} onChange={(e) => setRedirectSource(e.target.value)} placeholder="/" className="w-40" />
            </div>
            <div className="space-y-1">
              <Label htmlFor="redirect-target" className="text-xs">{t("domainDetail.redirectTarget")}</Label>
              <Input id="redirect-target" value={redirectTarget} onChange={(e) => setRedirectTarget(e.target.value)} placeholder="https://www.example.com" className="w-72" />
            </div>
            <div className="space-y-1">
              <Label htmlFor="redirect-status" className="text-xs">{t("domainDetail.redirectStatus")}</Label>
              <Select value={redirectStatus} onValueChange={setRedirectStatus}>
                <SelectTrigger id="redirect-status" className="w-28"><SelectValue /></SelectTrigger>
                <SelectContent>
                  <SelectItem value="301">301</SelectItem>
                  <SelectItem value="302">302</SelectItem>
                  <SelectItem value="307">307</SelectItem>
                  <SelectItem value="308">308</SelectItem>
                </SelectContent>
              </Select>
            </div>
            <div className="flex h-9 items-center gap-2">
              <Checkbox id="redirect-preserve-path" checked={redirectPreservePath} onCheckedChange={(checked) => setRedirectPreservePath(Boolean(checked))} />
              <Label htmlFor="redirect-preserve-path" className="text-xs">{t("domainDetail.redirectPreservePath")}</Label>
            </div>
            <Button size="sm" type="submit" disabled={!redirectTarget || submittingForm !== null}>
              <Plus className="h-3.5 w-3.5 mr-1" />{submittingForm === "redirect" ? t("common.saving") : t("common.create")}
            </Button>
          </form>
          <Table>
            <TableHeader><TableRow><TableHead>{t("domainDetail.redirectSource")}</TableHead><TableHead>{t("domainDetail.redirectTarget")}</TableHead><TableHead className="w-24">{t("domainDetail.redirectStatus")}</TableHead><TableHead className="w-28">{t("domainDetail.redirectPreservePath")}</TableHead><TableHead className="w-16">{t("domainDetail.actions")}</TableHead></TableRow></TableHeader>
            <TableBody>
              {redirects.map((redirect) => (
                <TableRow key={redirect.id}>
                  <TableCell className="font-mono text-xs">{redirect.source_path}</TableCell>
                  <TableCell className="font-mono text-xs break-all">{redirect.target_url}</TableCell>
                  <TableCell>{redirect.status_code}</TableCell>
                  <TableCell>{redirect.preserve_path ? t("common.yes") : t("common.no")}</TableCell>
                  <TableCell><IconButton tooltip={t("common.delete")} onClick={() => setDeleteTarget({ type: "redirect", id: redirect.id, label: redirect.source_path })}><Trash2 className="h-3.5 w-3.5" /></IconButton></TableCell>
                </TableRow>
              ))}
              {redirects.length === 0 && <TableRow><TableCell colSpan={5} className="text-center text-muted-foreground">{t("domainDetail.noRedirects")}</TableCell></TableRow>}
            </TableBody>
          </Table>
        </TabsContent>



        {!staticAccount && <TabsContent value="privacy" className="mt-4">{privacyContent}</TabsContent>}
        {!staticAccount && <TabsContent value="error-pages" className="mt-4">{errorPagesContent}</TabsContent>}
        <TabsContent value="site-controls" className="mt-4 space-y-6">
          <Card>
            <CardHeader><CardTitle className="text-base">{t("domainDetail.hotlinkTitle")}</CardTitle></CardHeader>
            <CardContent>
              <p className="text-xs text-muted-foreground mb-3">{t("domainDetail.hotlinkHint")}</p>
              {hotlinkView && hotlinkView.status === "error" ? (
                <ErrorBanner
                  message={hotlinkView.message ? `${t("domainDetail.hotlinkLoadFailed")}: ${hotlinkView.message}` : t("domainDetail.hotlinkLoadFailed")}
                  onRetry={() => loadHotlink(hotlinkView.domainID)}
                />
              ) : !hotlinkView || hotlinkView.status !== "ready" ? (
                <PageLoader />
              ) : (
                <form onSubmit={saveHotlink} className="space-y-3 max-w-xl">
                  <div className="flex items-center gap-2">
                    <Checkbox id="hotlink-enabled" disabled={savingHotlink} checked={hotlink.enabled} onCheckedChange={(c) => setHotlink({ ...hotlink, enabled: Boolean(c) })} />
                    <Label htmlFor="hotlink-enabled" className="text-sm">{t("domainDetail.hotlinkEnable")}</Label>
                  </div>
                  <div className="space-y-1">
                    <Label htmlFor="hotlink-extensions" className="text-xs">{t("domainDetail.hotlinkExtensions")}</Label>
                    <Input id="hotlink-extensions" disabled={savingHotlink} value={hotlinkExtsText} onChange={(e) => setHotlinkExtsText(e.target.value)} placeholder="jpg, png, gif, mp4" />
                  </div>
                  <div className="space-y-1">
                    <Label htmlFor="hotlink-hosts" className="text-xs">{t("domainDetail.hotlinkHosts")}</Label>
                    <Input id="hotlink-hosts" disabled={savingHotlink} value={hotlinkHostsText} onChange={(e) => setHotlinkHostsText(e.target.value)} placeholder="cdn.example.com, *.partner.com" />
                  </div>
                  <div className="flex items-center gap-2">
                    <Checkbox id="hotlink-empty" disabled={savingHotlink} checked={hotlink.allow_empty_referer} onCheckedChange={(c) => setHotlink({ ...hotlink, allow_empty_referer: Boolean(c) })} />
                    <Label htmlFor="hotlink-empty" className="text-xs">{t("domainDetail.hotlinkAllowEmpty")}</Label>
                  </div>
                  <div className="space-y-1">
                    <Label htmlFor="hotlink-redirect" className="text-xs">{t("domainDetail.hotlinkRedirect")}</Label>
                    <Input id="hotlink-redirect" disabled={savingHotlink} value={hotlink.redirect_url} onChange={(e) => setHotlink({ ...hotlink, redirect_url: e.target.value })} placeholder="https://example.com/blocked.png" />
                  </div>
                  <Button size="sm" type="submit" disabled={savingHotlink}>{t("common.save")}</Button>
                </form>
              )}
            </CardContent>
          </Card>

          <Card>
            <CardHeader><CardTitle className="text-base">{t("domainDetail.ipRulesTitle")}</CardTitle></CardHeader>
            <CardContent>
              <p className="text-xs text-muted-foreground mb-3">{t("domainDetail.ipRulesHint")}</p>
              <form onSubmit={addIPRule} className="flex items-end flex-wrap gap-2 mb-4">
                <div className="space-y-1">
                  <Label htmlFor="ip-rule-action" className="text-xs">{t("domainDetail.ipRuleActionLabel")}</Label>
                  <Select value={newRuleAction} onValueChange={setNewRuleAction}>
                    <SelectTrigger id="ip-rule-action" className="w-28"><SelectValue /></SelectTrigger>
                    <SelectContent>
                      <SelectItem value="deny">{t("domainDetail.ipRuleAction.deny")}</SelectItem>
                      <SelectItem value="allow">{t("domainDetail.ipRuleAction.allow")}</SelectItem>
                    </SelectContent>
                  </Select>
                </div>
                <div className="space-y-1">
                  <Label htmlFor="ip-rule-cidr" className="text-xs">{t("domainDetail.ipRuleCidr")}</Label>
                  <Input id="ip-rule-cidr" value={newRuleCidr} onChange={(e) => setNewRuleCidr(e.target.value)} placeholder={t("domainDetail.ipRuleCidrPlaceholder")} className="w-64" />
                </div>
                <Button size="sm" type="submit" disabled={!newRuleCidr.trim() || submittingForm !== null}><Plus className="h-3.5 w-3.5 mr-1" />{submittingForm === "ipRule" ? t("common.saving") : t("common.create")}</Button>
              </form>
              {sectionError("ipRules") ?? (
              <Table>
                <TableHeader><TableRow><TableHead className="w-24">{t("domainDetail.ipRuleActionLabel")}</TableHead><TableHead>{t("domainDetail.ipRuleCidr")}</TableHead><TableHead className="w-16">{t("domainDetail.actions")}</TableHead></TableRow></TableHeader>
                <TableBody>
                  {ipRulesList.map((rule) => (
                    <TableRow key={rule.id}>
                      <TableCell><Badge variant={rule.action === "deny" ? "destructive" : "secondary"}>{t(`domainDetail.ipRuleAction.${rule.action}`)}</Badge></TableCell>
                      <TableCell className="font-mono text-xs">{rule.cidr}</TableCell>
                      <TableCell><IconButton tooltip={t("common.delete")} onClick={() => setDeleteTarget({ type: "ip_rule", id: rule.id, label: rule.cidr })}><Trash2 className="h-3.5 w-3.5" /></IconButton></TableCell>
                    </TableRow>
                  ))}
                  {ipRulesList.length === 0 && <TableRow><TableCell colSpan={3} className="text-center text-muted-foreground">{t("domainDetail.noIPRules")}</TableCell></TableRow>}
                </TableBody>
              </Table>
              )}
            </CardContent>
          </Card>

          {!staticAccount && <Card>
            <CardHeader><CardTitle className="text-base">{t("domainDetail.directoryIndexTitle")}</CardTitle></CardHeader>
            <CardContent className="space-y-4">
              {sectionError("directoryIndex") ?? (
              <div className="flex items-end gap-2">
                <div className="space-y-1">
                  <Label htmlFor="directory-index-mode" className="text-xs">{t("domainDetail.directoryIndexLabel")}</Label>
                  <Select value={directoryIndexMode} onValueChange={(v) => void saveDirectoryIndex(v)}>
                    <SelectTrigger id="directory-index-mode" className="w-56"><SelectValue /></SelectTrigger>
                    <SelectContent>
                      <SelectItem value="default">{t("domainDetail.directoryIndexMode.default")}</SelectItem>
                      <SelectItem value="disabled">{t("domainDetail.directoryIndexMode.disabled")}</SelectItem>
                      <SelectItem value="enabled">{t("domainDetail.directoryIndexMode.enabled")}</SelectItem>
                    </SelectContent>
                  </Select>
                </div>
                {savingDirectoryIndex && <span className="text-xs text-muted-foreground mb-2">{t("common.saving")}</span>}
              </div>
              )}

              <div className="border-t pt-4">
                <p className="text-xs text-muted-foreground mb-3">{t("domainDetail.dirRulesHint")}</p>
                <form onSubmit={addDirectoryIndexRule} className="flex items-end flex-wrap gap-2 mb-4">
                  <div className="space-y-1">
                    <Label htmlFor="dir-rule-path" className="text-xs">{t("domainDetail.dirRuleFolder")}</Label>
                    <Input id="dir-rule-path" value={newDirRulePath} onChange={(e) => setNewDirRulePath(e.target.value)} placeholder="/downloads" className="w-64" />
                  </div>
                  <div className="space-y-1">
                    <Label htmlFor="dir-rule-mode" className="text-xs">{t("domainDetail.dirRuleListing")}</Label>
                    <Select value={newDirRuleMode} onValueChange={setNewDirRuleMode}>
                      <SelectTrigger id="dir-rule-mode" className="w-40"><SelectValue /></SelectTrigger>
                      <SelectContent>
                        <SelectItem value="enabled">{t("domainDetail.dirRuleMode.enabled")}</SelectItem>
                        <SelectItem value="disabled">{t("domainDetail.dirRuleMode.disabled")}</SelectItem>
                      </SelectContent>
                    </Select>
                  </div>
                  <Button size="sm" type="submit" disabled={!newDirRulePath.trim() || submittingForm !== null}><Plus className="h-3.5 w-3.5 mr-1" />{submittingForm === "dirRule" ? t("common.saving") : t("common.create")}</Button>
                </form>
                {sectionError("directoryIndexRules") ?? (
                <Table>
                  <TableHeader><TableRow><TableHead>{t("domainDetail.dirRuleFolder")}</TableHead><TableHead className="w-32">{t("domainDetail.dirRuleListing")}</TableHead><TableHead className="w-16">{t("domainDetail.actions")}</TableHead></TableRow></TableHeader>
                  <TableBody>
                    {directoryIndexRulesList.map((rule) => (
                      <TableRow key={rule.id}>
                        <TableCell className="font-mono text-xs">{rule.path}</TableCell>
                        <TableCell><Badge variant={rule.mode === "enabled" ? "secondary" : "destructive"}>{t(`domainDetail.dirRuleState.${rule.mode}`)}</Badge></TableCell>
                        <TableCell><IconButton tooltip={t("common.delete")} onClick={() => setDeleteTarget({ type: "dir_index_rule", id: rule.id, label: rule.path })}><Trash2 className="h-3.5 w-3.5" /></IconButton></TableCell>
                      </TableRow>
                    ))}
                    {directoryIndexRulesList.length === 0 && <TableRow><TableCell colSpan={3} className="text-center text-muted-foreground">{t("domainDetail.noDirRules")}</TableCell></TableRow>}
                  </TableBody>
                </Table>
                )}
              </div>
            </CardContent>
          </Card>}

          <Card>
            <CardHeader><CardTitle className="text-base">{t("domainDetail.wafTitle")}</CardTitle></CardHeader>
            <CardContent className="space-y-2">
              <div className="flex items-end gap-2">
                <div className="space-y-1">
                  <Label htmlFor="waf-mode" className="text-xs">{t("domainDetail.wafMode")}</Label>
                  <Select
                    value={wafMode}
                    onValueChange={(v) => void saveWAFMode(v as DomainWAFMode)}
                    disabled={currentWafState?.status !== "ready" || savingWaf || (!wafAvailable && wafMode === "off")}
                  >
                    <SelectTrigger id="waf-mode" className="w-56" aria-label={t("domainDetail.wafMode")}>
                      <SelectValue placeholder={currentWafState?.status === "error"
                        ? t("domainDetail.wafUnavailable")
                        : t("common.loading")} />
                    </SelectTrigger>
                    <SelectContent>
                      <SelectItem value="off">{t("domainDetail.wafOff")}</SelectItem>
                      <SelectItem value="detect" disabled={!wafAvailable}>{t("domainDetail.wafDetect")}</SelectItem>
                      <SelectItem value="on" disabled={!wafAvailable}>{t("domainDetail.wafOn")}</SelectItem>
                    </SelectContent>
                  </Select>
                </div>
                {savingWaf && <span className="text-xs text-muted-foreground mb-2">{t("common.saving")}</span>}
              </div>
              {currentWafState?.status === "ready" && !wafAvailable && (
                <p className="text-xs text-muted-foreground">
                  {t("domainDetail.wafNodeUnsupported")}
                </p>
              )}
              {currentWafState?.status === "error" && id && (
                <ErrorBanner message={t("domainDetail.wafLoadFailed")} onRetry={() => loadWAFMode(id)} />
              )}
              <p className="text-xs text-muted-foreground">{t("domainDetail.wafHint")}</p>
            </CardContent>
          </Card>
          {staticAccount && <>
            <section>
              <h3 className="mb-3 font-medium">{t("domainDetail.privacy")}</h3>
              {privacyContent}
            </section>
            <section>
              <h3 className="mb-3 font-medium">{t("domainDetail.errorPages")}</h3>
              {errorPagesContent}
            </section>
          </>}
        </TabsContent>

        {!staticAccount && <TabsContent value="site-rules" className="mt-4">
          <SiteRulesTab
            key={domain.id}
            domainId={domain.id}
            domainName={domain.name}
            canonicalAllowed={(domain.type === "main" || domain.type === "addon") && !domain.name.toLowerCase().startsWith("www.")}
          />
        </TabsContent>}


        {!staticAccount && <TabsContent value="analytics" className="mt-4 space-y-4">{analyticsContent}</TabsContent>}
        <TabsContent value="logs" className="mt-4 space-y-4">
          <div className="flex items-center gap-2">
            <Button size="sm" variant="outline" onClick={() => void downloadAccessLog()}>
              <Download className="h-3.5 w-3.5 mr-1" />{t("domainDetail.accessLog")}
            </Button>
            <Button size="sm" variant="outline" disabled={errorLogLoading} onClick={() => loadErrorLog(true)}>
              <RefreshCw className={`h-3.5 w-3.5 mr-1 ${errorLogLoading ? "animate-spin" : ""}`} />{t("domainDetail.refreshErrors")}
            </Button>
          </div>
          <div className="rounded-md border bg-muted/20 p-3">
            <div className="mb-2 flex items-center gap-2 text-sm font-medium">
              <FileText className="h-4 w-4" />{t("domainDetail.errorLogTitle")}
            </div>
            {sectionError("errorLog", () => loadErrorLog(true)) ?? (errorLogLines.length === 0 ? (
              <div className="text-sm text-muted-foreground">{t("domainDetail.noErrorLog")}</div>
            ) : (
              <pre className="max-h-96 overflow-auto whitespace-pre-wrap text-xs">{errorLogLines.join("\n")}</pre>
            ))}
          </div>
          {staticAccount && <>
            <h3 className="font-medium">{t("domainDetail.analytics")}</h3>
            {analyticsContent}
          </>}
        </TabsContent>

        {staticStatus?.available && <TabsContent value="static" className="mt-4">
          <StaticSiteTab key={domain.id} id={domain.id} status={staticStatus} onChange={refreshSite} />
        </TabsContent>}

        <TabsContent value="apps" className="mt-4 space-y-4">
          {sectionError("wordpress") ?? sectionError("installedApps")}
          {wpInstalls.length > 0 && (
            <Card className="max-w-2xl">
              <CardHeader>
                <CardTitle>{t("wpInstall.installedTitle")}</CardTitle>
              </CardHeader>
              <CardContent className="space-y-3">
                {wpInstalls.map((inst) => (
                  <div key={inst.path || "/"} className="rounded-md border p-3 text-sm space-y-1">
                    <div className="flex items-center justify-between gap-2">
                      <div className="font-mono text-xs text-muted-foreground">
                        {inst.path === "" ? "/" : inst.path}
                      </div>
                      <div className="flex items-center gap-2">
                        {!inst.installed && (
                          <span className="text-xs rounded bg-amber-100 dark:bg-amber-950/40 text-amber-900 dark:text-amber-200 px-2 py-0.5">
                            {t("wpInstall.fileMissing")}
                          </span>
                        )}
                        {inst.installed && !inst.wrote_nothing && (
                          <IconButton
                            tooltip={t("wpInstall.update")}
                            disabled={wpUpdatingPath !== null}
                            onClick={() => setWpUpdateTarget(inst)}
                          >
                            <RefreshCw className={`h-3.5 w-3.5 ${wpUpdatingPath === inst.path ? "animate-spin" : ""}`} />
                          </IconButton>
                        )}
                        {!inst.managed_as_app && (
                          <IconButton
                            tooltip={t("wpInstall.uninstall")}
                            disabled={wpUpdatingPath !== null}
                            onClick={() => setDeleteTarget({
                              type: "wp_install",
                              // Path doubles as the resource id for the
                              // shared confirm dialog; empty string is
                              // valid (it's the domain root install).
                              id: inst.path,
                              // Every listed WordPress has its own database.
                              databaseOwned: true,
                              wroteNothing: inst.wrote_nothing,
                              status: inst.status,
                              label: `WordPress ${inst.path === "" ? "/" : inst.path}`,
                            })}
                          >
                            <Trash2 className="h-3.5 w-3.5" />
                          </IconButton>
                        )}
                      </div>
                    </div>
                    {inst.managed_as_app && (
                      <div className="text-xs text-muted-foreground">{t("wpInstall.managedAsApp")}</div>
                    )}
                    <div className="flex items-center gap-2 flex-wrap">
                      <span className="text-muted-foreground">{t("wpInstall.siteURL")}</span>
                      <a className="text-primary underline break-all" href={inst.site_url} target="_blank" rel="noopener noreferrer">
                        {inst.site_url}
                      </a>
                      {inst.ssl_pending && (
                        <span className="text-xs rounded bg-amber-100 dark:bg-amber-950/40 text-amber-900 dark:text-amber-200 px-2 py-0.5">
                          {t("wpInstall.sslPending")}
                        </span>
                      )}
                    </div>
                    <div>
                      <span className="text-muted-foreground mr-2">{t("wpInstall.loginURL")}</span>
                      <a className="text-primary underline break-all" href={inst.login_url} target="_blank" rel="noopener noreferrer">
                        {inst.login_url}
                      </a>
                    </div>
                    <div className="text-xs text-muted-foreground">
                      {t("wpInstall.database")}: <span className="font-mono">{inst.db_name}</span>, {t("wpInstall.dbUser")}: <span className="font-mono">{inst.db_user}</span>
                    </div>
                    {inst.inventory_error && (
                      <div className="text-xs text-amber-700 dark:text-amber-300">
                        {t("wpInstall.inventoryError")}: {inst.inventory_error}
                      </div>
                    )}
                    {(inst.plugins?.length || inst.themes?.length) ? (
                      <div className="grid gap-2 pt-2 sm:grid-cols-2">
                        <div className="space-y-1">
                          <div className="text-xs font-medium text-muted-foreground">{t("wpInstall.plugins")}</div>
                          {(inst.plugins || []).map((plugin) => (
                            <div key={plugin.name} className="flex min-h-6 items-center justify-between gap-2 text-xs">
                              <span className="truncate">{plugin.title || plugin.name} <span className="text-muted-foreground">{plugin.version}</span></span>
                              {plugin.update_available && (
                                <Badge variant="secondary">{plugin.update_version || t("wpInstall.updateAvailable")}</Badge>
                              )}
                            </div>
                          ))}
                        </div>
                        <div className="space-y-1">
                          <div className="text-xs font-medium text-muted-foreground">{t("wpInstall.themes")}</div>
                          {(inst.themes || []).map((theme) => (
                            <div key={theme.name} className="flex min-h-6 items-center justify-between gap-2 text-xs">
                              <span className="truncate">{theme.title || theme.name} <span className="text-muted-foreground">{theme.version}</span></span>
                              {theme.update_available && (
                                <Badge variant="secondary">{theme.update_version || t("wpInstall.updateAvailable")}</Badge>
                              )}
                            </div>
                          ))}
                        </div>
                      </div>
                    ) : null}
                  </div>
                ))}
              </CardContent>
            </Card>
          )}

          {/* Installed generic apps list */}
          {installedApps.length > 0 && (
            <Card className="max-w-2xl">
              <CardHeader>
                <CardTitle>{t("domainDetail.appsInstalledTitle")}</CardTitle>
              </CardHeader>
              <CardContent className="space-y-3">
                {installedApps.map((install) => ({ install, url: installURL(install, domain, subs) })).map(({ install, url }) => (
                  <div key={install.id} className="rounded-md border p-3 text-sm space-y-1">
                    <div className="flex items-center justify-between gap-2">
                      <div>
                        <span className="font-medium">{appName(install.app_slug)}</span>
                        {install.app_version && (
                          <span className="ml-2 text-xs text-muted-foreground">{install.app_version}</span>
                        )}
                        {install.install_path && (
                          <span className="ml-2 font-mono text-xs text-muted-foreground">{install.install_path}</span>
                        )}
                      </div>
                      <IconButton
                        tooltip={t("domainDetail.appsUninstall")}
                        disabled={uninstallingAppID !== null}
                        onClick={() => setDeleteTarget({
                          type: "app_install",
                          id: install.id,
                          // Uninstall drops only a database the install created and still links.
                          databaseOwned: install.database_owned === true && !!install.database_id,
                          wroteNothing: install.wrote_nothing,
                          status: install.status,
                          label: `${appName(install.app_slug)}${install.install_path ? ` (${install.install_path})` : ""}`,
                        })}
                      >
                        <Trash2 className={`h-3.5 w-3.5 ${uninstallingAppID === install.id ? "animate-spin" : ""}`} />
                      </IconButton>
                    </div>
                    {url && (
                      <div>
                        <a className="text-primary underline break-all text-xs" href={url} target="_blank" rel="noopener noreferrer">
                          {url}
                        </a>
                      </div>
                    )}
                    {install.status && install.status !== "ready" && (
                      <div className="text-xs text-muted-foreground">{appStatusLabel(install.status)}</div>
                    )}
                    {install.status === "unconfirmed" && (
                      <div className="text-xs text-muted-foreground">{t("domainDetail.appUnconfirmedHint")}</div>
                    )}
                  </div>
                ))}
              </CardContent>
            </Card>
          )}

          {/* Generic app catalog — select an app to reveal its AppInstallForm */}
          {selectedApp && id ? (
            <div className="max-w-2xl">
              <div className="mb-3">
                <Button variant="ghost" size="sm" onClick={() => setSelectedApp(null)}>
                  <ArrowLeft className="h-3.5 w-3.5 mr-1" />{t("domainDetail.appsBackToCatalog")}
                </Button>
              </div>
              <AppInstallForm
                app={selectedApp}
                domainId={id}
                onInstalled={() => {
                  setSelectedApp(null);
                  // Each list is read by itself, so one failed read does not hide the other.
                  void loadSection("wordpress", apps_installer.wordPressStatus(id), (r) => setWpInstalls(r.data?.installs || []));
                  void loadSection("installedApps", apps_installer.listInstalledApps(id), (r) => setInstalledApps(r.data?.apps ?? []));
                }}
                onFailed={() => void loadSection("installedApps", apps_installer.listInstalledApps(id), (r) => setInstalledApps(r.data?.apps ?? []))}
              />
            </div>
          ) : (
            <Card className="max-w-2xl">
              <CardHeader>
                <CardTitle>{t("domainDetail.appsCatalogTitle")}</CardTitle>
              </CardHeader>
              <CardContent className="space-y-3">
                {sectionError("appCatalog") ?? (installableApps.length === 0 ? (
                  <p className="text-sm text-muted-foreground">
                    {t("domainDetail.appsNoApps")}
                  </p>
                ) : (
                  installableApps.map((app) => (
                    <div key={app.slug} className="flex items-start justify-between gap-4 rounded-md border p-3">
                      <div className="space-y-0.5">
                        <div className="font-medium text-sm">{app.name}</div>
                        {app.description && (
                          <div className="text-xs text-muted-foreground">{app.description}</div>
                        )}
                      </div>
                      <Button
                        size="sm"
                        onClick={() => setSelectedApp(app)}
                      >
                        {t("domainDetail.appsInstall", { name: app.name })}
                      </Button>
                    </div>
                  ))
                ))}
              </CardContent>
            </Card>
          )}
        </TabsContent>
      </Tabs>

      <Dialog open={docRootOpen} onOpenChange={setDocRootOpen}>
        <DialogContent className="max-w-md">
          <DialogHeader>
            <DialogTitle>{t("domainDetail.editDocumentRoot")}</DialogTitle>
          </DialogHeader>
          {domain.type === "parked" && <div className="space-y-2">
            <Label htmlFor="alias-target">{t("domainForm.aliasTarget")}</Label>
            <Select value={aliasTarget || "custom"} onValueChange={value => setAliasTarget(value === "custom" ? "" : value)}>
              <SelectTrigger id="alias-target"><SelectValue /></SelectTrigger>
              <SelectContent>
                <SelectItem value="custom">{t("static.custom")}</SelectItem>
                {aliasTargets.map(d => <SelectItem key={d.id} value={d.id}>{d.name}</SelectItem>)}
              </SelectContent>
            </Select>
          </div>}
          {!aliasTarget && <div className="space-y-2">
            <Label htmlFor="document-root">{t("domainDetail.documentRoot")}</Label>
            <Input id="document-root" value={docRootValue} onChange={(e) => setDocRootValue(e.target.value)} />
          </div>}
          <DialogFooter>
            <Button variant="outline" onClick={() => setDocRootOpen(false)}>
              {t("common.cancel")}
            </Button>
            <Button onClick={saveDocRoot} disabled={savingDocRoot}>
              {savingDocRoot ? t("common.saving") : t("common.save")}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      <AlertDialog open={!!deleteTarget} onOpenChange={(open) => !open && !deleting && setDeleteTarget(null)}>
        <AlertDialogContent size="sm">
          <AlertDialogHeader>
            {deleteTarget?.keepFiles ? (
              <>
                <AlertDialogTitle className="break-words">{t("domainDetail.appKeepFilesTitle", { label: deleteTarget.label })}</AlertDialogTitle>
                <AlertDialogDescription>
                  <span className="block">{deleteTarget.blockedBy
                    ? t(blockerReasonKeys[deleteTarget.blockedBy.kind], { name: deleteTarget.blockedBy.name, app: appName(deleteTarget.blockedBy.app ?? "") })
                    : t(keepFilesReasonKeys[deleteTarget.keepFiles])}</span>
                  <span className="mt-2 block">{t(deleteTarget.databaseOwned ? "domainDetail.appKeepFilesRemoves" : "domainDetail.appKeepFilesRemovesNoDatabase")}</span>
                  {deleteTarget.keepFiles !== "wordpress_files_not_found" && (
                    <span className="mt-2 block">{t("domainDetail.appKeepFilesAfter")}</span>
                  )}
                </AlertDialogDescription>
              </>
            ) : (
              <>
                <AlertDialogTitle className="break-words">{t("domainDetail.deleteTitle", { label: deleteTarget?.label })}</AlertDialogTitle>
                {deleteTarget && (deleteTarget.type === "app_install" || deleteTarget.wroteNothing || deleteTarget.status === "failed") ? (
                  <AlertDialogDescription>
                    <span className="block">{t(uninstallFilesKey(deleteTarget.status, deleteTarget.wroteNothing))}</span>
                    <span className="mt-2 block">{t(uninstallRemovesKey(deleteTarget.status, deleteTarget.databaseOwned))}</span>
                  </AlertDialogDescription>
                ) : (
                  <AlertDialogDescription>{t(deleteDescriptionKeys[deleteTarget?.type ?? ""] ?? "domainDetail.deleteDescription")}</AlertDialogDescription>
                )}
              </>
            )}
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel ref={deleteCancelRef} disabled={deleting}>{t("common.cancel")}</AlertDialogCancel>
            {/* preventDefault keeps the dialog open until the delete has finished. */}
            <AlertDialogAction variant="destructive" disabled={deleting || (!!keepFilesReason && !keepFilesReady)} onClick={(e) => { e.preventDefault(); void confirmDelete(); }}>
              {deleting ? t("domainDetail.deleting") : t(deleteTarget?.keepFiles ? "domainDetail.appKeepFilesAction" : "common.delete")}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>

      <AlertDialog open={!!wpUpdateTarget} onOpenChange={(open) => !open && wpUpdatingPath === null && setWpUpdateTarget(null)}>
        <AlertDialogContent size="sm">
          <AlertDialogHeader>
            <AlertDialogTitle className="break-words">{t("wpInstall.updateTitle", { url: wpUpdateTarget?.site_url })}</AlertDialogTitle>
            <AlertDialogDescription>{t("wpInstall.updateDescription")}</AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel disabled={wpUpdatingPath !== null}>{t("common.cancel")}</AlertDialogCancel>
            {/* The update takes a backup first, so the dialog waits for it. */}
            <AlertDialogAction disabled={wpUpdatingPath !== null} onClick={(e) => { e.preventDefault(); if (wpUpdateTarget) void updateWordPress(wpUpdateTarget.path); }}>
              {wpUpdatingPath !== null ? t("wpInstall.updating") : t("common.update")}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}

// CustomSSLCard renders the per-domain bring-your-own-cert form. The
// card is collapsed by default; expanding shows two textareas (cert
// PEM + key PEM) and a save button. When a custom cert is already
// installed, we show its metadata + a "Switch back to ACME" action
// that hits the DELETE endpoint.
function CustomSSLCard({ domain, onUpdated }: { domain: Domain; onUpdated: (d: Domain) => void }) {
  const { t } = useTranslation();
  const [expanded, setExpanded] = useState(false);
  const [cert, setCert] = useState("");
  const [key, setKey] = useState("");
  const [submitting, setSubmitting] = useState(false);
  const [confirmRevert, setConfirmRevert] = useState(false);

  async function save() {
    setSubmitting(true);
    try {
      const r = await domainsApi.uploadCustomSSL(domain.id, cert, key);
      if (r.data) onUpdated(r.data);
      toast.success(t("domainDetail.customSSLSaved"));
      setExpanded(false);
      setCert("");
      setKey("");
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t("domainDetail.customSSLSaveFailed"));
    } finally {
      setSubmitting(false);
    }
  }

  async function clear() {
    setSubmitting(true);
    try {
      const r = await domainsApi.deleteCustomSSL(domain.id);
      if (r.data) onUpdated(r.data);
      toast.success(t("domainDetail.customSSLCleared"));
      setConfirmRevert(false);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t("domainDetail.customSSLRevertFailed"));
    } finally {
      setSubmitting(false);
    }
  }

  const isCustom = domain.ssl_mode === "custom";

  return (
    <Card className="mb-6">
      <CardHeader>
        <CardTitle className="text-base">{t("domainDetail.customSSLTitle")}</CardTitle>
      </CardHeader>
      <CardContent className="space-y-3">
        <p className="text-sm text-muted-foreground">
          {isCustom
            ? t("domainDetail.customSSLActive")
            : t("domainDetail.customSSLDescription")}
        </p>
        {isCustom && (
          <Button variant="outline" size="sm" onClick={() => setConfirmRevert(true)} disabled={submitting}>
            {submitting ? t("common.saving") : t("domainDetail.customSSLRevert")}
          </Button>
        )}
        {!isCustom && !expanded && (
          <Button variant="outline" size="sm" onClick={() => setExpanded(true)}>
            {t("domainDetail.customSSLUpload")}
          </Button>
        )}
        {expanded && (
          <div className="space-y-3">
            <div>
              <Label htmlFor="custom-ssl-cert" className="text-xs">{t("domainDetail.customSSLCert")}</Label>
              <Textarea
                id="custom-ssl-cert"
                className="font-mono text-xs h-32"
                placeholder="-----BEGIN CERTIFICATE-----..."
                value={cert}
                onChange={(e) => setCert(e.target.value)}
              />
            </div>
            <div>
              <Label htmlFor="custom-ssl-key" className="text-xs">{t("domainDetail.customSSLKey")}</Label>
              <Textarea
                id="custom-ssl-key"
                className="font-mono text-xs h-32"
                placeholder="-----BEGIN PRIVATE KEY-----..."
                value={key}
                onChange={(e) => setKey(e.target.value)}
              />
            </div>
            <div className="flex gap-2">
              <Button size="sm" onClick={save} disabled={submitting || !cert.trim() || !key.trim()}>
                {submitting ? t("common.saving") : t("domainDetail.customSSLSave")}
              </Button>
              <Button size="sm" variant="ghost" onClick={() => { setExpanded(false); setCert(""); setKey(""); }}>
                {t("common.cancel")}
              </Button>
            </div>
          </div>
        )}
      </CardContent>
      <AlertDialog open={confirmRevert} onOpenChange={(open) => { if (!submitting) setConfirmRevert(open); }}>
        <AlertDialogContent size="sm">
          <AlertDialogHeader>
            <AlertDialogTitle>{t("domainDetail.customSSLRevertTitle", { name: domain.name })}</AlertDialogTitle>
            <AlertDialogDescription>{t("domainDetail.customSSLRevertDescription")}</AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel disabled={submitting}>{t("common.cancel")}</AlertDialogCancel>
            <AlertDialogAction disabled={submitting} onClick={(e) => { e.preventDefault(); void clear(); }}>
              {submitting ? t("common.saving") : t("domainDetail.customSSLRevertConfirm")}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </Card>
  );
}
