import { AccountKindContext, type AccountKind } from "@phpanel/core-shared/lib/account-kind";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { Link, MemoryRouter, Route, Routes } from "react-router";
import type { DomainAccessStats, DomainHotlinkProtection } from "../../lib/api/account";

const apiMocks = vi.hoisted(() => ({
  domainsGet: vi.fn(),
  siteNames: vi.fn(),
  addName: vi.fn(),
  removeName: vi.fn(),
  setCanonical: vi.fn(),
  staticStatus: vi.fn(async () => ({ data: {available:false} })),
  domainsList: vi.fn(),
  follow: vi.fn(),
  updateDocumentRoot: vi.fn(),
  updateMailRouting: vi.fn(),
  uploadCustomSSL: vi.fn(),
  deleteCustomSSL: vi.fn(),
  subdomainsAdd: vi.fn(),
  subdomainsRemove: vi.fn(),
  emailCreate: vi.fn(),
  emailDelete: vi.fn(),
  emailResetPassword: vi.fn(),
  emailExportMailbox: vi.fn(),
  emailImportMailbox: vi.fn(),
  forwarderCreate: vi.fn(),
  forwarderDelete: vi.fn(),
  redirectsCreate: vi.fn(),
  redirectsDelete: vi.fn(),
  protectedDirectoriesList: vi.fn(),
  protectedDirectoriesCreate: vi.fn(),
  protectedDirectoriesDelete: vi.fn(),
  errorPagesList: vi.fn(),
  errorPagesSet: vi.fn(),
  errorPagesDelete: vi.fn(),
  domainLogsErrors: vi.fn(),
  domainLogsDownloadAccess: vi.fn(),
  dnsZone: vi.fn(),
  dnsListRecords: vi.fn(),
  dnsCreateRecord: vi.fn(),
  dnsDeleteRecord: vi.fn(),
  wordPressStatus: vi.fn(),
  wordPressInstall: vi.fn(),
  wordPressUpdate: vi.fn(),
  wordPressUninstall: vi.fn(),
  listInstallableApps: vi.fn(),
  installApp: vi.fn(),
  installStatus: vi.fn(),
  listInstalledApps: vi.fn(),
  uninstallApp: vi.fn(),
  hotlinkGet: vi.fn(),
  hotlinkSet: vi.fn(),
  hotlinkClear: vi.fn(),
  ipRulesList: vi.fn(),
  ipRulesCreate: vi.fn(),
  ipRulesDelete: vi.fn(),
  directoryIndexGet: vi.fn(),
  directoryIndexSet: vi.fn(),
  domainPhpVersionGet: vi.fn(),
  domainPhpVersionSet: vi.fn(),
  domainWafGet: vi.fn(),
  domainWafSet: vi.fn(),
  directoryIndexRulesList: vi.fn(),
  directoryIndexRulesCreate: vi.fn(),
  directoryIndexRulesDelete: vi.fn(),
  siteRulesList: vi.fn(),
  siteRulesCreate: vi.fn(),
  siteRulesDelete: vi.fn(),
  siteRulesSetSettings: vi.fn(),
  analyticsGet: vi.fn(),
  deliverabilityGet: vi.fn(),
  usageGet: vi.fn(),
  nameserversList: vi.fn(),
  ownershipGet: vi.fn(),
  ownershipCheckNow: vi.fn(),
  nameserversGet: vi.fn(),
  nameserversCheckNow: vi.fn(),
}));

vi.mock("../../lib/api/static-sites", () => ({
  staticSites: {
    status: apiMocks.staticStatus,
    names: apiMocks.siteNames,
    setCanonical: apiMocks.setCanonical,
    addName: apiMocks.addName,
    removeName: apiMocks.removeName,
  },
}));
vi.mock("../../lib/api/account", () => ({
  domains: {
    get: apiMocks.domainsGet,
    list: apiMocks.domainsList,
    follow: apiMocks.follow,
    updateDocumentRoot: apiMocks.updateDocumentRoot,
    updateMailRouting: apiMocks.updateMailRouting,
    uploadCustomSSL: apiMocks.uploadCustomSSL,
    deleteCustomSSL: apiMocks.deleteCustomSSL,
  },
  subdomains: {
    add: apiMocks.subdomainsAdd,
    remove: apiMocks.subdomainsRemove,
  },
  emailAccounts: {
    create: apiMocks.emailCreate,
    delete: apiMocks.emailDelete,
    resetPassword: apiMocks.emailResetPassword,
    exportMailbox: apiMocks.emailExportMailbox,
    importMailbox: apiMocks.emailImportMailbox,
  },
  emailForwarders: {
    create: apiMocks.forwarderCreate,
    delete: apiMocks.forwarderDelete,
  },
  domainRedirects: {
    create: apiMocks.redirectsCreate,
    delete: apiMocks.redirectsDelete,
  },
  protectedDirectories: {
    list: apiMocks.protectedDirectoriesList,
    create: apiMocks.protectedDirectoriesCreate,
    delete: apiMocks.protectedDirectoriesDelete,
  },
  errorPages: {
    list: apiMocks.errorPagesList,
    set: apiMocks.errorPagesSet,
    delete: apiMocks.errorPagesDelete,
  },
  domainLogs: {
    errors: apiMocks.domainLogsErrors,
    downloadAccess: apiMocks.domainLogsDownloadAccess,
  },
  dns: {
    zone: apiMocks.dnsZone,
    listRecords: apiMocks.dnsListRecords,
    createRecord: apiMocks.dnsCreateRecord,
    deleteRecord: apiMocks.dnsDeleteRecord,
  },
  apps_installer: {
    wordPressStatus: apiMocks.wordPressStatus,
    installWordPress: apiMocks.wordPressInstall,
    updateWordPress: apiMocks.wordPressUpdate,
    uninstallWordPress: apiMocks.wordPressUninstall,
    listInstallableApps: apiMocks.listInstallableApps,
    installApp: apiMocks.installApp,
    installStatus: apiMocks.installStatus,
    listInstalledApps: apiMocks.listInstalledApps,
    uninstallApp: apiMocks.uninstallApp,
  },
  hotlinkProtection: {
    get: apiMocks.hotlinkGet,
    set: apiMocks.hotlinkSet,
    clear: apiMocks.hotlinkClear,
  },
  ipRules: {
    list: apiMocks.ipRulesList,
    create: apiMocks.ipRulesCreate,
    delete: apiMocks.ipRulesDelete,
  },
  directoryIndex: {
    get: apiMocks.directoryIndexGet,
    set: apiMocks.directoryIndexSet,
  },
  domainPhpVersion: {
    get: apiMocks.domainPhpVersionGet,
    set: apiMocks.domainPhpVersionSet,
  },
  domainWaf: {
    get: apiMocks.domainWafGet,
    set: apiMocks.domainWafSet,
  },
  directoryIndexRules: {
    list: apiMocks.directoryIndexRulesList,
    create: apiMocks.directoryIndexRulesCreate,
    delete: apiMocks.directoryIndexRulesDelete,
  },
  siteRules: {
    list: apiMocks.siteRulesList,
    create: apiMocks.siteRulesCreate,
    delete: apiMocks.siteRulesDelete,
    setSettings: apiMocks.siteRulesSetSettings,
  },
  analytics: {
    get: apiMocks.analyticsGet,
  },
  deliverability: {
    get: apiMocks.deliverabilityGet,
  },
  usage: {
    get: apiMocks.usageGet,
  },
  nameservers: {
    list: apiMocks.nameserversList,
    get: apiMocks.nameserversGet,
    checkNow: apiMocks.nameserversCheckNow,
  },
  ownership: {
    get: apiMocks.ownershipGet,
    checkNow: apiMocks.ownershipCheckNow,
  },
}));

vi.mock("sonner", () => ({
  toast: {
    success: vi.fn(),
    error: vi.fn(),
  },
}));

import { toast } from "sonner";
import i18n from "@phpanel/core-shared/i18n";
import en from "@phpanel/core-shared/i18n/en.json";
import ro from "@phpanel/core-shared/i18n/ro.json";
import { ApiError, translateError } from "@phpanel/core-shared/lib/api/client";

import { TooltipProvider } from "@phpanel/ui/components/tooltip";
import {
  ERROR_PAGE_MAX_CONTENT_BYTES,
  DomainDetailPage,
  clampErrorPageContent,
  errorPageContentByteLength,
} from "./DomainDetailPage";

const wordpressFixture = {
  slug: "wordpress",
  name: "WordPress",
  version: "6.5",
  description: "Popular blogging platform",
  inputs: [
    { key: "title", label: "Site title", type: "text" as const, required: true },
    { key: "admin_user", label: "Admin username", type: "text" as const, required: true },
    { key: "admin_email", label: "Admin email", type: "email" as const, required: true },
    { key: "admin_password", label: "Admin password", type: "password" as const, required: true },
  ],
};

const baseDomain = {
  id: "domain-1",
  account_id: "account-1",
  name: "example.com",
  type: "main",
  document_root: "public_html",
  status: "active",
  mail_routing: "local" as const,
  ssl_enabled: false,
  ownership_verified_at: "2026-06-05T00:00:00Z",
  ownership_verified_via: "legacy",
  created_at: "2026-06-05T00:00:00Z",
};

function mockAccessStats(overrides: Partial<DomainAccessStats> = {}): DomainAccessStats {
  return {
    total_requests: 0,
    unique_visitors: 0,
    total_bytes: 0,
    parsed_lines: 0,
    skipped_lines: 0,
    log_present: true,
    truncated: false,
    top_paths: [],
    top_referrers: [],
    status_classes: [],
    per_day: [],
    ...overrides,
  };
}

const unlimitedQuota = { used: 0, limit: 0, unlimited: true, percent: 0 };

function mockDomainDetail() {
  apiMocks.usageGet.mockResolvedValue({
    data: {
      quota_summary: {
        disk: unlimitedQuota,
        bandwidth: unlimitedQuota,
        domains: unlimitedQuota,
        subdomains: unlimitedQuota,
        email_accounts: unlimitedQuota,
        email_forwarders: unlimitedQuota,
        databases: unlimitedQuota,
        database_users: unlimitedQuota,
        parked_domains: unlimitedQuota,
        redis: unlimitedQuota,
      },
    },
  });
  apiMocks.domainsGet.mockResolvedValue({
    data: {
      domain: baseDomain,
      subdomains: [],
      emails: [],
      forwarders: [],
      redirects: [],
      dns_supported: true,
    },
  });
  apiMocks.dnsListRecords.mockResolvedValue({ data: [] });
  apiMocks.protectedDirectoriesList.mockResolvedValue({ data: [] });
  apiMocks.errorPagesList.mockResolvedValue({ data: [] });
  apiMocks.domainLogsErrors.mockResolvedValue({ data: { domain: "example.com", lines: [] } });
  apiMocks.wordPressStatus.mockResolvedValue({ data: { installs: [] } });
  apiMocks.listInstallableApps.mockResolvedValue({ data: { apps: [wordpressFixture] } });
  apiMocks.listInstalledApps.mockResolvedValue({ data: { apps: [] } });
  apiMocks.installApp.mockResolvedValue({ data: { success: true, already_installed: false, url: "https://example.com" } });
  apiMocks.hotlinkGet.mockResolvedValue({
    data: { enabled: false, allowed_hosts: [], protected_extensions: [], allow_empty_referer: true, redirect_url: "" },
  });
  apiMocks.ipRulesList.mockResolvedValue({ data: [] });
  apiMocks.directoryIndexGet.mockResolvedValue({ data: { mode: "default" } });
  apiMocks.domainPhpVersionGet.mockResolvedValue({
    data: { php_version: "", runtime_name: "php", default_version: "8.4", choices: ["8.3", "8.4", "8.5"] },
  });
  apiMocks.domainPhpVersionSet.mockResolvedValue({ data: { php_version: "8.3" } });
  apiMocks.domainWafGet.mockResolvedValue({ data: { waf_mode: "off" , available: true } });
  apiMocks.domainWafSet.mockResolvedValue({ data: { waf_mode: "detect" } });
  apiMocks.directoryIndexRulesList.mockResolvedValue({ data: [] });
  apiMocks.siteRulesList.mockResolvedValue({ data: { rules: [], asset_cache: false, canonical_name: "" } });
  apiMocks.analyticsGet.mockResolvedValue({ data: mockAccessStats({ log_present: false }) });
  apiMocks.nameserversList.mockResolvedValue({ data: { configured: false, nameservers: [], domains: [] } });
  apiMocks.ownershipGet.mockResolvedValue({ data: {
    domain_id: "domain-1", name: "example.com", verified: false, via: "", verified_at: null,
    txt_name: "_phpanel-verify.example.com", txt_value: "phpanel-verify=0123abcd",
  } });
  apiMocks.deliverabilityGet.mockResolvedValue({
    data: {
      domain: "example.com",
      zone_managed: true,
      checks: [{ record: "MX", status: "ok" }],
    },
  });
}

function renderDomainDetailPage({ withSecondDomainLink = false, kind = "hosting" }: { withSecondDomainLink?: boolean; kind?: AccountKind } = {}) {
  return render(
    <TooltipProvider>
      <MemoryRouter initialEntries={["/domains/domain-1"]}>
        {withSecondDomainLink && (
          <>
            <Link to="/domains/domain-1">first domain</Link>
            <Link to="/domains/domain-2">second domain</Link>
          </>
        )}
        <Routes>
          <Route path="/domains/:id" element={<AccountKindContext value={kind}><DomainDetailPage /></AccountKindContext>} />
        </Routes>
      </MemoryRouter>
    </TooltipProvider>,
  );
}

function installRadixSelectDOMStubs() {
  Object.defineProperties(HTMLElement.prototype, {
    hasPointerCapture: { configurable: true, value: () => false },
    setPointerCapture: { configurable: true, value: () => {} },
    releasePointerCapture: { configurable: true, value: () => {} },
    scrollIntoView: { configurable: true, value: () => {} },
  });
}

beforeEach(() => {
  Object.values(apiMocks).forEach((mock) => mock.mockReset());
  mockDomainDetail();
});

describe("error page content byte limit", () => {
  it("leaves content under the 64 KiB byte cap unchanged", () => {
    const content = "<h1>Page not found</h1>";

    expect(clampErrorPageContent(content)).toBe(content);
    expect(errorPageContentByteLength(content)).toBe(content.length);
  });

  it("clamps ASCII content at exactly 64 KiB", () => {
    const content = "x".repeat(ERROR_PAGE_MAX_CONTENT_BYTES + 10);
    const clamped = clampErrorPageContent(content);

    expect(errorPageContentByteLength(clamped)).toBe(ERROR_PAGE_MAX_CONTENT_BYTES);
    expect(clamped).toHaveLength(ERROR_PAGE_MAX_CONTENT_BYTES);
  });

  it("clamps multibyte content without exceeding 64 KiB", () => {
    const content = "🚀".repeat(ERROR_PAGE_MAX_CONTENT_BYTES / 4 + 10);
    const clamped = clampErrorPageContent(content);

    expect(errorPageContentByteLength(clamped)).toBe(ERROR_PAGE_MAX_CONTENT_BYTES);
    expect(Array.from(clamped)).toHaveLength(ERROR_PAGE_MAX_CONTENT_BYTES / 4);
  });
});

describe("DomainDetailPage analytics", () => {
  it("loads analytics lazily for the current route domain", async () => {
    const user = userEvent.setup();
    apiMocks.domainsGet.mockImplementation((domainID: string) => Promise.resolve({
      data: {
        domain: {
          ...baseDomain,
          id: domainID,
          name: domainID === "domain-2" ? "second.test" : "example.com",
        },
        subdomains: [],
        emails: [],
        forwarders: [],
        redirects: [],
        dns_supported: true,
      },
    }));
    apiMocks.domainLogsErrors.mockImplementation((domainID: string) => Promise.resolve({
      data: { domain: domainID === "domain-2" ? "second.test" : "example.com", lines: [] },
    }));
    apiMocks.analyticsGet.mockImplementation((domainID: string) => Promise.resolve({
      data: mockAccessStats({
        total_requests: domainID === "domain-2" ? 220 : 110,
        unique_visitors: domainID === "domain-2" ? 22 : 11,
        total_bytes: domainID === "domain-2" ? 4096 : 2048,
      }),
    }));

    renderDomainDetailPage({ withSecondDomainLink: true });

    await screen.findByText("example.com");
    expect(apiMocks.analyticsGet).not.toHaveBeenCalled();

    await user.click(screen.getByRole("tab", { name: /analytics/i }));
    await waitFor(() => expect(apiMocks.analyticsGet).toHaveBeenCalledWith("domain-1"));
    expect(await screen.findByText("11")).toBeInTheDocument();

    await user.click(screen.getByRole("link", { name: /second domain/i }));

    await screen.findByText("second.test");
    await waitFor(() => expect(apiMocks.analyticsGet).toHaveBeenLastCalledWith("domain-2"));
    expect(await screen.findByText("22")).toBeInTheDocument();
  });
});

describe("DomainDetailPage email summary", () => {
  it("summarises the domain's mail and links to the email hub instead of managing it here", async () => {
    apiMocks.domainsGet.mockResolvedValue({
      data: {
        domain: baseDomain,
        subdomains: [],
        emails: [
          { id: "m1", domain_id: "domain-1", local_part: "info", quota_mb: 250, used_mb: 0, status: "active", autoresponder_enabled: false, autoresponder_subject: "", autoresponder_body: "", filters: [] },
          { id: "m2", domain_id: "domain-1", local_part: "sales", quota_mb: 250, used_mb: 0, status: "active", autoresponder_enabled: false, autoresponder_subject: "", autoresponder_body: "", filters: [] },
        ],
        forwarders: [{ id: "f1", domain_id: "domain-1", source: "hello@example.com", destination: "x@example.org" }],
        redirects: [],
        dns_supported: true,
      },
    });
    renderDomainDetailPage();

    const card = await screen.findByRole("region", { name: "Email" });
    expect(card).toHaveTextContent("2 mailboxes, 1 forwarder");
    expect(card).toHaveTextContent("Mail routing: Local");
    expect(within(card).getByRole("link", { name: "Manage email" })).toHaveAttribute("href", "/email?domain=domain-1");
    expect(within(card).getByRole("link", { name: "Mail settings and deliverability" })).toHaveAttribute("href", "/email?domain=domain-1&tab=settings");
    expect(screen.queryByRole("tab", { name: /email accounts|forwarders|deliverability/i })).not.toBeInTheDocument();
    expect(apiMocks.deliverabilityGet).not.toHaveBeenCalled();
  });
});

describe("DomainDetailPage WAF card", () => {
  it("shows the stored mode on the site-controls tab", async () => {
    const user = userEvent.setup();
    apiMocks.domainWafGet.mockResolvedValue({ data: { waf_mode: "detect" , available: true } });
    renderDomainDetailPage();

    await screen.findByText("example.com");
    await waitFor(() => expect(apiMocks.domainWafGet).toHaveBeenCalledWith("domain-1"));

    await user.click(screen.getByRole("tab", { name: /site controls/i }));
    const trigger = await screen.findByRole("combobox", { name: /protection mode/i });
    expect(trigger).toHaveTextContent("Detect (log only)");
  });

  it("saves a selected mode and displays the confirmed value", async () => {
    const user = userEvent.setup();
    installRadixSelectDOMStubs();
    renderDomainDetailPage();

    await screen.findByText("example.com");
    await user.click(screen.getByRole("tab", { name: /site controls/i }));
    const trigger = await screen.findByRole("combobox", { name: /protection mode/i });
    await user.click(trigger);
    await user.click(await screen.findByRole("option", { name: "Detect (log only)" }));

    await waitFor(() => expect(apiMocks.domainWafSet).toHaveBeenCalledWith("domain-1", "detect"));
    await waitFor(() => expect(trigger).toHaveTextContent("Detect (log only)"));
    expect(trigger).toBeEnabled();
  });

  it("retains the stored mode when a save fails", async () => {
    const user = userEvent.setup();
    installRadixSelectDOMStubs();
    apiMocks.domainWafSet.mockRejectedValue(new Error("save failed"));
    renderDomainDetailPage();

    await screen.findByText("example.com");
    await user.click(screen.getByRole("tab", { name: /site controls/i }));
    const trigger = await screen.findByRole("combobox", { name: /protection mode/i });
    await user.click(trigger);
    await user.click(await screen.findByRole("option", { name: "Detect (log only)" }));

    await waitFor(() => expect(apiMocks.domainWafSet).toHaveBeenCalledWith("domain-1", "detect"));
    await waitFor(() => expect(trigger).toBeEnabled());
    expect(trigger).toHaveTextContent("Off");
  });

  it("refreshes availability after an enable attempt is rejected", async () => {
    const user = userEvent.setup();
    installRadixSelectDOMStubs();
    apiMocks.domainWafGet
      .mockResolvedValueOnce({ data: { waf_mode: "off", available: true } })
      .mockResolvedValueOnce({ data: { waf_mode: "off", available: false } });
    apiMocks.domainWafSet.mockRejectedValue(new Error("WAF unavailable on node"));
    renderDomainDetailPage();

    await screen.findByText("example.com");
    await user.click(screen.getByRole("tab", { name: /site controls/i }));
    const trigger = await screen.findByRole("combobox", { name: /protection mode/i });
    await user.click(trigger);
    await user.click(await screen.findByRole("option", { name: "Detect (log only)" }));

    await waitFor(() => expect(apiMocks.domainWafSet).toHaveBeenCalledWith("domain-1", "detect"));
    await waitFor(() => expect(apiMocks.domainWafGet).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(trigger).toBeDisabled());
    expect(trigger).toHaveTextContent("Off");
  });

  it("does not present a failed mode lookup as disabled WAF", async () => {
    const user = userEvent.setup();
    apiMocks.domainWafGet
      .mockRejectedValueOnce(new Error("request failed"))
      .mockResolvedValueOnce({ data: { waf_mode: "detect", available: true } });
    renderDomainDetailPage();

    await screen.findByText("example.com");
    await user.click(screen.getByRole("tab", { name: /site controls/i }));

    const trigger = await screen.findByRole("combobox", { name: /protection mode/i });
    await waitFor(() => expect(trigger).toBeDisabled());
    expect(trigger).not.toHaveTextContent("Off");
    expect(trigger).toHaveTextContent("Unavailable");
    expect(screen.getByText(/could not load the web application firewall mode/i)).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: /retry/i }));

    await waitFor(() => expect(apiMocks.domainWafGet).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(trigger).toHaveTextContent("Detect (log only)"));
    expect(trigger).toBeEnabled();
  });

  it("disables the control and explains why when the node cannot serve the WAF", async () => {
    const user = userEvent.setup();
    apiMocks.domainWafGet.mockResolvedValue({ data: { waf_mode: "off", available: false } });
    renderDomainDetailPage();

    await screen.findByText("example.com");
    await user.click(screen.getByRole("tab", { name: /site controls/i }));

    const trigger = await screen.findByRole("combobox", { name: /protection mode/i });
    await waitFor(() => expect(trigger).toBeDisabled());
    expect(screen.getByText(/this server cannot run the web application firewall/i)).toBeInTheDocument();
  });

  it("allows an unavailable WAF to be turned off without offering enabled modes", async () => {
    const user = userEvent.setup();
    installRadixSelectDOMStubs();
    apiMocks.domainWafGet.mockResolvedValue({ data: { waf_mode: "on", available: false } });
    apiMocks.domainWafSet.mockResolvedValue({ data: { waf_mode: "off" } });
    renderDomainDetailPage();

    await screen.findByText("example.com");
    await user.click(screen.getByRole("tab", { name: /site controls/i }));

    const trigger = await screen.findByRole("combobox", { name: /protection mode/i });
    await waitFor(() => expect(trigger).toBeEnabled());
    await user.click(trigger);

    expect(await screen.findByRole("option", { name: "Detect (log only)" })).toHaveAttribute("data-disabled");
    expect(screen.getByRole("option", { name: "On (block attacks)" })).toHaveAttribute("data-disabled");
    await user.click(screen.getByRole("option", { name: "Off" }));

    await waitFor(() => expect(apiMocks.domainWafSet).toHaveBeenCalledWith("domain-1", "off"));
    await waitFor(() => expect(trigger).toBeDisabled());
  });

  // A response that omits the field entirely must read as unavailable, the
  // same way the API fails closed. An older panel build talking to a newer
  // one must never present the control as usable on a guess.
  it("treats a missing availability flag as unavailable", async () => {
    const user = userEvent.setup();
    apiMocks.domainWafGet.mockResolvedValue({ data: { waf_mode: "off" } });
    renderDomainDetailPage();

    await screen.findByText("example.com");
    await user.click(screen.getByRole("tab", { name: /site controls/i }));

    const trigger = await screen.findByRole("combobox", { name: /protection mode/i });
    await waitFor(() => expect(trigger).toBeDisabled());
  });

  it("keeps the control usable when the node reports the capability", async () => {
    const user = userEvent.setup();
    apiMocks.domainWafGet.mockResolvedValue({ data: { waf_mode: "off", available: true } });
    renderDomainDetailPage();

    await screen.findByText("example.com");
    await user.click(screen.getByRole("tab", { name: /site controls/i }));

    const trigger = await screen.findByRole("combobox", { name: /protection mode/i });
    await waitFor(() => expect(trigger).toBeEnabled());
    expect(screen.queryByText(/this server cannot run the web application firewall/i)).not.toBeInTheDocument();
  });

  it("does not present an invalid mode response as WAF off", async () => {
    const user = userEvent.setup();
    apiMocks.domainWafGet.mockResolvedValue({ data: { waf_mode: "invalid" , available: true } });
    renderDomainDetailPage();

    await screen.findByText("example.com");
    await user.click(screen.getByRole("tab", { name: /site controls/i }));

    const trigger = await screen.findByRole("combobox", { name: /protection mode/i });
    await waitFor(() => expect(trigger).toBeDisabled());
    expect(trigger).not.toHaveTextContent("Off");
    expect(trigger).toHaveTextContent("Unavailable");
    expect(screen.getByText(/could not load the web application firewall mode/i)).toBeInTheDocument();
  });

  it("ignores a mode returned for a stale route", async () => {
    const user = userEvent.setup();
    let resolveFirstMode!: (value: unknown) => void;
    const firstMode = new Promise((resolve) => {
      resolveFirstMode = resolve;
    });
    apiMocks.domainsGet.mockImplementation((domainID: string) => Promise.resolve({
      data: {
        domain: {
          ...baseDomain,
          id: domainID,
          name: domainID === "domain-2" ? "second.test" : "example.com",
        },
        subdomains: [],
        emails: [],
        forwarders: [],
        redirects: [],
        dns_supported: true,
      },
    }));
    apiMocks.domainWafGet.mockImplementation((domainID: string) => {
      if (domainID === "domain-1") return firstMode;
      return Promise.resolve({ data: { waf_mode: "on", available: true } });
    });
    renderDomainDetailPage({ withSecondDomainLink: true });

    await screen.findByText("example.com");
    await user.click(screen.getByRole("link", { name: /second domain/i }));
    await screen.findByText("second.test");
    await user.click(screen.getByRole("tab", { name: /site controls/i }));
    const trigger = await screen.findByRole("combobox", { name: /protection mode/i });
    await waitFor(() => expect(trigger).toHaveTextContent("On (block attacks)"));

    await act(async () => {
      resolveFirstMode({ data: { waf_mode: "detect", available: true } });
      await firstMode;
    });

    expect(trigger).toHaveTextContent("On (block attacks)");
  });

  it("does not apply a completed save to a different route domain", async () => {
    const user = userEvent.setup();
    installRadixSelectDOMStubs();
    let resolveSave!: (value: unknown) => void;
    const save = new Promise((resolve) => {
      resolveSave = resolve;
    });
    apiMocks.domainsGet.mockImplementation((domainID: string) => Promise.resolve({
      data: {
        domain: {
          ...baseDomain,
          id: domainID,
          name: domainID === "domain-2" ? "second.test" : "example.com",
        },
        subdomains: [],
        emails: [],
        forwarders: [],
        redirects: [],
        dns_supported: true,
      },
    }));
    apiMocks.domainWafGet.mockImplementation((domainID: string) => Promise.resolve({
      data: { waf_mode: domainID === "domain-2" ? "on" : "off", available: true },
    }));
    apiMocks.domainWafSet.mockReturnValue(save);
    renderDomainDetailPage({ withSecondDomainLink: true });

    await screen.findByText("example.com");
    await user.click(screen.getByRole("tab", { name: /site controls/i }));
    const firstTrigger = await screen.findByRole("combobox", { name: /protection mode/i });
    await user.click(firstTrigger);
    await user.click(await screen.findByRole("option", { name: "Detect (log only)" }));
    await waitFor(() => expect(apiMocks.domainWafSet).toHaveBeenCalledWith("domain-1", "detect"));

    await user.click(screen.getByRole("link", { name: /second domain/i }));
    await screen.findByText("second.test");
    const secondTrigger = await screen.findByRole("combobox", { name: /protection mode/i });
    await waitFor(() => expect(secondTrigger).toHaveTextContent("On (block attacks)"));
    expect(secondTrigger).toBeEnabled();

    await act(async () => {
      resolveSave({ data: { waf_mode: "detect" } });
      await save;
    });

    expect(secondTrigger).toHaveTextContent("On (block attacks)");
    expect(secondTrigger).toBeEnabled();
  });

  it("does not apply a save after navigating away and back", async () => {
    const user = userEvent.setup();
    installRadixSelectDOMStubs();
    let resolveSave!: (value: unknown) => void;
    const save = new Promise((resolve) => {
      resolveSave = resolve;
    });
    let domainOneLoads = 0;
    apiMocks.domainsGet.mockImplementation((domainID: string) => Promise.resolve({
      data: {
        domain: {
          ...baseDomain,
          id: domainID,
          name: domainID === "domain-2" ? "second.test" : "example.com",
        },
        subdomains: [],
        emails: [],
        forwarders: [],
        redirects: [],
        dns_supported: true,
      },
    }));
    apiMocks.domainWafGet.mockImplementation((domainID: string) => {
      if (domainID === "domain-1") {
        domainOneLoads += 1;
        return Promise.resolve({
          data: { waf_mode: "off", available: domainOneLoads === 1 },
        });
      }
      return Promise.resolve({ data: { waf_mode: "off", available: true } });
    });
    apiMocks.domainWafSet.mockReturnValue(save);
    renderDomainDetailPage({ withSecondDomainLink: true });

    await screen.findByText("example.com");
    await user.click(screen.getByRole("tab", { name: /site controls/i }));
    const trigger = await screen.findByRole("combobox", { name: /protection mode/i });
    await user.click(trigger);
    await user.click(await screen.findByRole("option", { name: "Detect (log only)" }));
    await waitFor(() => expect(apiMocks.domainWafSet).toHaveBeenCalledWith("domain-1", "detect"));

    await user.click(screen.getByRole("link", { name: /second domain/i }));
    await screen.findByText("second.test");
    await user.click(screen.getByRole("link", { name: /first domain/i }));
    await screen.findByText("example.com");
    await waitFor(() => expect(apiMocks.domainWafGet).toHaveBeenCalledTimes(3));
    const returnedTrigger = await screen.findByRole("combobox", { name: /protection mode/i });

    await act(async () => {
      resolveSave({ data: { waf_mode: "detect" } });
      await save;
    });

    await waitFor(() => expect(returnedTrigger).toBeDisabled());
    expect(returnedTrigger).toHaveTextContent("Off");
  });
});

describe("DomainDetailPage PHP version selector", () => {
  it("renders the selector with the inherited default", async () => {
    renderDomainDetailPage();

    await screen.findByText("example.com");
    await waitFor(() => expect(apiMocks.domainPhpVersionGet).toHaveBeenCalledWith("domain-1"));

    const trigger = await screen.findByRole("combobox", { name: /php version/i });
    expect(trigger).toHaveTextContent("Default (8.4)");
  });

  it("shows a stored override on the trigger", async () => {
    apiMocks.domainsGet.mockResolvedValue({
      data: {
        domain: { ...baseDomain, php_version: "8.3" },
        subdomains: [],
        emails: [],
        forwarders: [],
        redirects: [],
        dns_supported: true,
      },
    });
    apiMocks.domainPhpVersionGet.mockResolvedValue({
      data: { php_version: "8.3", runtime_name: "php", default_version: "8.4", choices: ["8.3", "8.4", "8.5"] },
    });
    renderDomainDetailPage();

    await screen.findByText("example.com");
    const trigger = await screen.findByRole("combobox", { name: /php version/i });
    expect(trigger).toHaveTextContent("8.3");
  });

  it("hides the selector for non-php runtimes", async () => {
    apiMocks.domainPhpVersionGet.mockResolvedValue({
      data: { php_version: "", runtime_name: "python", default_version: "3.12", choices: [] },
    });
    renderDomainDetailPage();

    await screen.findByText("example.com");
    await waitFor(() => expect(apiMocks.domainPhpVersionGet).toHaveBeenCalledWith("domain-1"));
    expect(screen.queryByRole("combobox", { name: /php version/i })).not.toBeInTheDocument();
  });

  it("keeps an unavailable override visible and allows clearing it with no installed PHP choices", async () => {
    const user = userEvent.setup();
    installRadixSelectDOMStubs();
    apiMocks.domainPhpVersionGet.mockResolvedValue({
      data: { php_version: "8.3", runtime_name: "php", default_version: "8.4", choices: [] },
    });
    apiMocks.domainPhpVersionSet.mockResolvedValue({ data: { php_version: "" } });
    renderDomainDetailPage();

    const trigger = await screen.findByRole("combobox", { name: /php version/i });
    expect(trigger).toHaveTextContent("8.3 (unavailable)");
    await user.click(trigger);
    expect(await screen.findByRole("option", { name: "8.3 (unavailable)" })).toHaveAttribute("aria-disabled", "true");
    await user.click(screen.getByRole("option", { name: "Default (8.4)" }));
    await waitFor(() => expect(apiMocks.domainPhpVersionSet).toHaveBeenCalledWith("domain-1", ""));
    expect(trigger).toHaveTextContent("Default (8.4)");
  });

  it("saves and clears an override through the selector", async () => {
    const user = userEvent.setup();
    installRadixSelectDOMStubs();
    apiMocks.domainPhpVersionSet
      .mockResolvedValueOnce({ data: { php_version: "8.3" } })
      .mockResolvedValueOnce({ data: { php_version: "" } });
    renderDomainDetailPage();

    await screen.findByText("example.com");
    const trigger = await screen.findByRole("combobox", { name: /php version/i });
    await user.click(trigger);
    await user.click(await screen.findByRole("option", { name: "8.3" }));

    await waitFor(() => expect(apiMocks.domainPhpVersionSet).toHaveBeenCalledWith("domain-1", "8.3"));
    expect(trigger).toHaveTextContent("8.3");

    await user.click(trigger);
    await user.click(await screen.findByRole("option", { name: "Default (8.4)" }));

    await waitFor(() => expect(apiMocks.domainPhpVersionSet).toHaveBeenLastCalledWith("domain-1", ""));
    expect(trigger).toHaveTextContent("Default (8.4)");
  });

  it("can select a PHP version named like the inherit sentinel", async () => {
    const user = userEvent.setup();
    installRadixSelectDOMStubs();
    apiMocks.domainPhpVersionGet.mockResolvedValue({
      data: { php_version: "", runtime_name: "php", default_version: "8.4", choices: ["8.4", "inherit"] },
    });
    apiMocks.domainPhpVersionSet.mockResolvedValue({ data: { php_version: "inherit" } });
    renderDomainDetailPage();

    await screen.findByText("example.com");
    const trigger = await screen.findByRole("combobox", { name: /php version/i });
    await user.click(trigger);
    await user.click(await screen.findByRole("option", { name: "inherit" }));

    await waitFor(() => expect(apiMocks.domainPhpVersionSet).toHaveBeenCalledWith("domain-1", "inherit"));
    expect(trigger).toHaveTextContent("inherit");
  });

  it("does not apply a completed save to a different route domain", async () => {
    const user = userEvent.setup();
    installRadixSelectDOMStubs();
    let resolveSave!: (value: unknown) => void;
    const save = new Promise((resolve) => {
      resolveSave = resolve;
    });
    apiMocks.domainsGet.mockImplementation((domainID: string) => Promise.resolve({
      data: {
        domain: {
          ...baseDomain,
          id: domainID,
          name: domainID === "domain-2" ? "second.test" : "example.com",
        },
        subdomains: [],
        emails: [],
        forwarders: [],
        redirects: [],
        dns_supported: true,
      },
    }));
    apiMocks.domainPhpVersionGet.mockImplementation((domainID: string) => Promise.resolve({
      data: domainID === "domain-2"
        ? { php_version: "", runtime_name: "php", default_version: "8.5", choices: ["8.4", "8.5"] }
        : { php_version: "", runtime_name: "php", default_version: "8.4", choices: ["8.3", "8.4"] },
    }));
    apiMocks.domainPhpVersionSet.mockReturnValue(save);
    renderDomainDetailPage({ withSecondDomainLink: true });

    await screen.findByText("example.com");
    await user.click(await screen.findByRole("combobox", { name: /php version/i }));
    await user.click(await screen.findByRole("option", { name: "8.3" }));
    await waitFor(() => expect(apiMocks.domainPhpVersionSet).toHaveBeenCalledWith("domain-1", "8.3"));

    await user.click(screen.getByRole("link", { name: /second domain/i }));
    await screen.findByText("second.test");
    const secondTrigger = await screen.findByRole("combobox", { name: /php version/i });
    expect(secondTrigger).toHaveTextContent("Default (8.5)");
    expect(secondTrigger).toBeEnabled();

    await act(async () => {
      resolveSave({ data: { php_version: "8.3" } });
      await save;
    });

    expect(screen.getByText("second.test")).toBeInTheDocument();
    expect(secondTrigger).toHaveTextContent("Default (8.5)");
  });

  it("does not bind new PHP settings to the previous route domain", async () => {
    const user = userEvent.setup();
    let resolveSecondDomain!: (value: unknown) => void;
    const secondDomain = new Promise((resolve) => {
      resolveSecondDomain = resolve;
    });
    apiMocks.domainsGet.mockImplementation((domainID: string) => {
      if (domainID === "domain-2") return secondDomain;
      return Promise.resolve({
        data: {
          domain: { ...baseDomain, php_version: "8.3" },
          subdomains: [],
          emails: [],
          forwarders: [],
          redirects: [],
          dns_supported: true,
        },
      });
    });
    apiMocks.domainPhpVersionGet.mockImplementation((domainID: string) => Promise.resolve({
      data: domainID === "domain-2"
        ? { php_version: "", runtime_name: "php", default_version: "8.5", choices: ["8.4", "8.5"] }
        : { php_version: "8.3", runtime_name: "php", default_version: "8.4", choices: ["8.3", "8.4"] },
    }));
    renderDomainDetailPage({ withSecondDomainLink: true });

    await screen.findByText("example.com");
    expect(await screen.findByRole("combobox", { name: /php version/i })).toHaveTextContent("8.3");

    await user.click(screen.getByRole("link", { name: /second domain/i }));
    await waitFor(() => expect(apiMocks.domainPhpVersionGet).toHaveBeenCalledWith("domain-2"));
    expect(screen.queryByRole("combobox", { name: /php version/i })).not.toBeInTheDocument();

    await act(async () => {
      resolveSecondDomain({
        data: {
          domain: { ...baseDomain, id: "domain-2", name: "second.test" },
          subdomains: [],
          emails: [],
          forwarders: [],
          redirects: [],
          dns_supported: true,
        },
      });
      await secondDomain;
    });

    await screen.findByText("second.test");
    expect(await screen.findByRole("combobox", { name: /php version/i })).toHaveTextContent("Default (8.5)");
  });

  it("ignores PHP settings returned for a stale route", async () => {
    const user = userEvent.setup();
    let resolveFirstPHPInfo!: (value: unknown) => void;
    const firstPHPInfo = new Promise((resolve) => {
      resolveFirstPHPInfo = resolve;
    });
    apiMocks.domainsGet.mockImplementation((domainID: string) => Promise.resolve({
      data: {
        domain: {
          ...baseDomain,
          id: domainID,
          name: domainID === "domain-2" ? "second.test" : "example.com",
        },
        subdomains: [],
        emails: [],
        forwarders: [],
        redirects: [],
        dns_supported: true,
      },
    }));
    apiMocks.domainPhpVersionGet.mockImplementation((domainID: string) => {
      if (domainID === "domain-1") return firstPHPInfo;
      return Promise.resolve({
        data: { php_version: "", runtime_name: "php", default_version: "8.5", choices: ["8.4", "8.5"] },
      });
    });
    renderDomainDetailPage({ withSecondDomainLink: true });

    await screen.findByText("example.com");
    await user.click(screen.getByRole("link", { name: /second domain/i }));

    await screen.findByText("second.test");
    const trigger = await screen.findByRole("combobox", { name: /php version/i });
    expect(trigger).toHaveTextContent("Default (8.5)");

    await act(async () => {
      resolveFirstPHPInfo({
        data: { php_version: "", runtime_name: "php", default_version: "8.4", choices: ["8.3", "8.4"] },
      });
      await firstPHPInfo;
    });

    expect(trigger).toHaveTextContent("Default (8.5)");
  });
});

describe("DomainDetailPage error page editor", () => {
  it("loads the selected status page into the editor and saves through the upsert API", async () => {
    const user = userEvent.setup();
    apiMocks.errorPagesList
      .mockResolvedValueOnce({
        data: [{
          id: "page-404",
          account_id: "account-1",
          domain_id: "domain-1",
          status_code: 404,
          content_html: "<h1>Existing page</h1>",
          created_at: "2026-06-05T00:00:00Z",
          updated_at: "2026-06-05T00:00:00Z",
        }],
      })
      .mockResolvedValue({
        data: [{
          id: "page-404",
          account_id: "account-1",
          domain_id: "domain-1",
          status_code: 404,
          content_html: "<h1>Updated page</h1>",
          created_at: "2026-06-05T00:00:00Z",
          updated_at: "2026-06-05T00:01:00Z",
        }],
      });
    apiMocks.errorPagesSet.mockResolvedValue({
      data: {
        id: "page-404",
        account_id: "account-1",
        domain_id: "domain-1",
        status_code: 404,
        content_html: "<h1>Updated page</h1>",
        created_at: "2026-06-05T00:00:00Z",
        updated_at: "2026-06-05T00:01:00Z",
      },
    });

    renderDomainDetailPage();

    await screen.findByText("example.com");
    await user.click(screen.getByRole("tab", { name: /error pages \(1\)/i }));

    const editor = screen.getByPlaceholderText("<h1>Page not found</h1>");
    await waitFor(() => expect(editor).toHaveValue("<h1>Existing page</h1>"));

    await user.clear(editor);
    await user.type(editor, "<h1>Updated page</h1>");
    await user.click(within(editor.closest("form") as HTMLElement).getByRole("button", { name: /save/i }));

    await waitFor(() => expect(apiMocks.errorPagesSet).toHaveBeenCalledTimes(1));
    expect(apiMocks.errorPagesSet).toHaveBeenCalledWith("domain-1", 404, "<h1>Updated page</h1>");
    await waitFor(() => expect(editor).toHaveValue("<h1>Updated page</h1>"));
  });
});

describe("DomainDetailPage apps tab — generic install", () => {
  it("shows the app catalog on the apps tab and installs via installApp (not installWordPress)", async () => {
    const user = userEvent.setup();
    renderDomainDetailPage();

    await screen.findByText("example.com");
    await user.click(screen.getByRole("tab", { name: /apps/i }));

    // App catalog entry is visible
    await screen.findByText("WordPress");

    // Select WordPress from the catalog
    await user.click(screen.getByRole("button", { name: /install wordpress/i }));

    // AppInstallForm is now rendered; fill in the fields
    await screen.findByLabelText(/site title/i);
    await user.type(screen.getByLabelText(/site title/i), "My Blog");
    await user.type(screen.getByLabelText(/admin username/i), "admin");
    await user.type(screen.getByLabelText(/admin email/i), "admin@example.com");
    await user.type(screen.getByLabelText(/admin password/i), "secret123");

    // Submit via the Install button in AppInstallForm
    await user.click(screen.getByRole("button", { name: /^install$/i }));

    // Generic installApp must have been called, NOT installWordPress
    await waitFor(() => expect(apiMocks.installApp).toHaveBeenCalledTimes(1));
    expect(apiMocks.installApp).toHaveBeenCalledWith(
      "domain-1",
      "wordpress",
      expect.objectContaining({
        inputs: expect.objectContaining({
          title: "My Blog",
          admin_user: "admin",
          admin_email: "admin@example.com",
          admin_password: "secret123",
        }),
      }),
    );
    expect(apiMocks.wordPressInstall).not.toHaveBeenCalled();
  });

  it("lists a newly installed app even when another list cannot be read again", async () => {
    apiMocks.installApp.mockResolvedValue({ data: { id: "install-9", status: "installing" } });
    apiMocks.installStatus.mockResolvedValue({ data: { id: "install-9", status: "ready" } });
    const user = userEvent.setup();
    renderDomainDetailPage();
    await user.click(await screen.findByRole("tab", { name: /apps/i }));
    await user.click(await screen.findByRole("button", { name: /install wordpress/i }));
    await user.type(await screen.findByLabelText(/site title/i), "My Blog");
    await user.type(screen.getByLabelText(/admin username/i), "admin");
    await user.type(screen.getByLabelText(/admin email/i), "admin@example.com");
    await user.type(screen.getByLabelText(/admin password/i), "secret123");
    apiMocks.wordPressStatus.mockRejectedValue(new Error("The server did not answer"));
    apiMocks.listInstalledApps.mockResolvedValue({
      data: { apps: [{ id: "install-9", app_slug: "wordpress", app_version: "6.5", install_path: "/shop", status: "ready", url: "https://example.com/shop" }] },
    });

    await user.click(screen.getByRole("button", { name: /^install$/i }));

    // The form asks for the install state every 3 seconds.
    expect(await screen.findByText("https://example.com/shop", {}, { timeout: 8000 })).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  }, 20000);

  it("lists a failed install at once and keeps the form open", async () => {
    apiMocks.installApp.mockResolvedValue({ data: { id: "install-9", status: "installing" } });
    apiMocks.installStatus.mockResolvedValue({ data: { id: "install-9", status: "failed", wrote_nothing: true } });
    const user = userEvent.setup();
    renderDomainDetailPage();
    await user.click(await screen.findByRole("tab", { name: /apps/i }));
    await user.click(await screen.findByRole("button", { name: /install wordpress/i }));
    await user.type(await screen.findByLabelText(/site title/i), "My Blog");
    await user.type(screen.getByLabelText(/admin username/i), "admin");
    await user.type(screen.getByLabelText(/admin email/i), "admin@example.com");
    await user.type(screen.getByLabelText(/admin password/i), "secret123");
    apiMocks.listInstalledApps.mockResolvedValue({
      data: { apps: [{ id: "install-9", app_slug: "wordpress", app_version: "6.5", install_path: "/shop", status: "failed", wrote_nothing: true, url: "" }] },
    });

    await user.click(screen.getByRole("button", { name: /^install$/i }));

    expect(await screen.findByText("Installation failed", {}, { timeout: 8000 })).toBeInTheDocument();
    expect(screen.getByLabelText(/site title/i)).toHaveValue("My Blog");
  }, 20000);

  it("shows installed WordPress instances from wordPressStatus", async () => {
    apiMocks.wordPressStatus.mockResolvedValue({
      data: {
        installs: [
          {
            path: "",
            installed: true,
            site_url: "https://example.com",
            login_url: "https://example.com/wp-admin",
            db_name: "db_example",
            db_user: "db_user",
            ssl_pending: false,
          },
        ],
      },
    });

    renderDomainDetailPage();
    await screen.findByText("example.com");
    const user = userEvent.setup();
    await user.click(screen.getByRole("tab", { name: /apps/i }));

    await screen.findByText(/wordpress installations/i);
    expect(screen.getByText("https://example.com")).toBeInTheDocument();
  });

  it("shows installed generic apps and uninstalls via the confirmation dialog", async () => {
    apiMocks.listInstalledApps.mockResolvedValue({
      data: {
        apps: [
          {
            id: "install-1",
            app_slug: "prestashop",
            app_version: "8.2",
            install_path: "/shop",
            status: "ready",
            url: "https://example.com/shop",
          },
        ],
      },
    });
    apiMocks.uninstallApp.mockResolvedValue({ data: { status: "uninstalled" } });

    const user = userEvent.setup();
    renderDomainDetailPage();
    await screen.findByText("example.com");
    await user.click(screen.getByRole("tab", { name: /apps/i }));

    // Installed apps card is visible
    await screen.findByText(/installed apps/i);
    expect(screen.getByText("prestashop")).toBeInTheDocument();

    // Click the Uninstall icon button to open the confirm dialog
    const uninstallBtn = screen.getByRole("button", { name: /uninstall/i });
    await user.click(uninstallBtn);

    // Confirmation dialog appears — click the destructive action
    const dialog = await screen.findByRole("alertdialog");
    const confirmBtn = within(dialog).getByRole("button", { name: /delete/i });
    await user.click(confirmBtn);

    await waitFor(() => expect(apiMocks.uninstallApp).toHaveBeenCalledWith("domain-1", "install-1"));
  });
});

describe("DomainDetailPage app uninstall the panel refuses", () => {
  beforeEach(() => {
    vi.mocked(toast.success).mockReset();
    vi.mocked(toast.error).mockReset();
  });

  const folderUnknown = () =>
    new ApiError(en["errors.app_folder_unknown"], "app_folder_unknown", 409);

  function installedApp(overrides: Record<string, unknown> = {}) {
    return {
      id: "install-1",
      app_slug: "prestashop",
      app_version: "8.2",
      install_path: "/shop",
      database_id: "db-1",
      database_owned: true,
      status: "ready",
      url: "https://example.com/shop",
      ...overrides,
    };
  }

  const folderShared = () =>
    new ApiError(en["errors.app_folder_shared"], "app_folder_shared", 409);

  async function openUninstall(app = installedApp(), options: { withSecondDomainLink?: boolean } = {}) {
    apiMocks.listInstalledApps.mockResolvedValue({ data: { apps: [app] } });
    const user = userEvent.setup();
    renderDomainDetailPage(options);
    await screen.findByText("example.com");
    await user.click(screen.getByRole("tab", { name: /apps/i }));
    await screen.findByText(/installed apps/i);
    await user.click(screen.getByRole("button", { name: /^uninstall$/i }));
    const dialog = await screen.findByRole("alertdialog");
    return { user, dialog };
  }

  const keepFilesButton = /remove from the panel, keep the files/i;

  // The choice opens for clicks a moment after it appears.
  async function enabledKeepFiles(dialog: HTMLElement) {
    const choice = await within(dialog).findByRole("button", { name: keepFilesButton });
    await waitFor(() => expect(choice).toBeEnabled(), { timeout: 3000 });
    return choice;
  }

  it("never offers to keep the files before the server asks", async () => {
    apiMocks.uninstallApp.mockResolvedValue({ data: { status: "uninstalled" } });
    const { user, dialog } = await openUninstall();

    expect(within(dialog).queryByRole("button", { name: keepFilesButton })).not.toBeInTheDocument();
    await user.click(within(dialog).getByRole("button", { name: /delete/i }));

    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(apiMocks.uninstallApp).toHaveBeenCalledTimes(1);
    expect(apiMocks.uninstallApp).toHaveBeenCalledWith("domain-1", "install-1");
    expect(toast.success).toHaveBeenCalled();
  });

  it("turns the dialog into the keep-files choice when the folder is unknown", async () => {
    apiMocks.uninstallApp.mockRejectedValueOnce(folderUnknown()).mockResolvedValueOnce({ data: { status: "uninstalled" } });
    const { user, dialog } = await openUninstall();

    await user.click(within(dialog).getByRole("button", { name: /delete/i }));

    await within(dialog).findByRole("button", { name: keepFilesButton });
    expect(within(dialog).getByText(/does not know which folder/i)).toBeInTheDocument();
    expect(within(dialog).getByText(/deletes no files/i)).toBeInTheDocument();
    expect(within(dialog).getByText(/before you install the app in the same folder again/i)).toBeInTheDocument();
    expect(within(dialog).getByText(/its database, its cron jobs and its entry/i)).toBeInTheDocument();
    expect(within(dialog).getByText(/export it from databases/i)).toBeInTheDocument();
    expect(within(dialog).queryByRole("button", { name: /^delete$/i })).not.toBeInTheDocument();
    expect(toast.error).not.toHaveBeenCalled();
    expect(apiMocks.uninstallApp).toHaveBeenCalledTimes(1);

    await user.click(await enabledKeepFiles(dialog));

    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(apiMocks.uninstallApp).toHaveBeenCalledTimes(2);
    expect(apiMocks.uninstallApp).toHaveBeenLastCalledWith("domain-1", "install-1", { keepFiles: true });
    expect(toast.success).toHaveBeenCalled();
  });

  it("offers the same choice, with its own reason, when others use the folder", async () => {
    apiMocks.uninstallApp.mockRejectedValueOnce(folderShared()).mockResolvedValueOnce({ data: { status: "uninstalled" } });
    const { user, dialog } = await openUninstall();
    await user.click(within(dialog).getByRole("button", { name: /delete/i }));

    const choice = await enabledKeepFiles(dialog);
    expect(within(dialog).getByText(/other websites or apps are, or may be, in this app's folder/i)).toBeInTheDocument();
    expect(within(dialog).getByText(/file manager/i)).toBeInTheDocument();
    expect(within(dialog).queryByText(/does not know which folder/i)).not.toBeInTheDocument();
    expect(toast.error).not.toHaveBeenCalled();
    await user.click(choice);

    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(apiMocks.uninstallApp).toHaveBeenLastCalledWith("domain-1", "install-1", { keepFiles: true });
  });

  it.each([
    [{ kind: "site", name: "blog.example.com" }, /the website blog\.example\.com is in this app's folder/i],
    [{ kind: "app", name: "example.com/wp", app: "wordpress" }, /wordpress on example\.com\/wp is in this app's folder/i],
    [{ kind: "app_unknown_folder", name: "other.test", app: "prestashop" }, /does not know the folder of prestashop on other\.test/i],
  ])("names what is in the way: %o", async (blockedBy, text) => {
    apiMocks.uninstallApp.mockRejectedValueOnce(
      new ApiError(en["errors.app_folder_shared"], "app_folder_shared", 409, undefined, { blocked_by: blockedBy }),
    );
    const { user, dialog } = await openUninstall();
    await user.click(within(dialog).getByRole("button", { name: /delete/i }));
    expect(await within(dialog).findByText(text)).toBeInTheDocument();
    expect(within(dialog).queryByText(/are, or may be/i)).not.toBeInTheDocument();
  });

  it.each([
    ["ready", {}, "domainDetail.uninstallAppReady"],
    ["installing", { status: "installing" }, "domainDetail.uninstallAppInstalling"],
    ["failed", { status: "failed" }, "domainDetail.uninstallAppFailed"],
    ["unconfirmed", { status: "unconfirmed" }, "domainDetail.uninstallAppUnconfirmed"],
    ["failed, wrote nothing", { status: "failed", wrote_nothing: true }, "domainDetail.uninstallAppNothing"],
    ["ready, wrote nothing", { wrote_nothing: true }, "domainDetail.uninstallAppNothing"],
  ] as const)("says before the confirmation what happens to the files: %s", async (_, overrides, key) => {
    const { dialog } = await openUninstall(installedApp(overrides));
    const texts = ["Ready", "Installing", "Failed", "Unconfirmed", "Nothing"].map((state) => `domainDetail.uninstallApp${state}` as keyof typeof en);
    for (const text of texts) {
      expect(en[text]).toBeTruthy();
      expect(ro[text]).toBeTruthy();
      if (text === key) expect(within(dialog).getByText(en[text])).toBeInTheDocument();
      else expect(within(dialog).queryByText(en[text])).not.toBeInTheDocument();
    }
    // A site may work while its install is not confirmed, so the loss of its database is spelled out.
    const mayWork = "status" in overrides && (overrides.status === "installing" || overrides.status === "unconfirmed");
    expect(within(dialog).getByText(en[mayWork ? "domainDetail.uninstallAppRemovesDatabase" : "domainDetail.appKeepFilesRemoves"])).toBeInTheDocument();
    expect(within(dialog).getByRole("button", { name: /^delete$/i })).toBeEnabled();
  });

  it("promises to remove a database only when the app owns one", async () => {
    const { dialog } = await openUninstall(installedApp({ status: "failed", database_id: undefined }));
    expect(within(dialog).getByText(en["domainDetail.appKeepFilesRemovesNoDatabase"])).toBeInTheDocument();
    expect(within(dialog).queryByText(/its database/i)).not.toBeInTheDocument();
  });

  it("says that only a confirmed install loses its files", () => {
    expect(en["domainDetail.uninstallAppInstalling"]).toMatch(/if the server confirms that the app was installed/i);
    expect(ro["domainDetail.uninstallAppInstalling"]).toMatch(/dacă serverul confirmă că aplicația a fost instalată/i);
  });

  it("tells in the list that an unconfirmed install may work", async () => {
    const { dialog } = await openUninstall(installedApp({ status: "unconfirmed", database_owned: false }));
    expect(screen.getByText(en["domainDetail.appStatus.unconfirmed"])).toBeInTheDocument();
    expect(screen.getByText(en["domainDetail.appUnconfirmedHint"])).toBeInTheDocument();
    expect(within(dialog).getByText(en["domainDetail.appKeepFilesRemovesNoDatabase"])).toBeInTheDocument();
  });

  it.each([
    ["an install on a path", false, {}, "http://example.com/shop"],
    ["a domain with a certificate", true, { install_path: "" }, "https://example.com"],
    ["an install on a subdomain", true, { install_path: "", subdomain_id: "sub-1" }, "https://blog.example.com"],
  ])("links an unconfirmed install to its site: %s", async (_, ssl, overrides, url) => {
    apiMocks.domainsGet.mockResolvedValue({
      data: {
        domain: { ...baseDomain, ssl_enabled: ssl },
        subdomains: [{ id: "sub-1", domain_id: "domain-1", prefix: "blog", document_root: "public_html/blog", status: "active" }],
        emails: [], forwarders: [], redirects: [], dns_supported: true,
      },
    });
    await openUninstall(installedApp({ status: "unconfirmed", url: "", ...overrides }));
    expect(screen.getByText(url).closest("a")).toHaveAttribute("href", url);
  });

  it("shows no link for an unconfirmed install on a subdomain that is gone", async () => {
    await openUninstall(installedApp({ status: "unconfirmed", url: "", install_path: "", subdomain_id: "gone" }));
    expect(screen.queryByText(/^https?:\/\//)).not.toBeInTheDocument();
  });

  it("says that the scheduled tasks of an unconfirmed install were not set up", () => {
    expect(en["domainDetail.appUnconfirmedHint"]).toMatch(/if the app uses scheduled tasks \(cron jobs\), they were not set up/i);
    expect(ro["domainDetail.appUnconfirmedHint"]).toMatch(/dacă aplicația folosește sarcini programate \(cron\), acestea nu au fost configurate/i);
  });

  it("says afterwards that the files were kept", async () => {
    apiMocks.uninstallApp.mockResolvedValue({ data: { status: "uninstalled", files: "kept" } });
    const { user, dialog } = await openUninstall(installedApp({ status: "installing" }));
    await user.click(within(dialog).getByRole("button", { name: /delete/i }));
    await waitFor(() => expect(toast.success).toHaveBeenCalledWith(en["domainDetail.uninstallAppFilesKept"]));
  });

  it.each(["app_install_in_progress", "app_install_state_unknown"] as const)("says why nothing was removed: %s", async (code) => {
    const text = en[`errors.${code}`];
    expect(text).toBeTruthy();
    apiMocks.uninstallApp.mockRejectedValueOnce(new ApiError(text, code, 409));
    const { user, dialog } = await openUninstall(installedApp({ status: "installing" }));
    await user.click(within(dialog).getByRole("button", { name: /delete/i }));
    await waitFor(() => expect(toast.error).toHaveBeenCalledWith(text));
    expect(within(dialog).queryByRole("button", { name: keepFilesButton })).not.toBeInTheDocument();
  });

  it("does not take the second click of a double click as the choice", async () => {
    apiMocks.uninstallApp.mockRejectedValueOnce(folderUnknown()).mockResolvedValue({ data: { status: "uninstalled" } });
    const { user, dialog } = await openUninstall();

    await user.click(within(dialog).getByRole("button", { name: /delete/i }));
    const choice = await within(dialog).findByRole("button", { name: keepFilesButton });
    expect(choice).toBeDisabled();
    expect(within(dialog).getByRole("button", { name: /cancel/i })).toHaveFocus();
    await user.click(choice);
    expect(apiMocks.uninstallApp).toHaveBeenCalledTimes(1);
    expect(screen.getByRole("alertdialog")).toBeInTheDocument();

    await enabledKeepFiles(dialog);
    expect(apiMocks.uninstallApp).toHaveBeenCalledTimes(1);
  });

  it("closes the choice when the panel can delete the files after all", async () => {
    apiMocks.uninstallApp
      .mockRejectedValueOnce(folderShared())
      .mockRejectedValueOnce(new ApiError(en["errors.app_keep_files_not_needed"], "app_keep_files_not_needed", 409));
    const { user, dialog } = await openUninstall();
    await user.click(within(dialog).getByRole("button", { name: /delete/i }));
    await user.click(await enabledKeepFiles(dialog));

    await waitFor(() => expect(toast.error).toHaveBeenCalledWith(en["errors.app_keep_files_not_needed"]));
    expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument();
    expect(toast.success).not.toHaveBeenCalled();
  });

  it("drops the open choice when the page moves to another domain", async () => {
    apiMocks.domainsGet.mockImplementation((domainID: string) => Promise.resolve({
      data: {
        domain: { ...baseDomain, id: domainID, name: domainID === "domain-2" ? "second.test" : "example.com" },
        subdomains: [], emails: [], forwarders: [], redirects: [], dns_supported: true,
      },
    }));
    let refuse: (err: Error) => void = () => {};
    apiMocks.uninstallApp.mockReturnValueOnce(new Promise((_, reject) => { refuse = reject; }));
    const { user, dialog } = await openUninstall(installedApp(), { withSecondDomainLink: true });
    await user.click(within(dialog).getByRole("button", { name: /delete/i }));

    // The open dialog hides the page from the accessibility tree.
    fireEvent.click(screen.getByText("second domain"));
    await screen.findByText("second.test");
    expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument();
    await act(async () => { refuse(folderUnknown()); });
    expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument();
  });

  it.each([
    ["a database the app does not own", { database_owned: false }],
    ["a database that is no longer linked", { database_owned: true, database_id: undefined }],
  ])("does not promise to remove %s", async (_, overrides) => {
    apiMocks.uninstallApp.mockRejectedValueOnce(folderUnknown());
    const { user, dialog } = await openUninstall(installedApp(overrides));

    await user.click(within(dialog).getByRole("button", { name: /delete/i }));

    await within(dialog).findByRole("button", { name: keepFilesButton });
    expect(within(dialog).queryByText(/its database/i)).not.toBeInTheDocument();
    expect(within(dialog).getByText(/no database will be deleted/i)).toBeInTheDocument();
  });

  it("changes nothing when the keep-files choice is cancelled", async () => {
    apiMocks.uninstallApp.mockRejectedValueOnce(folderUnknown());
    const { user, dialog } = await openUninstall();
    await user.click(within(dialog).getByRole("button", { name: /delete/i }));
    await within(dialog).findByRole("button", { name: keepFilesButton });

    await user.click(within(dialog).getByRole("button", { name: /cancel/i }));

    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(apiMocks.uninstallApp).toHaveBeenCalledTimes(1);

    // Opening the uninstall again starts from the normal choice.
    await user.click(screen.getByRole("button", { name: /^uninstall$/i }));
    const again = await screen.findByRole("alertdialog");
    expect(within(again).getByRole("button", { name: /delete/i })).toBeInTheDocument();
    expect(within(again).queryByRole("button", { name: keepFilesButton })).not.toBeInTheDocument();
  });

  it("reports any other uninstall error as before", async () => {
    apiMocks.uninstallApp.mockRejectedValueOnce(
      new ApiError(en["errors.uninstall_incomplete_retry"], "uninstall_incomplete_retry", 502),
    );
    const { user, dialog } = await openUninstall();

    await user.click(within(dialog).getByRole("button", { name: /delete/i }));

    await waitFor(() => expect(toast.error).toHaveBeenCalledWith(en["errors.uninstall_incomplete_retry"]));
    expect(within(dialog).queryByRole("button", { name: keepFilesButton })).not.toBeInTheDocument();
    expect(within(dialog).getByRole("button", { name: /delete/i })).toBeEnabled();
    expect(apiMocks.uninstallApp).toHaveBeenCalledTimes(1);
  });

  it("keeps the keep-files choice open when it fails too", async () => {
    apiMocks.uninstallApp
      .mockRejectedValueOnce(folderUnknown())
      .mockRejectedValueOnce(new ApiError(en["errors.uninstall_incomplete_retry"], "uninstall_incomplete_retry", 502));
    const { user, dialog } = await openUninstall();
    await user.click(within(dialog).getByRole("button", { name: /delete/i }));
    await user.click(await enabledKeepFiles(dialog));

    await waitFor(() => expect(toast.error).toHaveBeenCalledWith(en["errors.uninstall_incomplete_retry"]));
    expect(screen.getByRole("alertdialog")).toBeInTheDocument();
    expect(within(dialog).getByRole("button", { name: keepFilesButton })).toBeEnabled();
    expect(apiMocks.uninstallApp).toHaveBeenCalledTimes(2);
    expect(apiMocks.uninstallApp).toHaveBeenLastCalledWith("domain-1", "install-1", { keepFiles: true });
  });

  it("offers the keep-files choice in Romanian", async () => {
    await i18n.changeLanguage("ro");
    try {
      apiMocks.uninstallApp.mockRejectedValueOnce(folderUnknown());
      const { user, dialog } = await openUninstallRo();
      await user.click(within(dialog).getByRole("button", { name: ro["common.delete"] }));
      expect(await within(dialog).findByRole("button", { name: ro["domainDetail.appKeepFilesAction"] })).toBeInTheDocument();
      expect(within(dialog).getByText(ro["domainDetail.appKeepFilesReasonUnknown"], { exact: false })).toBeInTheDocument();
    } finally {
      await i18n.changeLanguage("en");
    }
  });

  async function openUninstallRo() {
    apiMocks.listInstalledApps.mockResolvedValue({ data: { apps: [installedApp()] } });
    const user = userEvent.setup();
    renderDomainDetailPage();
    await screen.findByText("example.com");
    await user.click(screen.getByRole("tab", { name: ro["domainDetail.apps"] }));
    await user.click(await screen.findByRole("button", { name: ro["domainDetail.appsUninstall"] }));
    const dialog = await screen.findByRole("alertdialog");
    return { user, dialog };
  }
});

describe("DomainDetailPage DNS table", () => {
  const longRecordName = `default._domainkey.${"a".repeat(63)}.${"b".repeat(63)}.example.com`;

  beforeEach(() => {
    apiMocks.dnsListRecords.mockResolvedValue({
      data: [
        {
          id: "dns-1",
          type: "TXT",
          name: longRecordName,
          content:
            "v=DKIM1; k=rsa; p=MIIBIjANBgkqhkiG9w0BAQEFAAOCAQ8AMIIBCgKCAQEAwQ3n7Zc0Vn2m5r8kQqB1oLd9sT7yU2xW4pJ6hG8fA1cE5vN0iR3bK9mD2sX7tY4uZ6wP8qL1jH5nC3vB7dF9gA0kM2pR4tS6yU8wX1zQ3eR5tY7uI9oP2aS4dF6gH8jK0lZ",
          ttl: 3600,
          priority: 0,
        },
      ],
    });
  });

  it("wraps long record fields, pins actions, and opens the delete dialog", async () => {
    const user = userEvent.setup();
    renderDomainDetailPage();

    await user.click(await screen.findByRole("tab", { name: /^dns/i }));

    const contentCell = await screen.findByText(/^v=DKIM1;/);
    const row = contentCell.closest("tr");
    expect(row).not.toBeNull();
    expect(row).toHaveClass("group");

    const nameCell = within(row as HTMLElement).getByText(longRecordName);
    expect(nameCell).toHaveClass("max-w-xs", "whitespace-normal", "break-all");
    expect(nameCell).not.toHaveClass("whitespace-nowrap");
    expect(contentCell).toHaveClass("max-w-md", "whitespace-normal", "break-all");
    expect(contentCell).not.toHaveClass("whitespace-nowrap");

    const actionsHeader = screen.getByRole("columnheader", { name: /actions/i });
    expect(actionsHeader).toHaveClass("sticky", "right-0", "z-10");
    expect(actionsHeader.closest("[data-slot=table-container]")).toHaveClass("overflow-x-auto");

    const deleteButton = within(row as HTMLElement).getByRole("button");
    expect(deleteButton.closest("td")).toHaveClass(
      "sticky",
      "right-0",
      "z-10",
      "group-hover:bg-muted/50",
    );

    await user.click(deleteButton);
    expect(await screen.findByRole("alertdialog")).toHaveTextContent(`TXT ${longRecordName}`);
  });
});

// Saving sends the whole policy, so a failed load must not leave a form of
// defaults that would switch protection off on save.
describe("DomainDetailPage hotlink protection", () => {
  const stored: DomainHotlinkProtection = {
    enabled: true, allowed_hosts: ["cdn.example.com"], protected_extensions: ["jpg"],
    allow_empty_referer: false, redirect_url: "",
  };

  function mockDomainRoutes() {
    apiMocks.domainsGet.mockImplementation((domainID: string) => Promise.resolve({
      data: {
        domain: { ...baseDomain, id: domainID, name: domainID === "domain-2" ? "second.test" : "example.com" },
        subdomains: [], emails: [], forwarders: [], redirects: [], dns_supported: true,
      },
    }));
  }

  function hotlinkForm() {
    return within(screen.getByLabelText("Enable hotlink protection").closest("form") as HTMLElement);
  }

  it("keeps the form hidden until the policy loads", async () => {
    const user = userEvent.setup();
    let resolveLoad!: (value: { data: DomainHotlinkProtection }) => void;
    const load = new Promise<{ data: DomainHotlinkProtection }>((resolve) => { resolveLoad = resolve; });
    apiMocks.hotlinkGet.mockReturnValue(load);
    renderDomainDetailPage();

    await screen.findByText("example.com");
    await user.click(screen.getByRole("tab", { name: /site controls/i }));
    expect(screen.queryByLabelText("Enable hotlink protection")).not.toBeInTheDocument();
    expect(apiMocks.hotlinkSet).not.toHaveBeenCalled();

    await act(async () => { resolveLoad({ data: stored }); await load; });

    expect(await screen.findByDisplayValue("cdn.example.com")).toBeInTheDocument();
    expect(screen.getByLabelText("Enable hotlink protection")).toBeChecked();
  });

  it.each(["missing policy", "empty error"])("allows retry after a load with %s", async (failure) => {
    const user = userEvent.setup();
    if (failure === "missing policy") apiMocks.hotlinkGet.mockResolvedValueOnce({});
    else apiMocks.hotlinkGet.mockRejectedValueOnce(new Error(""));
    apiMocks.hotlinkGet.mockResolvedValue({ data: stored });
    renderDomainDetailPage();

    await screen.findByText("example.com");
    await user.click(screen.getByRole("tab", { name: /site controls/i }));
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Could not load the hotlink protection settings");
    expect(screen.queryByLabelText("Enable hotlink protection")).not.toBeInTheDocument();
    expect(apiMocks.hotlinkSet).not.toHaveBeenCalled();

    await user.click(within(alert).getByRole("button", { name: "Retry" }));

    expect(await screen.findByDisplayValue("cdn.example.com")).toBeInTheDocument();
    expect(hotlinkForm().getByRole("button", { name: /save/i })).toBeEnabled();
  });

  it.each(["success", "failure"])("ignores a stale load %s after navigation", async (outcome) => {
    const user = userEvent.setup();
    let resolveLoad!: (value: { data: DomainHotlinkProtection }) => void;
    let rejectLoad!: (reason: Error) => void;
    const load = new Promise<{ data: DomainHotlinkProtection }>((resolve, reject) => {
      resolveLoad = resolve;
      rejectLoad = reject;
    });
    mockDomainRoutes();
    apiMocks.hotlinkGet.mockReturnValueOnce(load).mockResolvedValue({ data: stored });
    renderDomainDetailPage({ withSecondDomainLink: true });

    await screen.findByText("example.com");
    await user.click(screen.getByRole("tab", { name: /site controls/i }));
    await user.click(screen.getByRole("link", { name: /second domain/i }));
    await screen.findByText("second.test");
    await screen.findByDisplayValue("cdn.example.com");

    await act(async () => {
      if (outcome === "success") resolveLoad({ data: { ...stored, enabled: false } });
      else rejectLoad(new Error("old request failed"));
      await load.catch(() => {});
    });

    expect(screen.getByLabelText("Enable hotlink protection")).toBeChecked();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it.each(["success", "failure"])("preserves edits when an unrelated save would trigger a hotlink load %s", async (outcome) => {
    const user = userEvent.setup();
    apiMocks.hotlinkGet.mockResolvedValueOnce({ data: stored });
    if (outcome === "success") apiMocks.hotlinkGet.mockResolvedValue({ data: stored });
    else apiMocks.hotlinkGet.mockRejectedValue(new Error("request failed"));
    apiMocks.errorPagesSet.mockResolvedValue({});
    apiMocks.hotlinkSet.mockImplementation((_domainID: string, policy: DomainHotlinkProtection) => Promise.resolve({ data: policy }));
    renderDomainDetailPage();

    await screen.findByText("example.com");
    await user.click(screen.getByRole("tab", { name: /site controls/i }));
    const hosts = await screen.findByDisplayValue("cdn.example.com");
    await user.clear(hosts);
    await user.type(hosts, "media.example.com");
    await user.click(screen.getByRole("tab", { name: /error pages/i }));
    const editor = screen.getByPlaceholderText("<h1>Page not found</h1>");
    await user.type(editor, "<h1>Missing page</h1>");
    await user.click(within(editor.closest("form") as HTMLElement).getByRole("button", { name: /save/i }));
    await waitFor(() => expect(apiMocks.domainsGet).toHaveBeenCalledTimes(2));
    await user.click(screen.getByRole("tab", { name: /site controls/i }));

    expect(await screen.findByDisplayValue("media.example.com")).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    await user.click(hotlinkForm().getByRole("button", { name: /save/i }));
    await waitFor(() => expect(apiMocks.hotlinkSet).toHaveBeenCalledWith("domain-1", {
      ...stored, allowed_hosts: ["media.example.com"],
    }));
  });

  it("does not let an old unrelated save invalidate the current policy load", async () => {
    const user = userEvent.setup();
    let resolveSave!: (value: object) => void;
    let resolveLoad!: (value: { data: DomainHotlinkProtection }) => void;
    const save = new Promise((resolve) => { resolveSave = resolve; });
    const load = new Promise<{ data: DomainHotlinkProtection }>((resolve) => { resolveLoad = resolve; });
    mockDomainRoutes();
    apiMocks.hotlinkGet.mockResolvedValueOnce({ data: stored }).mockReturnValueOnce(load).mockResolvedValue({ data: stored });
    apiMocks.errorPagesSet.mockReturnValue(save);
    renderDomainDetailPage({ withSecondDomainLink: true });

    await screen.findByText("example.com");
    await user.click(screen.getByRole("tab", { name: /error pages/i }));
    const editor = screen.getByPlaceholderText("<h1>Page not found</h1>");
    await user.type(editor, "<h1>Missing page</h1>");
    await user.click(within(editor.closest("form") as HTMLElement).getByRole("button", { name: /save/i }));
    await waitFor(() => expect(apiMocks.errorPagesSet).toHaveBeenCalledWith("domain-1", 404, "<h1>Missing page</h1>"));
    await user.click(screen.getByRole("link", { name: /second domain/i }));
    await screen.findByText("second.test");
    await user.click(screen.getByRole("tab", { name: /site controls/i }));
    expect(screen.queryByLabelText("Enable hotlink protection")).not.toBeInTheDocument();

    await act(async () => { resolveSave({}); await save; });
    await waitFor(() => expect(apiMocks.domainsGet).toHaveBeenCalledTimes(3));
    await act(async () => {
      resolveLoad({ data: { ...stored, allowed_hosts: ["second.test"] } });
      await load;
    });

    expect(await screen.findByDisplayValue("second.test")).toBeInTheDocument();
    expect(hotlinkForm().getByRole("button", { name: /save/i })).toBeEnabled();
  });

  it("keeps a completed save and its busy state scoped to its domain", async () => {
    const user = userEvent.setup();
    let resolveFirstSave!: (value: { data: DomainHotlinkProtection }) => void;
    let resolveSecondSave!: (value: { data: DomainHotlinkProtection }) => void;
    const firstSave = new Promise<{ data: DomainHotlinkProtection }>((resolve) => { resolveFirstSave = resolve; });
    const secondSave = new Promise<{ data: DomainHotlinkProtection }>((resolve) => { resolveSecondSave = resolve; });
    mockDomainRoutes();
    apiMocks.hotlinkGet.mockResolvedValue({ data: stored });
    apiMocks.hotlinkSet.mockReturnValueOnce(firstSave).mockReturnValueOnce(secondSave);
    renderDomainDetailPage({ withSecondDomainLink: true });

    await screen.findByText("example.com");
    await user.click(screen.getByRole("tab", { name: /site controls/i }));
    await screen.findByDisplayValue("cdn.example.com");
    await user.click(screen.getByLabelText("Enable hotlink protection"));
    await user.click(hotlinkForm().getByRole("button", { name: /save/i }));
    await waitFor(() => expect(apiMocks.hotlinkSet).toHaveBeenCalledWith("domain-1", { ...stored, enabled: false }));

    await user.click(screen.getByRole("link", { name: /second domain/i }));
    await screen.findByText("second.test");
    await screen.findByDisplayValue("cdn.example.com");
    const saveButton = hotlinkForm().getByRole("button", { name: /save/i });
    expect(saveButton).toBeEnabled();
    await user.click(saveButton);
    await waitFor(() => expect(apiMocks.hotlinkSet).toHaveBeenCalledWith("domain-2", stored));
    expect(saveButton).toBeDisabled();

    await act(async () => { resolveFirstSave({ data: { ...stored, enabled: false } }); await firstSave; });

    expect(screen.getByLabelText("Enable hotlink protection")).toBeChecked();
    expect(saveButton).toBeDisabled();

    await act(async () => { resolveSecondSave({ data: stored }); await secondSave; });

    await waitFor(() => expect(saveButton).toBeEnabled());
    expect(screen.getByLabelText("Enable hotlink protection")).toBeChecked();
  });

  it("ignores a save response after leaving and returning to the same domain", async () => {
    const user = userEvent.setup();
    let resolveSave!: (value: { data: DomainHotlinkProtection }) => void;
    const save = new Promise<{ data: DomainHotlinkProtection }>((resolve) => { resolveSave = resolve; });
    mockDomainRoutes();
    apiMocks.hotlinkGet.mockResolvedValue({ data: stored });
    apiMocks.hotlinkSet.mockReturnValue(save);
    renderDomainDetailPage({ withSecondDomainLink: true });

    await screen.findByText("example.com");
    await user.click(screen.getByRole("tab", { name: /site controls/i }));
    await screen.findByDisplayValue("cdn.example.com");
    await user.click(screen.getByLabelText("Enable hotlink protection"));
    await user.click(hotlinkForm().getByRole("button", { name: /save/i }));
    await waitFor(() => expect(apiMocks.hotlinkSet).toHaveBeenCalledTimes(1));
    await user.click(screen.getByRole("link", { name: /second domain/i }));
    await screen.findByText("second.test");
    await user.click(screen.getByRole("link", { name: /first domain/i }));
    await screen.findByText("example.com");
    await waitFor(() => expect(apiMocks.hotlinkGet).toHaveBeenCalledTimes(3));
    await screen.findByDisplayValue("cdn.example.com");

    await act(async () => { resolveSave({ data: { ...stored, enabled: false } }); await save; });

    expect(screen.getByLabelText("Enable hotlink protection")).toBeChecked();
    expect(hotlinkForm().getByRole("button", { name: /save/i })).toBeEnabled();
  });

  it("keeps edits after a failed save and uses the confirmed policy after retry", async () => {
    const user = userEvent.setup();
    let rejectSave!: (reason: Error) => void;
    const save = new Promise((_, reject) => { rejectSave = reject; });
    apiMocks.hotlinkGet.mockResolvedValue({ data: stored });
    const confirmed = { ...stored, allowed_hosts: ["media.example.com"], protected_extensions: ["png"] };
    apiMocks.hotlinkSet.mockReturnValueOnce(save).mockResolvedValue({ data: confirmed });
    renderDomainDetailPage();

    await screen.findByText("example.com");
    await user.click(screen.getByRole("tab", { name: /site controls/i }));
    const hosts = await screen.findByDisplayValue("cdn.example.com");
    const extensions = screen.getByDisplayValue("jpg");
    await user.clear(hosts);
    await user.type(hosts, "MEDIA.EXAMPLE.COM");
    await user.clear(extensions);
    await user.type(extensions, ".PNG");
    await user.click(hotlinkForm().getByRole("button", { name: /save/i }));
    await waitFor(() => expect(apiMocks.hotlinkSet).toHaveBeenCalledTimes(1));
    expect(hosts).toBeDisabled();
    expect(screen.getByLabelText("Enable hotlink protection")).toBeDisabled();

    await act(async () => { rejectSave(new Error("save failed")); await save.catch(() => {}); });

    expect(hosts).toHaveValue("MEDIA.EXAMPLE.COM");
    expect(extensions).toHaveValue(".PNG");
    expect(hosts).toBeEnabled();
    await user.click(hotlinkForm().getByRole("button", { name: /save/i }));

    await waitFor(() => expect(apiMocks.hotlinkSet).toHaveBeenCalledTimes(2));
    expect(apiMocks.hotlinkSet).toHaveBeenLastCalledWith("domain-1", {
      ...stored, allowed_hosts: ["MEDIA.EXAMPLE.COM"], protected_extensions: [".PNG"],
    });
    await waitFor(() => expect(hosts).toHaveValue("media.example.com"));
    expect(extensions).toHaveValue("png");
  });

  it("shows a failed load instead of a form of defaults", async () => {
    const user = userEvent.setup();
    const stored = {
      enabled: true, allowed_hosts: ["cdn.example.com"], protected_extensions: ["jpg"],
      allow_empty_referer: false, redirect_url: "",
    };
    apiMocks.hotlinkGet
      .mockRejectedValueOnce(new Error("request failed"))
      .mockResolvedValueOnce({ data: stored });
    apiMocks.hotlinkSet.mockResolvedValue({ data: stored });
    renderDomainDetailPage();

    await screen.findByText("example.com");
    await user.click(screen.getByRole("tab", { name: /site controls/i }));
    const alert = await screen.findByText("Could not load the hotlink protection settings: request failed");
    expect(screen.queryByLabelText("Enable hotlink protection")).not.toBeInTheDocument();

    await user.click(within(alert.closest("[role=alert]") as HTMLElement).getByRole("button", { name: "Retry" }));
    expect(await screen.findByDisplayValue("cdn.example.com")).toBeInTheDocument();
    const form = screen.getByLabelText("Enable hotlink protection").closest("form") as HTMLElement;
    await user.click(within(form).getByRole("button", { name: /save/i }));

    await waitFor(() => expect(apiMocks.hotlinkSet).toHaveBeenCalled());
    expect(apiMocks.hotlinkSet.mock.calls[0]).toEqual(["domain-1", {
      enabled: true, allowed_hosts: ["cdn.example.com"], protected_extensions: ["jpg"],
      allow_empty_referer: false, redirect_url: "",
    }]);
  });
});

describe("DomainDetailPage nameservers", () => {
  const fleet = ["ns1.fleet.example.net", "ns2.fleet.example.net"];
  // Check times relative to now, so "Checked ... ago" holds on any date.
  const minutesAgo = (minutes: number) => new Date(Date.now() - minutes * 60_000).toISOString();
  const pointedView = {
    domain_id: "domain-1",
    name: "example.com",
    status: "pointed",
    observed_ns: fleet,
    sole_parent: false,
    checked_at: minutesAgo(5),
    stale: false,
    error: "",
  };

  beforeEach(() => {
    vi.mocked(toast.error).mockReset();
    apiMocks.nameserversList.mockResolvedValue({ data: { configured: true, nameservers: fleet, domains: [pointedView] } });
    apiMocks.nameserversGet.mockResolvedValue({ data: { ...pointedView, status: "unknown", observed_ns: [], checked_at: minutesAgo(65) } });
  });

  async function openDnsTab() {
    const user = userEvent.setup();
    renderDomainDetailPage();
    await user.click(await screen.findByRole("tab", { name: /^dns/i }));
    return user;
  }

  it("shows the names to set, the status, the last check and Check now on the DNS tab", async () => {
    apiMocks.nameserversCheckNow.mockResolvedValue({ data: pointedView });
    const user = await openDnsTab();

    expect(await screen.findByText("Unknown")).toBeInTheDocument();
    expect(apiMocks.nameserversGet).toHaveBeenCalledWith("domain-1");
    expect(screen.getByText("Set these nameservers at your domain registrar.")).toBeInTheDocument();
    for (const name of fleet) {
      expect(screen.getByRole("button", { name: `Copy ${name}` })).toBeInTheDocument();
    }
    expect(screen.getByText(/^Checked .+ ago$/)).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "Check now" }));

    expect(await screen.findByText("Pointed here")).toBeInTheDocument();
    expect(apiMocks.nameserversCheckNow).toHaveBeenCalledWith("domain-1");
    expect(screen.queryByText("Unknown")).not.toBeInTheDocument();
  });

  it("tells the user when to retry a rate-limited check", async () => {
    apiMocks.nameserversCheckNow.mockRejectedValue(new ApiError("Too Many Requests", "", 429, 42));
    const user = await openDnsTab();

    await user.click(await screen.findByRole("button", { name: "Check now" }));

    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("Checked recently. Try again in 42 seconds."));
    expect(screen.getByText("Unknown")).toBeInTheDocument();
  });

  it("leaves the panel out when the domain's node does not serve DNS", async () => {
    apiMocks.domainsGet.mockResolvedValue({
      data: { domain: baseDomain, subdomains: [], emails: [], forwarders: [], redirects: [], dns_supported: false },
    });
    await openDnsTab();

    expect(await screen.findByText(i18n.t("domainDetail.dnsNotServedTitle"))).toBeInTheDocument();
    await act(() => Promise.resolve());
    expect(screen.queryByText("Your nameservers")).not.toBeInTheDocument();
    expect(screen.queryByText("Set these nameservers at your domain registrar.")).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Check now" })).not.toBeInTheDocument();
    expect(apiMocks.nameserversList).not.toHaveBeenCalled();
    expect(apiMocks.nameserversGet).not.toHaveBeenCalled();
    expect(apiMocks.nameserversCheckNow).not.toHaveBeenCalled();
  });

  it("shows a neutral note when nameservers are not configured", async () => {
    apiMocks.nameserversList.mockResolvedValue({ data: { configured: false, nameservers: [], domains: [] } });
    await openDnsTab();

    expect(await screen.findByText("Nameservers are not set up on this server yet.")).toBeInTheDocument();
    expect(apiMocks.nameserversGet).not.toHaveBeenCalled();
    expect(screen.queryByRole("button", { name: "Check now" })).not.toBeInTheDocument();
  });
});

describe("DomainDetailPage ownership verification", () => {
  it("asks for verification only while the domain is unverified", async () => {
    const unverified = { ...baseDomain, ownership_verified_at: undefined, ownership_verified_via: undefined };
    apiMocks.domainsGet.mockResolvedValue({
      data: { domain: unverified, subdomains: [], emails: [], forwarders: [], redirects: [], dns_supported: true },
    });
    apiMocks.ownershipCheckNow.mockResolvedValue({ data: {
      domain_id: "domain-1", name: "example.com", verified: true, via: "txt", verified_at: "2026-12-17T10:00:00Z",
      txt_name: "_phpanel-verify.example.com", txt_value: "phpanel-verify=0123abcd",
    } });
    const user = userEvent.setup();
    renderDomainDetailPage();

    expect(await screen.findByText("Verify that you own this domain")).toBeInTheDocument();
    expect(apiMocks.ownershipGet).toHaveBeenCalledWith("domain-1");
    await user.click(screen.getByRole("button", { name: "Check now" }));
    await waitFor(() => expect(screen.queryByText("Verify that you own this domain")).not.toBeInTheDocument());
  });

  it("leaves a verified domain alone", async () => {
    renderDomainDetailPage();
    expect(await screen.findByText("example.com", { selector: "h1, h2" })).toBeInTheDocument();
    await act(() => Promise.resolve());
    expect(apiMocks.ownershipGet).not.toHaveBeenCalled();
    expect(screen.queryByText("Verify that you own this domain")).not.toBeInTheDocument();
  });
});

describe("DomainDetailPage load failure", () => {
  it("shows the error with a retry instead of loading forever", async () => {
    apiMocks.domainsGet.mockRejectedValueOnce(new ApiError("Domain not found", "domain_not_found", 404));
    const user = userEvent.setup();
    renderDomainDetailPage();

    expect(await screen.findByRole("alert")).toHaveTextContent("Domain not found");
    expect(screen.queryByText("Loading...")).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Back" })).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "Retry" }));

    expect(await screen.findByText("example.com")).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("says the domain was not found when the answer carries no domain", async () => {
    apiMocks.domainsGet.mockResolvedValueOnce({});
    renderDomainDetailPage();

    expect(await screen.findByText("Domain not found")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Back" })).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("keeps the loaded page when a refresh fails and does not carry that error to another domain", async () => {
    const detail = (domain: object) => ({ data: { domain, subdomains: [], emails: [], forwarders: [], redirects: [], dns_supported: true } });
    let finishSecond!: (value: object) => void;
    apiMocks.subdomainsAdd.mockResolvedValue({ data: {} });
    const user = userEvent.setup();
    renderDomainDetailPage({ withSecondDomainLink: true });

    const prefix = await screen.findByPlaceholderText("www");
    apiMocks.domainsGet.mockRejectedValueOnce(new Error("Service unavailable"));
    await user.type(prefix, "blog");
    await user.click(within(prefix.closest("form") as HTMLElement).getByRole("button", { name: "Add" }));
    await waitFor(() => expect(apiMocks.domainsGet).toHaveBeenCalledTimes(2));
    await act(() => Promise.resolve());
    expect(screen.getByRole("heading", { name: "example.com" })).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();

    apiMocks.domainsGet.mockImplementationOnce(() => new Promise((resolve) => { finishSecond = resolve; }));
    await user.click(screen.getByRole("link", { name: "second domain" }));
    await waitFor(() => expect(apiMocks.domainsGet).toHaveBeenCalledWith("domain-2"));
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();

    await act(async () => { finishSecond(detail({ ...baseDomain, id: "domain-2", name: "second.example" })); });
    expect(await screen.findByRole("heading", { name: "second.example" })).toBeInTheDocument();
  });
});

// A failed read must not look like "nothing configured".
describe("DomainDetailPage failed tab loads", () => {
  it.each([
    { tab: /^dns/i, mock: "dnsListRecords", empty: "No DNS records yet. Add NS / A / MX records as needed." },
    { tab: /^protected folders/i, mock: "protectedDirectoriesList", empty: "No protected folders yet" },
    { tab: /^error pages/i, mock: "errorPagesList", empty: "No custom error pages yet" },
    { tab: /^site controls/i, mock: "ipRulesList", empty: "No IP rules yet" },
    { tab: /^site controls/i, mock: "directoryIndexRulesList", empty: "No folder rules yet" },
    { tab: /^site controls/i, mock: "directoryIndexGet", empty: "Server default" },
    { tab: /^logs/i, mock: "domainLogsErrors", empty: "No recent errors" },
    { tab: /^apps/i, mock: "listInstallableApps", empty: "No apps are available to install." },
  ] as const)("shows the $mock failure with a retry", async ({ tab, mock, empty }) => {
    const working = apiMocks[mock].getMockImplementation();
    apiMocks[mock].mockRejectedValueOnce(new Error("The server did not answer"));
    const user = userEvent.setup();
    renderDomainDetailPage();

    await user.click(await screen.findByRole("tab", { name: tab }));

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("The server did not answer");
    expect(screen.queryByText(empty)).not.toBeInTheDocument();

    apiMocks[mock].mockImplementation(working!);
    await user.click(within(alert).getByRole("button", { name: "Retry" }));

    await waitFor(() => expect(screen.queryByRole("alert")).not.toBeInTheDocument());
    expect(apiMocks[mock]).toHaveBeenCalledTimes(2);
  });

  it.each(["wordPressStatus", "listInstalledApps"] as const)("reports a failed %s read on the apps tab", async (mock) => {
    apiMocks[mock].mockRejectedValue(new Error("The server did not answer"));
    const user = userEvent.setup();
    renderDomainDetailPage();

    await user.click(await screen.findByRole("tab", { name: /^apps/i }));

    expect(await screen.findByRole("alert")).toHaveTextContent("The server did not answer");
  });

  it("reports a failed error log refresh and stops the button while it runs", async () => {
    let finish!: (value: { data: { domain: string; lines: string[] } }) => void;
    const user = userEvent.setup();
    renderDomainDetailPage();
    await user.click(await screen.findByRole("tab", { name: /^logs/i }));
    expect(await screen.findByText("No recent errors")).toBeInTheDocument();

    apiMocks.domainLogsErrors.mockRejectedValueOnce(new Error("Could not connect to the server"));
    await user.click(screen.getByRole("button", { name: /refresh error log/i }));
    expect(await screen.findByRole("alert")).toHaveTextContent("Could not connect to the server");
    expect(screen.queryByText("No recent errors")).not.toBeInTheDocument();

    apiMocks.domainLogsErrors.mockImplementationOnce(() => new Promise((resolve) => { finish = resolve; }));
    await user.click(screen.getByRole("button", { name: /refresh error log/i }));
    expect(screen.getByRole("button", { name: /refresh error log/i })).toBeDisabled();
    await act(async () => { finish({ data: { domain: "example.com", lines: ["PHP Fatal error"] } }); });

    expect(await screen.findByText("PHP Fatal error")).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: /refresh error log/i })).toBeEnabled();
  });
});

describe("DomainDetailPage subdomain form", () => {
  it("sends the folder it suggests when the website folder is left blank", async () => {
    apiMocks.subdomainsAdd.mockResolvedValue({ data: {} });
    const user = userEvent.setup();
    renderDomainDetailPage();

    const prefix = await screen.findByPlaceholderText("www");
    await user.type(prefix, "blog");
    expect(screen.getByPlaceholderText("public_html/blog")).toHaveValue("");
    await user.type(prefix, "2");
    expect(screen.getByPlaceholderText("public_html/blog2")).toHaveValue("");
    await user.click(within(prefix.closest("form") as HTMLElement).getByRole("button", { name: "Add" }));

    await waitFor(() => expect(apiMocks.subdomainsAdd).toHaveBeenCalledWith("domain-1", { prefix: "blog2", document_root: "public_html/blog2" }));
  });

  it("explains a rejected folder in plain words", () => {
    expect(i18n.t("errors.invalid_document_root")).toBe("Enter a folder inside your home folder, such as public_html/blog");
  });
});

describe("DomainDetailPage add forms", () => {
  beforeEach(() => {
    vi.mocked(toast.success).mockReset();
    vi.mocked(toast.error).mockReset();
  });

  it("sends a DNS record once while the request is in flight", async () => {
    let finish!: (value: { data: object }) => void;
    apiMocks.dnsCreateRecord.mockImplementation(() => new Promise((resolve) => { finish = resolve; }));
    const user = userEvent.setup();
    renderDomainDetailPage();
    await user.click(await screen.findByRole("tab", { name: /^dns/i }));

    const name = screen.getByPlaceholderText("@");
    const form = name.closest("form") as HTMLElement;
    await user.type(name, "www");
    await user.type(screen.getByPlaceholderText("1.2.3.4"), "203.0.113.7");
    await user.click(within(form).getByRole("button", { name: "Add" }));

    const pending = within(form).getByRole("button", { name: "Saving..." });
    expect(pending).toBeDisabled();
    await user.click(pending);
    await user.type(name, "{Enter}");
    expect(apiMocks.dnsCreateRecord).toHaveBeenCalledTimes(1);

    await act(async () => { finish({ data: {} }); });
    expect(within(form).getByRole("button", { name: "Add" })).toBeInTheDocument();
    expect(toast.success).toHaveBeenCalledWith("DNS record added");
  });

  it("shows a refused CAA record under the content field", async () => {
    apiMocks.dnsCreateRecord.mockRejectedValueOnce(
      new ApiError("This CAA record is not valid: unquoted ';' in value", "invalid_caa_record", 422),
    );
    const user = userEvent.setup();
    installRadixSelectDOMStubs();
    renderDomainDetailPage();
    await user.click(await screen.findByRole("tab", { name: /^dns/i }));
    await user.click(screen.getByRole("combobox", { name: "Type" }));
    await user.click(await screen.findByRole("option", { name: "CAA" }));

    const content = screen.getByPlaceholderText('0 issue "letsencrypt.org"');
    await user.type(screen.getByPlaceholderText("@"), "@");
    await user.type(content, "0 issue x;y");
    await user.click(within(content.closest("form") as HTMLElement).getByRole("button", { name: "Add" }));

    expect(await screen.findByText("This CAA record is not valid: unquoted ';' in value")).toBeInTheDocument();
    expect(content).toHaveAttribute("aria-invalid", "true");
    expect(toast.error).not.toHaveBeenCalled();

    await user.type(content, "z");
    expect(screen.queryByText("This CAA record is not valid: unquoted ';' in value")).not.toBeInTheDocument();
  });

  it("lets the form be used again after a failed add", async () => {
    apiMocks.subdomainsAdd.mockRejectedValueOnce(new Error("Subdomain already exists")).mockResolvedValue({ data: {} });
    const user = userEvent.setup();
    renderDomainDetailPage();

    const prefix = await screen.findByPlaceholderText("www");
    const add = within(prefix.closest("form") as HTMLElement).getByRole("button", { name: "Add" });
    await user.type(prefix, "blog");
    await user.click(add);
    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("Subdomain already exists"));
    await user.click(add);

    await waitFor(() => expect(apiMocks.subdomainsAdd).toHaveBeenCalledTimes(2));
  });
});

describe("DomainDetailPage delete confirmations", () => {
  beforeEach(() => {
    vi.mocked(toast.success).mockReset();
    vi.mocked(toast.error).mockReset();
    apiMocks.protectedDirectoriesList.mockResolvedValue({
      data: [{ id: "dir-1", path: "/private", realm: "Staff", users: [{ username: "ana" }] }],
    });
    apiMocks.errorPagesList.mockResolvedValue({
      data: [{ id: "page-404", account_id: "account-1", domain_id: "domain-1", status_code: 404, content_html: "<h1>Gone</h1>", created_at: "", updated_at: "" }],
    });
    apiMocks.ipRulesList.mockResolvedValue({ data: [{ id: "rule-1", cidr: "203.0.113.7", action: "deny" }] });
    apiMocks.directoryIndexRulesList.mockResolvedValue({ data: [{ id: "dir-rule-1", path: "/downloads", mode: "enabled" }] });
  });

  it.each([
    { tab: /^protected folders/i, row: "/private", mock: "protectedDirectoriesDelete", args: ["dir-1"], title: "/private", consequence: /no longer ask for a password/i, toastText: "Folder protection removed" },
    { tab: /^error pages/i, row: "<h1>Gone</h1>", mock: "errorPagesDelete", args: ["domain-1", 404], title: "404 error page", consequence: /default error page/i, toastText: "Error page deleted" },
    { tab: /^site controls/i, row: "203.0.113.7", mock: "ipRulesDelete", args: ["rule-1"], title: "203.0.113.7", consequence: /stops applying/i, toastText: "IP rule deleted" },
    { tab: /^site controls/i, row: "/downloads", mock: "directoryIndexRulesDelete", args: ["dir-rule-1"], title: "/downloads", consequence: /site-wide listing setting/i, toastText: "Folder rule deleted" },
  ] as const)("asks before deleting $title", async ({ tab, row, mock, args, title, consequence, toastText }) => {
    apiMocks[mock].mockResolvedValue({ data: {} });
    const user = userEvent.setup();
    renderDomainDetailPage();
    await user.click(await screen.findByRole("tab", { name: tab }));

    // The error page editor repeats the HTML, so take the match that sits in a table row.
    const tableRow = (await screen.findAllByText(row)).map((el) => el.closest("tr")).find(Boolean) as HTMLElement;
    await user.click(within(tableRow).getByRole("button", { name: "Delete" }));

    const dialog = await screen.findByRole("alertdialog");
    expect(dialog).toHaveTextContent(`Delete "${title}"?`);
    expect(dialog).toHaveTextContent(consequence);
    expect(apiMocks[mock]).not.toHaveBeenCalled();

    await user.click(within(dialog).getByRole("button", { name: "Delete" }));

    await waitFor(() => expect(apiMocks[mock]).toHaveBeenCalledWith(...args));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(toast.success).toHaveBeenCalledTimes(1);
    expect(toast.success).toHaveBeenCalledWith(toastText);
  });

  it("says which stored protected folder is not protected", async () => {
    apiMocks.protectedDirectoriesList.mockResolvedValue({ data: [
      { id: "dir-1", path: "/private", realm: "Staff", users: [] },
      { id: "dir-2", path: "/my files", realm: "Staff", users: [], not_applied: true },
    ] });
    const user = userEvent.setup();
    renderDomainDetailPage();
    await user.click(await screen.findByRole("tab", { name: /^protected folders/i }));

    expect(within(screen.getByRole("row", { name: /my files/ })).getByText(/^Not protected:/)).toBeInTheDocument();
    expect(within(screen.getByRole("row", { name: /private/ })).queryByText(/^Not protected:/)).toBeNull();
  });

  it("leaves the item alone when the dialog is cancelled", async () => {
    const user = userEvent.setup();
    renderDomainDetailPage();
    await user.click(await screen.findByRole("tab", { name: /^protected folders/i }));
    await user.click(within((await screen.findByText("/private")).closest("tr") as HTMLElement).getByRole("button", { name: "Delete" }));
    await user.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: "Cancel" }));

    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(apiMocks.protectedDirectoriesDelete).not.toHaveBeenCalled();
  });

  it.each([
    { tab: /^protected folders/i, row: "/private", mock: "protectedDirectoriesDelete" },
    { tab: /^site controls/i, row: "203.0.113.7", mock: "ipRulesDelete" },
  ] as const)("reports a failed $mock once and keeps the dialog open for another try", async ({ tab, row, mock }) => {
    apiMocks[mock].mockRejectedValueOnce(new Error("The server did not answer")).mockResolvedValue({ data: {} });
    const user = userEvent.setup();
    renderDomainDetailPage();
    await user.click(await screen.findByRole("tab", { name: tab }));
    await user.click(within((await screen.findByText(row)).closest("tr") as HTMLElement).getByRole("button", { name: "Delete" }));
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Delete" }));

    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("The server did not answer"));
    expect(toast.error).toHaveBeenCalledTimes(1);
    expect(toast.success).not.toHaveBeenCalled();
    expect(screen.getByRole("alertdialog")).toHaveTextContent(`Delete "${row}"?`);
    const retry = within(dialog).getByRole("button", { name: "Delete" });
    expect(retry).toBeEnabled();

    await user.click(retry);
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(apiMocks[mock]).toHaveBeenCalledTimes(2);
  });

  it("keeps the dialog open when deleting a subdomain fails", async () => {
    apiMocks.domainsGet.mockResolvedValue({
      data: {
        domain: baseDomain,
        subdomains: [{ id: "sub-1", domain_id: "domain-1", prefix: "blog", document_root: "public_html/blog", status: "active" }],
        emails: [], forwarders: [], redirects: [], dns_supported: true,
      },
    });
    apiMocks.subdomainsRemove.mockRejectedValue(new Error("The server did not answer"));
    const user = userEvent.setup();
    renderDomainDetailPage();
    await user.click(within((await screen.findByText("blog.example.com")).closest("tr") as HTMLElement).getByRole("button", { name: "Delete" }));
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Delete" }));

    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("The server did not answer"));
    expect(screen.getByRole("alertdialog")).toHaveTextContent('Delete "blog.example.com"?');
    expect(within(dialog).getByRole("button", { name: "Delete" })).toBeEnabled();
  });

  it("shows which DNS record is about to be deleted", async () => {
    apiMocks.dnsListRecords.mockResolvedValue({
      data: [
        { id: "dns-1", type: "TXT", name: "@", content: "v=spf1 include:_spf.example.com ~all", ttl: 3600, priority: 0 },
        { id: "dns-2", type: "TXT", name: "@", content: `v=DKIM1; k=rsa; p=${"A".repeat(300)}`, ttl: 3600, priority: 0 },
      ],
    });
    const user = userEvent.setup();
    renderDomainDetailPage();
    await user.click(await screen.findByRole("tab", { name: /^dns/i }));

    await user.click(within((await screen.findByText(/^v=DKIM1/)).closest("tr") as HTMLElement).getByRole("button", { name: "Delete" }));

    const dialog = await screen.findByRole("alertdialog");
    expect(dialog).toHaveTextContent(/TXT @ v=DKIM1; k=rsa;/);
    expect(dialog).not.toHaveTextContent("v=spf1");
    expect(dialog).not.toHaveTextContent("A".repeat(100));
  });

  it("says an uninstall erases files and the database, and holds the dialog until it is done", async () => {
    let finish!: (value: { data: object }) => void;
    apiMocks.wordPressStatus.mockResolvedValue({
      data: { installs: [{ path: "", installed: true, site_url: "https://example.com", login_url: "https://example.com/wp-admin", db_name: "db", db_user: "user", ssl_pending: false }] },
    });
    apiMocks.wordPressUninstall.mockImplementation(() => new Promise((resolve) => { finish = resolve; }));
    const user = userEvent.setup();
    renderDomainDetailPage();
    await user.click(await screen.findByRole("tab", { name: /^apps/i }));
    await user.click(await screen.findByRole("button", { name: "Uninstall WordPress" }));

    const dialog = await screen.findByRole("alertdialog");
    expect(dialog).toHaveTextContent(/files and the database/i);
    await user.click(within(dialog).getByRole("button", { name: "Delete" }));

    // A closed dialog leaves a detached node behind, so ask the document.
    expect(screen.getByRole("alertdialog")).toBe(dialog);
    const pending = within(dialog).getByRole("button", { name: "Deleting..." });
    expect(pending).toBeDisabled();
    expect(within(dialog).getByRole("button", { name: "Cancel" })).toBeDisabled();
    await user.click(pending);
    await user.keyboard("{Escape}");
    expect(screen.getByRole("alertdialog")).toBe(dialog);
    expect(apiMocks.wordPressUninstall).toHaveBeenCalledTimes(1);
    expect(apiMocks.wordPressUninstall).toHaveBeenCalledWith("domain-1", { path: "" });

    await act(async () => { finish({ data: {} }); });
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(toast.success).toHaveBeenCalledWith("Deleted");
  });

  const blog = { path: "/blog", installed: true, site_url: "https://example.com/blog", login_url: "https://example.com/blog/wp-admin", db_name: "db", db_user: "user", ssl_pending: false };

  async function refusedUninstall(code: string, data?: object) {
    apiMocks.wordPressStatus.mockResolvedValue({ data: { installs: [blog] } });
    apiMocks.wordPressUninstall.mockReset();
    apiMocks.wordPressUninstall
      .mockRejectedValueOnce(new ApiError((en as Record<string, string>)[`errors.${code}`], code, 409, undefined, data))
      .mockResolvedValueOnce({ data: { success: true } });
    const user = userEvent.setup();
    renderDomainDetailPage();
    await user.click(await screen.findByRole("tab", { name: /^apps/i }));
    await user.click(await screen.findByRole("button", { name: "Uninstall WordPress" }));
    const dialog = await screen.findByRole("alertdialog");
    expect(within(dialog).queryByRole("button", { name: /keep the files/i })).not.toBeInTheDocument();
    await user.click(within(dialog).getByRole("button", { name: "Delete" }));
    return { user, dialog };
  }

  it.each([
    ["app_folder_unknown", /does not know which folder/i, true],
    ["app_folder_shared", /other websites or apps/i, true],
    ["wordpress_files_not_found", /did not find this WordPress.*moved the site/i, false],
    ["wordpress_files_unreadable", /could not tell which database/i, true],
    ["wordpress_uninstall_failed_on_agent: uninstall failed: open docroot: not a directory", /some of its files may already be deleted/i, true],
  ])("offers to keep the files of a WordPress after %s", async (code, reason, filesRemain) => {
    const { user, dialog } = await refusedUninstall(code);

    const choice = await within(dialog).findByRole("button", { name: /remove from the panel, keep the files/i });
    expect(choice).toBeDisabled();
    expect(dialog).toHaveTextContent(reason);
    expect(dialog).toHaveTextContent(/export it from Databases first/i);
    expect(/delete the app's own files yourself/i.test(dialog.textContent ?? "")).toBe(filesRemain);
    expect(apiMocks.wordPressUninstall).toHaveBeenCalledTimes(1);
    expect(apiMocks.wordPressUninstall).toHaveBeenCalledWith("domain-1", { path: "/blog" });

    await waitFor(() => expect(choice).toBeEnabled(), { timeout: 3000 });
    await user.click(choice);
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(apiMocks.wordPressUninstall).toHaveBeenLastCalledWith("domain-1", { path: "/blog" }, { keepFiles: true });
    expect(toast.success).toHaveBeenCalledWith("Deleted");
  });

  it("names the website that keeps a WordPress from being deleted", async () => {
    const { dialog } = await refusedUninstall("app_folder_shared", { blocked_by: { kind: "site", name: "cdn.example.com" } });
    expect(await within(dialog).findByText(/the website cdn\.example\.com is in this app's folder/i)).toBeInTheDocument();
  });

  it("names the app that uses the database of a WordPress", async () => {
    const { dialog } = await refusedUninstall("wordpress_database_in_use", { blocked_by: { kind: "app", name: "shop.example.com", app: "joomla" } });

    await waitFor(() => expect(toast.error).toHaveBeenCalledWith(expect.stringMatching(/joomla on shop\.example\.com uses the database/i)));
    expect(within(dialog).queryByRole("button", { name: /keep the files/i })).not.toBeInTheDocument();
  });

  it("says that the files are gone when an app took the database meanwhile", async () => {
    await refusedUninstall("wordpress_database_in_use", { blocked_by: { kind: "app", name: "shop.example.com", app: "joomla" }, files: "wiped" });

    await waitFor(() => expect(toast.error).toHaveBeenCalledWith(expect.stringMatching(/files of this WordPress are deleted.*joomla on shop\.example\.com uses its database/i)));
  });

  it("does not say only Deleted when files of a WordPress may remain", async () => {
    const { user, dialog } = await refusedUninstall("wordpress_files_not_found");
    apiMocks.wordPressUninstall.mockReset();
    apiMocks.wordPressUninstall.mockResolvedValue({ data: { success: true, files: "partial" } });
    const choice = await within(dialog).findByRole("button", { name: /remove from the panel, keep the files/i });
    await waitFor(() => expect(choice).toBeEnabled(), { timeout: 3000 });
    await user.click(choice);

    await waitFor(() => expect(toast.success).toHaveBeenCalledWith("Removed from the panel. Some files may still be in the folder."));
  });

  it("drops a WordPress that is already uninstalled from the list", async () => {
    await refusedUninstall("wordpress_install_not_found");

    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(toast.error).toHaveBeenCalledWith(en["errors.wordpress_install_not_found"]);
    await waitFor(() => expect(apiMocks.wordPressStatus.mock.calls.length).toBeGreaterThan(1));
  });

  it("offers no update for an entry that found another WordPress", async () => {
    apiMocks.wordPressStatus.mockResolvedValue({ data: { installs: [{ ...blog, wrote_nothing: true }] } });
    const user = userEvent.setup();
    renderDomainDetailPage();
    await user.click(await screen.findByRole("tab", { name: /^apps/i }));
    await screen.findByRole("button", { name: "Uninstall WordPress" });
    expect(screen.queryByRole("button", { name: "Update WordPress" })).not.toBeInTheDocument();
  });

  it("only reports other failures of a WordPress uninstall", async () => {
    const { dialog } = await refusedUninstall("wordpress_uninstall_failed");

    await waitFor(() => expect(toast.error).toHaveBeenCalledWith(en["errors.wordpress_uninstall_failed"]));
    expect(within(dialog).getByRole("button", { name: "Delete" })).toBeEnabled();
    expect(within(dialog).queryByRole("button", { name: /keep the files/i })).not.toBeInTheDocument();
  });

  it.each([
    [{ status: "failed" as const }, "domainDetail.uninstallAppFailed" as const],
    [{ wrote_nothing: true }, "domainDetail.uninstallAppNothing" as const],
  ])("says that the uninstall of an unfinished WordPress keeps the files: %j", async (state, text) => {
    apiMocks.wordPressStatus.mockResolvedValue({ data: { installs: [{ ...blog, ...state }] } });
    apiMocks.wordPressUninstall.mockResolvedValue({ data: { success: true, files: "kept" } });
    const user = userEvent.setup();
    renderDomainDetailPage();
    await user.click(await screen.findByRole("tab", { name: /^apps/i }));
    await user.click(await screen.findByRole("button", { name: "Uninstall WordPress" }));

    const dialog = await screen.findByRole("alertdialog");
    expect(within(dialog).getByText(en[text])).toBeInTheDocument();
    expect(within(dialog).getByText(en["domainDetail.appKeepFilesRemoves"])).toBeInTheDocument();
    await user.click(within(dialog).getByRole("button", { name: "Delete" }));
    await waitFor(() => expect(toast.success).toHaveBeenCalledWith(en["domainDetail.uninstallAppFilesKept"]));
  });

  it("sends the WordPress of an installed app to the list of installed apps", async () => {
    apiMocks.wordPressStatus.mockResolvedValue({ data: { installs: [{ ...blog, managed_as_app: true }] } });
    const user = userEvent.setup();
    renderDomainDetailPage();
    await user.click(await screen.findByRole("tab", { name: /^apps/i }));

    expect(await screen.findByText(/uninstall it from the Installed apps list/i)).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Uninstall WordPress" })).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Update WordPress" })).toBeInTheDocument();
  });

  it("asks before updating WordPress and reports it without a backup ID", async () => {
    apiMocks.wordPressStatus.mockResolvedValue({
      data: { installs: [{ path: "/blog", installed: true, site_url: "https://example.com/blog", login_url: "https://example.com/blog/wp-admin", db_name: "db", db_user: "user", ssl_pending: false }] },
    });
    apiMocks.wordPressUpdate.mockResolvedValue({ data: { success: true, path: "/blog", backup_id: "b-1", backup_snapshot_id: "snap-9f3c" } });
    const user = userEvent.setup();
    renderDomainDetailPage();
    await user.click(await screen.findByRole("tab", { name: /^apps/i }));
    await user.click(await screen.findByRole("button", { name: "Update WordPress" }));

    const dialog = await screen.findByRole("alertdialog");
    expect(dialog).toHaveTextContent("Update WordPress at https://example.com/blog?");
    expect(dialog).toHaveTextContent(/back up your account first/i);
    expect(apiMocks.wordPressUpdate).not.toHaveBeenCalled();

    await user.click(within(dialog).getByRole("button", { name: "Update" }));

    await waitFor(() => expect(apiMocks.wordPressUpdate).toHaveBeenCalledWith("domain-1", { path: "/blog", background: true }));
    await waitFor(() => expect(toast.success).toHaveBeenCalledWith("WordPress updated. A backup was taken first."));
  });
});

describe("DomainDetailPage slow confirmations", () => {
  const install = { path: "/blog", installed: true, site_url: "https://example.com/blog", login_url: "https://example.com/blog/wp-admin", db_name: "db", db_user: "user", ssl_pending: false };

  beforeEach(() => {
    vi.mocked(toast.success).mockReset();
    vi.mocked(toast.error).mockReset();
    apiMocks.wordPressStatus.mockResolvedValue({ data: { installs: [install] } });
  });

  async function openUpdateDialog(user: ReturnType<typeof userEvent.setup>) {
    renderDomainDetailPage();
    await user.click(await screen.findByRole("tab", { name: /^apps/i }));
    await user.click(await screen.findByRole("button", { name: "Update WordPress" }));
    return screen.findByRole("alertdialog");
  }

  it("stops polling before an update can start after leaving the page", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      apiMocks.wordPressUpdate.mockReset()
        .mockResolvedValueOnce({ data: { pending: true, backup_id: "b-1" } })
        .mockResolvedValue({ data: { success: true } });
      const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
      const view = renderDomainDetailPage();
      await user.click(await screen.findByRole("tab", { name: /^apps/i }));
      await user.click(await screen.findByRole("button", { name: "Update WordPress" }));
      await user.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: "Update" }));
      expect(apiMocks.wordPressUpdate).toHaveBeenCalledTimes(1);
      view.unmount();
      await act(() => vi.advanceTimersByTimeAsync(5000));
      expect(apiMocks.wordPressUpdate).toHaveBeenCalledTimes(1);
      expect(toast.success).not.toHaveBeenCalled();
    } finally {
      vi.useRealTimers();
    }
  });

  it("repeats the WordPress update with the backup's id until the backup is done", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      const pending = { data: { success: false, pending: true, path: "/blog", backup_id: "b-1" } };
      apiMocks.wordPressUpdate.mockReset();
      apiMocks.wordPressUpdate
        .mockResolvedValueOnce(pending)
        .mockResolvedValueOnce(pending)
        .mockResolvedValueOnce({ data: { success: true, path: "/blog", backup_id: "b-1" } });
      const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
      const dialog = await openUpdateDialog(user);
      await user.click(within(dialog).getByRole("button", { name: "Update" }));
      await waitFor(() => expect(apiMocks.wordPressUpdate).toHaveBeenCalledTimes(1));
      expect(toast.success).not.toHaveBeenCalled();
      expect(within(dialog).getByRole("button", { name: "Updating..." })).toBeDisabled();
      await act(() => vi.advanceTimersByTimeAsync(5000));
      await act(() => vi.advanceTimersByTimeAsync(5000));
      await waitFor(() => expect(toast.success).toHaveBeenCalledTimes(1));
      expect(apiMocks.wordPressUpdate.mock.calls.map(([, body]) => body)).toEqual([
        { path: "/blog", background: true },
        { path: "/blog", backup_id: "b-1" },
        { path: "/blog", backup_id: "b-1" },
      ]);
    } finally {
      vi.useRealTimers();
    }
  });

  it("holds the WordPress update dialog until the update is done", async () => {
    let finish!: (value: object) => void;
    apiMocks.wordPressUpdate.mockImplementation(() => new Promise((resolve) => { finish = resolve; }));
    const user = userEvent.setup();
    const dialog = await openUpdateDialog(user);

    await user.click(within(dialog).getByRole("button", { name: "Update" }));

    const pending = within(dialog).getByRole("button", { name: "Updating..." });
    expect(pending).toBeDisabled();
    expect(within(dialog).getByRole("button", { name: "Cancel" })).toBeDisabled();
    await user.click(pending);
    await user.keyboard("{Escape}");
    expect(screen.getByRole("alertdialog")).toBe(dialog);
    expect(apiMocks.wordPressUpdate).toHaveBeenCalledTimes(1);

    await act(async () => { finish({ data: { success: true } }); });
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(toast.success).toHaveBeenCalledWith("WordPress updated. A backup was taken first.");
  });

  it("keeps the WordPress update dialog open when the update fails", async () => {
    apiMocks.wordPressUpdate.mockRejectedValue(new Error("The backup could not be taken"));
    const user = userEvent.setup();
    const dialog = await openUpdateDialog(user);

    await user.click(within(dialog).getByRole("button", { name: "Update" }));

    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("The backup could not be taken"));
    expect(screen.getByRole("alertdialog")).toHaveTextContent("Update WordPress at https://example.com/blog?");
    expect(within(dialog).getByRole("button", { name: "Update" })).toBeEnabled();
  });

  it("does not call a finished update failed when the list cannot be read again", async () => {
    apiMocks.wordPressUpdate.mockResolvedValue({ data: { success: true } });
    const user = userEvent.setup();
    const dialog = await openUpdateDialog(user);
    apiMocks.wordPressStatus.mockRejectedValue(new Error("The server did not answer"));

    await user.click(within(dialog).getByRole("button", { name: "Update" }));

    await waitFor(() => expect(toast.success).toHaveBeenCalledWith("WordPress updated. A backup was taken first."));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(toast.error).not.toHaveBeenCalled();
    expect(screen.getByText("https://example.com/blog")).toBeInTheDocument();
  });

  it("holds the Let's Encrypt dialog until the switch is done and keeps it open on failure", async () => {
    let fail!: (reason: Error) => void;
    apiMocks.domainsGet.mockResolvedValue({
      data: { domain: { ...baseDomain, ssl_enabled: true, ssl_mode: "custom" }, subdomains: [], emails: [], forwarders: [], redirects: [], dns_supported: true },
    });
    apiMocks.deleteCustomSSL
      .mockImplementationOnce(() => new Promise((_resolve, reject) => { fail = reject; }))
      .mockResolvedValue({ data: { ...baseDomain, ssl_enabled: true, ssl_mode: "acme" } });
    const user = userEvent.setup();
    renderDomainDetailPage();
    await user.click(await screen.findByRole("button", { name: "Switch back to Let's Encrypt" }));
    const dialog = await screen.findByRole("alertdialog");

    await user.click(within(dialog).getByRole("button", { name: "Switch back" }));

    expect(within(dialog).getByRole("button", { name: "Saving..." })).toBeDisabled();
    expect(within(dialog).getByRole("button", { name: "Cancel" })).toBeDisabled();
    expect(screen.getByRole("alertdialog")).toBe(dialog);

    await act(async () => { fail(new Error("The server did not answer")); });
    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("The server did not answer"));
    expect(screen.getByRole("alertdialog")).toBe(dialog);

    await user.click(within(dialog).getByRole("button", { name: "Switch back" }));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(apiMocks.deleteCustomSSL).toHaveBeenCalledTimes(2);
  });
});

describe("DomainDetailPage form labels and layout", () => {
  it.each([
    { tab: /^subdomains/i, labels: ["Prefix", "Website folder"] },
    { tab: /^dns/i, labels: ["Type", "Name", "Content", "TTL"] },
    { tab: /^redirects/i, labels: ["Source path", "Target URL", "Status"] },
    { tab: /^error pages/i, labels: ["Status code", "HTML"] },
    { tab: /^protected folders/i, labels: ["Path", "Area name", "Username", "Password"] },
    {
      tab: /^site controls/i,
      labels: [
        "Protected file extensions", "Also allow these websites", "Redirect blocked requests to (optional)",
        "Action", "IP or CIDR", "When a folder has no index file", "Folder", "Listing",
      ],
    },
  ])("ties every field on $tab to its label", async ({ tab, labels }) => {
    const user = userEvent.setup();
    renderDomainDetailPage();
    await user.click(await screen.findByRole("tab", { name: tab }));
    const panel = screen.getByRole("tabpanel");

    for (const label of labels) {
      expect(await within(panel).findByLabelText(label)).toBeInTheDocument();
    }
  });

  it("labels the DNS priority field for MX records", async () => {
    installRadixSelectDOMStubs();
    const user = userEvent.setup();
    renderDomainDetailPage();
    await user.click(await screen.findByRole("tab", { name: /^dns/i }));
    await user.click(screen.getByLabelText("Type"));
    await user.click(await screen.findByRole("option", { name: "MX" }));

    expect(screen.getByLabelText("Priority")).toHaveValue(10);
  });

  it("names the back button and lets the tabs and the subdomain form wrap", async () => {
    renderDomainDetailPage();

    expect(await screen.findByRole("button", { name: "Back" })).toBeInTheDocument();
    expect(screen.getByRole("tablist")).toHaveClass("h-auto", "flex-wrap");
    expect(screen.getByLabelText("Prefix").closest("form")).toHaveClass("flex-wrap");
  });

  it("translates every tab name", () => {
    for (const key of ["privacy", "siteControls", "analytics", "logs"]) {
      expect(i18n.exists(`domainDetail.${key}`, { lng: "en" })).toBe(true);
      expect(i18n.exists(`domainDetail.${key}`, { lng: "ro" })).toBe(true);
    }
    expect(i18n.t("domainDetail.siteControls")).toBe("Site controls");
  });
});

describe("DomainDetailPage error page size limit", () => {
  it("shows how much of the 64 KB limit is used and says when it is reached", async () => {
    const user = userEvent.setup();
    renderDomainDetailPage();
    await user.click(await screen.findByRole("tab", { name: /^error pages/i }));

    expect(screen.getByText(/up to 64 KB each/)).toBeInTheDocument();
    const editor = screen.getByLabelText("HTML");
    fireEvent.change(editor, { target: { value: "<h1>Page not found</h1>" } });
    expect(screen.getByText("23 B of 64 KB")).toBeInTheDocument();
    expect(screen.queryByText(/Limit reached/)).not.toBeInTheDocument();

    fireEvent.change(editor, { target: { value: "x".repeat(ERROR_PAGE_MAX_CONTENT_BYTES) } });
    expect(screen.getByText(/64 KB of 64 KB/)).toHaveTextContent("Limit reached");
    expect(editor).toHaveAccessibleDescription(/Limit reached/);
  });

  it("says the limit is reached when a multibyte paste is cut just short of it", async () => {
    const user = userEvent.setup();
    renderDomainDetailPage();
    await user.click(await screen.findByRole("tab", { name: /^error pages/i }));

    // Two ASCII bytes, then 3-byte characters: the clamp stops 2 bytes short of the limit.
    const editor = screen.getByLabelText("HTML") as HTMLTextAreaElement;
    fireEvent.change(editor, { target: { value: `xx${"\u20ac".repeat(Math.floor(ERROR_PAGE_MAX_CONTENT_BYTES / 3))}` } });

    expect(errorPageContentByteLength(editor.value)).toBe(ERROR_PAGE_MAX_CONTENT_BYTES - 2);
    expect(screen.getByText(/Limit reached/)).toBeInTheDocument();
  });
});

describe("DomainDetailPage custom SSL card", () => {
  beforeEach(() => {
    vi.mocked(toast.success).mockReset();
    vi.mocked(toast.error).mockReset();
  });

  it("asks in the panel's own dialog before switching back to Let's Encrypt", async () => {
    const nativeConfirm = vi.spyOn(window, "confirm").mockReturnValue(true);
    apiMocks.domainsGet.mockResolvedValue({
      data: { domain: { ...baseDomain, ssl_enabled: true, ssl_mode: "custom" }, subdomains: [], emails: [], forwarders: [], redirects: [], dns_supported: true },
    });
    apiMocks.deleteCustomSSL.mockResolvedValue({ data: { ...baseDomain, ssl_enabled: true, ssl_mode: "acme" } });
    const user = userEvent.setup();
    renderDomainDetailPage();

    await user.click(await screen.findByRole("button", { name: "Switch back to Let's Encrypt" }));

    const dialog = await screen.findByRole("alertdialog");
    expect(dialog).toHaveTextContent("Switch example.com back to Let's Encrypt?");
    expect(dialog).toHaveTextContent(/uploaded certificate will be deleted/i);
    expect(nativeConfirm).not.toHaveBeenCalled();
    expect(apiMocks.deleteCustomSSL).not.toHaveBeenCalled();

    await user.click(within(dialog).getByRole("button", { name: "Switch back" }));

    await waitFor(() => expect(apiMocks.deleteCustomSSL).toHaveBeenCalledWith("domain-1"));
    await waitFor(() => expect(toast.success).toHaveBeenCalledWith("Switched back to Let's Encrypt"));
    expect(await screen.findByRole("button", { name: "Upload custom certificate" })).toBeInTheDocument();
    nativeConfirm.mockRestore();
  });

  it("labels both PEM fields and explains a failed upload in plain words", async () => {
    apiMocks.uploadCustomSSL.mockRejectedValue("boom");
    const user = userEvent.setup();
    renderDomainDetailPage();

    await user.click(await screen.findByRole("button", { name: "Upload custom certificate" }));
    await user.type(screen.getByLabelText("Certificate PEM (your certificate, then the intermediates)"), "cert");
    await user.type(screen.getByLabelText("Private key PEM"), "key");
    await user.click(screen.getByRole("button", { name: "Install certificate" }));

    await waitFor(() => expect(apiMocks.uploadCustomSSL).toHaveBeenCalledWith("domain-1", "cert", "key"));
    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("Could not install the certificate. Try again."));
  });
});

describe("DomainDetailPage customer wording", () => {
  it("shows readable type and status labels in place of the stored values", async () => {
    apiMocks.domainsGet.mockResolvedValue({
      data: {
        domain: { ...baseDomain, type: "parked" },
        subdomains: [{ id: "sub-1", domain_id: "domain-1", prefix: "blog", document_root: "public_html/blog", status: "suspended" }],
        emails: [], forwarders: [], redirects: [], dns_supported: true,
      },
    });
    apiMocks.ipRulesList.mockResolvedValue({ data: [{ id: "rule-1", cidr: "203.0.113.7", action: "deny" }] });
    const user = userEvent.setup();
    renderDomainDetailPage();

    expect(await screen.findByText("Alias")).toBeInTheDocument();
    expect(screen.getByText("Active")).toBeInTheDocument();
    expect(screen.queryByText("parked")).not.toBeInTheDocument();
    expect(screen.queryByText("active")).not.toBeInTheDocument();
    expect(within(screen.getByText("blog.example.com").closest("tr") as HTMLElement).getByText("Suspended")).toBeInTheDocument();

    await user.click(screen.getByRole("tab", { name: /^site controls/i }));

    expect(within((await screen.findByText("203.0.113.7")).closest("tr") as HTMLElement).getByText("Deny")).toBeInTheDocument();
  });

  it("names an installed app by its catalog name", async () => {
    apiMocks.listInstalledApps.mockResolvedValue({
      data: { apps: [{ id: "install-1", app_slug: "wordpress", app_version: "6.5", install_path: "/blog", status: "ready", url: "https://example.com/blog" }] },
    });
    const user = userEvent.setup();
    renderDomainDetailPage();
    await user.click(await screen.findByRole("tab", { name: /apps/i }));

    const installed = (await screen.findByText(/installed apps/i)).closest("[data-slot=card]") as HTMLElement;
    expect(within(installed).getByText("WordPress")).toBeInTheDocument();
    expect(within(installed).queryByText("wordpress")).not.toBeInTheDocument();

    await user.click(within(installed).getByRole("button", { name: /uninstall/i }));

    expect(await screen.findByRole("alertdialog")).toHaveTextContent("WordPress (/blog)");
  });

  it("calls the place of the website files a website folder", async () => {
    vi.mocked(toast.success).mockReset();
    apiMocks.updateDocumentRoot.mockResolvedValue({ data: { ...baseDomain, document_root: "public_html/site" } });
    const user = userEvent.setup();
    renderDomainDetailPage();

    await user.click(await screen.findByRole("button", { name: "Change website folder" }));
    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).getByLabelText("Website folder:")).toHaveValue("public_html");
    expect(document.body).not.toHaveTextContent(/document root/i);

    await user.click(within(dialog).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(toast.success).toHaveBeenCalledWith("Website folder updated"));
  });

  it("explains the firewall without naming its software or a log the customer cannot open", async () => {
    const user = userEvent.setup();
    renderDomainDetailPage();
    await user.click(await screen.findByRole("tab", { name: /^site controls/i }));

    const label = await screen.findByText("Protection mode");
    const card = label.closest("[data-slot=card]") as HTMLElement;
    expect(card).toHaveTextContent(/Detect only records them/);
    expect(card).not.toHaveTextContent(/modsecurity|owasp|audit log/i);
  });

  it("explains unserved DNS records without internal terms", async () => {
    apiMocks.domainsGet.mockResolvedValue({
      data: { domain: baseDomain, subdomains: [], emails: [], forwarders: [], redirects: [], dns_supported: false },
    });
    const user = userEvent.setup();
    renderDomainDetailPage();
    await user.click(await screen.findByRole("tab", { name: /^dns/i }));

    const warning = (await screen.findByText("DNS records are saved but not active yet")).parentElement as HTMLElement;
    expect(warning).toHaveTextContent(/your hosting provider turns on DNS/i);
    expect(warning).not.toHaveTextContent(/\b(agent|node|operator)\b/i);
  });
});

describe("DomainDetailPage dates, sizes and counts", () => {
  it("shows the certificate expiry date in the panel language", async () => {
    apiMocks.domainsGet.mockResolvedValue({
      data: {
        domain: { ...baseDomain, ssl_enabled: true, ssl_expires_at: "2026-12-25T10:00:00Z" },
        subdomains: [], emails: [], forwarders: [], redirects: [], dns_supported: true,
      },
    });
    renderDomainDetailPage();

    expect(await screen.findByText("Dec 25, 2026")).toBeInTheDocument();

    await act(() => i18n.changeLanguage("ro"));
    try {
      expect(screen.getByText("25 dec. 2026")).toBeInTheDocument();
    } finally {
      await act(() => i18n.changeLanguage("en"));
    }
  });

  it("shows analytics sizes and counts the way the rest of the panel does", async () => {
    apiMocks.analyticsGet.mockResolvedValue({
      data: mockAccessStats({ total_requests: 12345, unique_visitors: 11, total_bytes: 1536 }),
    });
    const user = userEvent.setup();
    renderDomainDetailPage();

    await user.click(await screen.findByRole("tab", { name: /analytics/i }));

    expect(await screen.findByText("1.5 KB")).toBeInTheDocument();
    expect(screen.getByText("12,345")).toBeInTheDocument();

    await act(() => i18n.changeLanguage("ro"));
    try {
      expect(screen.getByText("1,5 KB")).toBeInTheDocument();
      expect(screen.getByText("12.345")).toBeInTheDocument();
    } finally {
      await act(() => i18n.changeLanguage("en"));
    }
  });
});

describe("DomainDetailPage status badges", () => {
  it("shows a waiting domain and subdomain as waiting, not as broken", async () => {
    apiMocks.domainsGet.mockResolvedValue({
      data: {
        domain: { ...baseDomain, status: "pending_dns" },
        subdomains: [{ id: "sub-1", domain_id: "domain-1", prefix: "blog", document_root: "public_html/blog", status: "pending_dns" }],
        emails: [], forwarders: [], redirects: [], dns_supported: true,
      },
    });
    renderDomainDetailPage();

    await screen.findByRole("heading", { name: "example.com" });
    const badges = screen.getAllByText("Waiting for DNS");
    expect(badges).toHaveLength(2);
    badges.forEach((badge) => expect(badge).toHaveAttribute("data-variant", "outline"));
  });

  it("names the state of an app that is still being installed", async () => {
    apiMocks.listInstalledApps.mockResolvedValue({
      data: { apps: [{ id: "install-1", app_slug: "wordpress", app_version: "6.5", install_path: "/blog", status: "provisioning", url: "" }] },
    });
    const user = userEvent.setup();
    renderDomainDetailPage();
    await user.click(await screen.findByRole("tab", { name: /apps/i }));

    expect(await screen.findByText("Provisioning")).toBeInTheDocument();
    expect(screen.queryByText("provisioning")).not.toBeInTheDocument();
  });
});

describe("DomainDetailPage raw server values", () => {
  it("says in the panel language that an app is being installed or could not be installed", async () => {
    apiMocks.listInstalledApps.mockResolvedValue({
      data: {
        apps: [
          { id: "install-1", app_slug: "wordpress", app_version: "6.5", install_path: "/blog", status: "installing", url: "" },
          { id: "install-2", app_slug: "wordpress", app_version: "6.5", install_path: "/shop", status: "failed", url: "" },
        ],
      },
    });
    const user = userEvent.setup();
    renderDomainDetailPage();
    await user.click(await screen.findByRole("tab", { name: /apps/i }));

    expect(await screen.findByText("Installing...")).toBeInTheDocument();
    expect(screen.getByText("Installation failed")).toBeInTheDocument();

    await act(() => i18n.changeLanguage("ro"));
    try {
      expect(screen.getByText("Se instalează...")).toBeInTheDocument();
      expect(screen.getByText("Instalarea nu a reușit")).toBeInTheDocument();
    } finally {
      await act(() => i18n.changeLanguage("en"));
    }
  });

  it("shows the analytics day as a date in the panel language", async () => {
    apiMocks.analyticsGet.mockResolvedValue({
      data: mockAccessStats({ per_day: [{ day: "2026-11-25", requests: 12, bytes: 2048 }, { day: "older", requests: 1, bytes: 1 }] }),
    });
    const user = userEvent.setup();
    renderDomainDetailPage();
    await user.click(await screen.findByRole("tab", { name: /analytics/i }));

    expect(await screen.findByText("Nov 25, 2026")).toBeInTheDocument();
    // A day the page cannot read as a date is shown as the server sent it.
    expect(screen.getByText("older")).toBeInTheDocument();

    await act(() => i18n.changeLanguage("ro"));
    try {
      expect(screen.getByText("25 nov. 2026")).toBeInTheDocument();
    } finally {
      await act(() => i18n.changeLanguage("en"));
    }
  });

  it("keeps the analytics day on its own calendar day west of UTC", async () => {
    vi.stubEnv("TZ", "America/Los_Angeles");
    try {
      apiMocks.analyticsGet.mockResolvedValue({
        data: mockAccessStats({ per_day: [{ day: "2026-11-25", requests: 12, bytes: 2048 }] }),
      });
      const user = userEvent.setup();
      renderDomainDetailPage();
      await user.click(await screen.findByRole("tab", { name: /analytics/i }));

      expect(await screen.findByText("Nov 25, 2026")).toBeInTheDocument();
    } finally {
      vi.unstubAllEnvs();
    }
  });
});

describe("DomainDetailPage loading and failed reads", () => {
  const record = { id: "dns-1", type: "A", name: "www", content: "203.0.113.7", ttl: 3600, priority: 0 };
  const detail = (domain: object) => ({ data: { domain, subdomains: [], emails: [], forwarders: [], redirects: [], dns_supported: true } });

  it("announces the first load", async () => {
    let finish!: (value: object) => void;
    apiMocks.domainsGet.mockImplementation(() => new Promise((resolve) => { finish = resolve; }));
    renderDomainDetailPage();

    expect(screen.getByRole("status")).toBeInTheDocument();

    await act(async () => { finish(detail(baseDomain)); });
    expect(await screen.findByRole("heading", { name: "example.com" })).toBeInTheDocument();
  });

  it("shows a failed analytics read with a retry", async () => {
    let finish!: (value: object) => void;
    apiMocks.analyticsGet
      .mockRejectedValueOnce(new Error("The server did not answer"))
      .mockImplementationOnce(() => new Promise((resolve) => { finish = resolve; }));
    const user = userEvent.setup();
    renderDomainDetailPage();
    await user.click(await screen.findByRole("tab", { name: /analytics/i }));

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Could not load this section. Try again.");
    expect(screen.queryByText("No access log data yet for this domain.")).not.toBeInTheDocument();

    await user.click(within(alert).getByRole("button", { name: "Retry" }));
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(within(screen.getByRole("tabpanel")).getByRole("status")).toBeInTheDocument();

    await act(async () => { finish({ data: mockAccessStats({ unique_visitors: 41 }) }); });
    expect(await screen.findByText("41")).toBeInTheDocument();
  });

  it("says under the subdomain form when the plan limits could not be read", async () => {
    apiMocks.usageGet.mockRejectedValue(new Error("The server did not answer"));
    renderDomainDetailPage();

    expect(await screen.findByText("Could not check your plan limits. Reload the page to try again.")).toBeInTheDocument();
  });

  it("keeps the rows already shown when a refresh after a change fails", async () => {
    apiMocks.dnsListRecords.mockResolvedValueOnce({ data: [record] }).mockRejectedValue(new Error("The server did not answer"));
    apiMocks.dnsCreateRecord.mockResolvedValue({ data: {} });
    const user = userEvent.setup();
    renderDomainDetailPage();
    await user.click(await screen.findByRole("tab", { name: /^dns/i }));
    expect(await screen.findByText("203.0.113.7")).toBeInTheDocument();

    const name = screen.getByPlaceholderText("@");
    await user.type(name, "mail");
    await user.type(screen.getByPlaceholderText("1.2.3.4"), "203.0.113.8");
    await user.click(within(name.closest("form") as HTMLElement).getByRole("button", { name: "Add" }));

    await waitFor(() => expect(apiMocks.dnsListRecords).toHaveBeenCalledTimes(2));
    await act(() => Promise.resolve());
    expect(screen.getByText("203.0.113.7")).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("gives a tab no count when its list could not be read", async () => {
    apiMocks.dnsListRecords.mockRejectedValue(new Error("The server did not answer"));
    renderDomainDetailPage();

    const tab = await screen.findByRole("tab", { name: /^dns/i });
    await waitFor(() => expect(tab).toHaveTextContent(/^DNS$/));
    expect(screen.getByRole("tab", { name: /^protected folders/i })).toHaveTextContent("Protected folders (0)");
  });

  it("drops a list that arrives for the domain the customer has left", async () => {
    let finishFirst!: (value: object) => void;
    apiMocks.domainsGet.mockImplementation((domainID: string) => Promise.resolve(
      detail({ ...baseDomain, id: domainID, name: domainID === "domain-2" ? "second.test" : "example.com" }),
    ));
    apiMocks.dnsListRecords.mockImplementation((domainID: string) => (domainID === "domain-1"
      ? new Promise((resolve) => { finishFirst = resolve; })
      : Promise.resolve({ data: [] })));
    const user = userEvent.setup();
    renderDomainDetailPage({ withSecondDomainLink: true });
    await screen.findByRole("heading", { name: "example.com" });

    await user.click(screen.getByRole("link", { name: "second domain" }));
    await screen.findByRole("heading", { name: "second.test" });
    await user.click(screen.getByRole("tab", { name: /^dns/i }));
    await act(async () => { finishFirst({ data: [record] }); });

    expect(screen.queryByText("203.0.113.7")).not.toBeInTheDocument();
    expect(screen.getByText("No DNS records yet. Add NS / A / MX records as needed.")).toBeInTheDocument();
  });

  it("keeps the page of the current domain when an older domain answers late", async () => {
    let finishFirst!: (value: object) => void;
    apiMocks.domainsGet.mockImplementation((domainID: string) => (domainID === "domain-1"
      ? new Promise((resolve) => { finishFirst = resolve; })
      : Promise.resolve(detail({ ...baseDomain, id: "domain-2", name: "second.test" }))));
    const user = userEvent.setup();
    renderDomainDetailPage({ withSecondDomainLink: true });

    await user.click(screen.getByRole("link", { name: "second domain" }));
    await screen.findByRole("heading", { name: "second.test" });
    await act(async () => { finishFirst(detail(baseDomain)); });

    expect(screen.getByRole("heading", { name: "second.test" })).toBeInTheDocument();
    expect(screen.queryByRole("heading", { name: "example.com" })).not.toBeInTheDocument();
  });

  it("shows a loader, not the previous domain, until the next domain answers", async () => {
    let finishSecond!: (value: object) => void;
    apiMocks.domainsGet.mockImplementation((domainID: string) => (domainID === "domain-2"
      ? new Promise((resolve) => { finishSecond = resolve; })
      : Promise.resolve(detail(baseDomain))));
    const user = userEvent.setup();
    renderDomainDetailPage({ withSecondDomainLink: true });
    await screen.findByRole("heading", { name: "example.com" });

    await user.click(screen.getByRole("link", { name: "second domain" }));

    // A form of the previous domain would send its change to the new one.
    expect(screen.queryByRole("heading", { name: "example.com" })).not.toBeInTheDocument();
    expect(screen.getByRole("status")).toBeInTheDocument();

    await act(async () => { finishSecond(detail({ ...baseDomain, id: "domain-2", name: "second.test" })); });

    expect(screen.getByRole("heading", { name: "second.test" })).toBeInTheDocument();
  });

  it("says when the PHP version could not be read and offers a retry", async () => {
    apiMocks.domainPhpVersionGet.mockRejectedValueOnce(new Error("The server did not answer"));
    const user = userEvent.setup();
    renderDomainDetailPage();

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("The server did not answer");

    await user.click(within(alert).getByRole("button", { name: "Retry" }));

    expect(await screen.findByRole("combobox", { name: "PHP version" })).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("reports a failed firewall read as an alert", async () => {
    apiMocks.domainWafGet.mockRejectedValueOnce(new Error("request failed"));
    const user = userEvent.setup();
    renderDomainDetailPage();
    await user.click(await screen.findByRole("tab", { name: /site controls/i }));

    expect(await screen.findByRole("alert")).toHaveTextContent("Could not load the web application firewall mode. Try again.");
  });

  it("says when the nameserver details could not be read and offers a retry", async () => {
    apiMocks.nameserversList
      .mockRejectedValueOnce(new Error("Service unavailable"))
      .mockResolvedValue({ data: { configured: false, nameservers: [], domains: [] } });
    const user = userEvent.setup();
    renderDomainDetailPage();
    await user.click(await screen.findByRole("tab", { name: /^dns/i }));

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Could not load the nameserver details. Try again.");

    await user.click(within(alert).getByRole("button", { name: "Retry" }));

    expect(await screen.findByText("Nameservers are not set up on this server yet.")).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });
});

describe("DomainDetailPage in Romanian", () => {
  const english = en as Record<string, string>;
  const romanian = ro as Record<string, string>;
  // English wording of this page that must not show once the panel is in Romanian.
  const untranslated = new Set(
    Object.keys(english)
      .filter((key) => /^(domainDetail|wpInstall|domains|nameservers|common|siteRules)\./.test(key) && romanian[key] !== english[key])
      .map((key) => english[key]),
  );
  const RAW_KEY = /^[a-z]+[A-Za-z]*\.[A-Za-z0-9_.]+$/;

  function shownTexts(): string[] {
    const found: string[] = [];
    const walker = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
    for (let node = walker.nextNode(); node; node = walker.nextNode()) found.push(node.textContent ?? "");
    for (const el of document.body.querySelectorAll("[aria-label],[placeholder],[title]")) {
      for (const attr of ["aria-label", "placeholder", "title"]) found.push(el.getAttribute(attr) ?? "");
    }
    return found.map((text) => text.trim()).filter(Boolean);
  }

  async function leftovers(): Promise<string[]> {
    const user = userEvent.setup();
    renderDomainDetailPage();
    await screen.findByRole("heading", { name: "exemplu.ro" });
    const found = new Set<string>();
    for (const tab of screen.getAllByRole("tab")) {
      await user.click(tab);
      await waitFor(() => expect(screen.queryByRole("status")).not.toBeInTheDocument());
      await act(() => Promise.resolve());
      // Host names and paths have the shape of a key, so only texts without a slash or a known host count.
      shownTexts()
        .filter((text) => untranslated.has(text) || (RAW_KEY.test(text) && !/exemplu\.ro|example\.com|wp-config\.php|\.example\.|^\d/.test(text)))
        .forEach((text) => found.add(text));
    }
    return [...found];
  }

  beforeEach(async () => {
    await i18n.changeLanguage("ro");
    return async () => { await i18n.changeLanguage("en"); };
  });

  it("shows no English text and no raw key on an empty domain", async () => {
    apiMocks.domainsGet.mockResolvedValue({
      data: { domain: { ...baseDomain, name: "exemplu.ro" }, subdomains: [], emails: [], forwarders: [], redirects: [], dns_supported: true },
    });
    apiMocks.listInstallableApps.mockResolvedValue({ data: { apps: [] } });

    expect(await leftovers()).toEqual([]);
  });

  it("shows no English text and no raw key on a domain that uses every section", async () => {
    apiMocks.domainsGet.mockResolvedValue({
      data: {
        domain: {
          ...baseDomain, name: "exemplu.ro", ssl_enabled: true, ssl_mode: "custom", ssl_issuer: "Test CA",
          ssl_expires_at: "2026-12-25T10:00:00Z", ssl_fingerprint: "AB:CD",
        },
        subdomains: [{ id: "sub-1", domain_id: "domain-1", prefix: "blog", document_root: "", status: "active" }],
        emails: [], forwarders: [],
        redirects: [{ id: "redirect-1", account_id: "account-1", domain_id: "domain-1", source_path: "/vechi", target_url: "https://exemplu.ro/nou", status_code: 301, preserve_path: false }],
        dns_supported: true,
      },
    });
    apiMocks.domainPhpVersionGet.mockResolvedValue({
      data: { php_version: "7.4", runtime_name: "php", default_version: "8.4", choices: ["8.4"] },
    });
    apiMocks.dnsListRecords.mockResolvedValue({ data: [{ id: "dns-1", type: "A", name: "www", content: "203.0.113.7", ttl: 3600, priority: 0 }] });
    apiMocks.protectedDirectoriesList.mockResolvedValue({ data: [{ id: "dir-1", path: "/privat", realm: "Zona", users: [] }] });
    apiMocks.errorPagesList.mockResolvedValue({
      data: [{ id: "page-404", account_id: "account-1", domain_id: "domain-1", status_code: 404, content_html: "<h1>Nu</h1>", created_at: "", updated_at: "" }],
    });
    apiMocks.ipRulesList.mockResolvedValue({ data: [{ id: "rule-1", cidr: "203.0.113.7", action: "deny" }] });
    apiMocks.directoryIndexRulesList.mockResolvedValue({
      data: [{ id: "dir-rule-1", path: "/descarcari", mode: "enabled" }, { id: "dir-rule-2", path: "/intern", mode: "disabled" }],
    });
    apiMocks.siteRulesList.mockResolvedValue({
      data: {
        rules: [
          { id: "site-rule-1", domain_id: "domain-1", kind: "header", path: "/*", name: "X-Frame-Options", value: "DENY" },
          { id: "site-rule-2", domain_id: "domain-1", kind: "deny", path: "/privat/*" },
          { id: "site-rule-3", domain_id: "domain-1", kind: "front_controller", path: "/blog", value: "/blog/index.php" },
        ],
        asset_cache: true,
        canonical_name: "www",
      },
    });
    apiMocks.domainWafGet.mockResolvedValue({ data: { waf_mode: "off", available: false } });
    apiMocks.domainLogsErrors.mockResolvedValue({ data: { domain: "exemplu.ro", lines: ["PHP Fatal error"] } });
    apiMocks.analyticsGet.mockResolvedValue({
      data: mockAccessStats({
        total_requests: 12, unique_visitors: 3, total_bytes: 2048, truncated: true,
        top_paths: [{ key: "/", count: 9 }], top_referrers: [{ key: "https://exemplu.ro/", count: 2 }],
        status_classes: [{ key: "2xx", count: 12 }], per_day: [{ day: "2026-11-25", requests: 12, bytes: 2048 }],
      }),
    });
    apiMocks.wordPressStatus.mockResolvedValue({
      data: {
        installs: [
          {
            path: "/blog", installed: true, site_url: "https://exemplu.ro/blog", login_url: "https://exemplu.ro/blog/wp-admin",
            db_name: "db", db_user: "utilizator_db", ssl_pending: true, inventory_error: "wp-cli",
            plugins: [{ name: "akismet", title: "Akismet", version: "5.0", update_available: true }],
            themes: [{ name: "twenty", title: "Twenty", version: "1.0", update_available: true, update_version: "1.1" }],
          },
          { path: "", installed: false, site_url: "https://exemplu.ro", login_url: "https://exemplu.ro/wp-admin", db_name: "db2", db_user: "utilizator_db2", ssl_pending: false },
        ],
      },
    });
    apiMocks.listInstalledApps.mockResolvedValue({
      data: { apps: [{ id: "install-1", app_slug: "wordpress", app_version: "6.5", install_path: "/magazin", status: "provisioning", url: "https://exemplu.ro/magazin" }] },
    });

    expect(await leftovers()).toEqual([]);
  });

  it("addresses the customer politely and with diacritics on the domain pages", () => {
    // Spellings without diacritics and informal singular forms the older texts used.
    const telltale = /(?<!\p{L})(Inca|inca|esuat|Sterge|sterge|stears|adaugat|Adauga|Incearca|incarcat|Editeaza|fisier|pastr|gasit|Sectiunea|actiune|Actiuni|Inregistr|inregistr|Setari|Setarile|radacina|Informatii|Confidentialitate|protectie|Seteaza|Lasa|Dezactiveaza|Activeaza|Selecteaza|Afiseaza|Verifica acum|treci|Treci|vei|tau|dvs|Setati|Inlocuiti|Verificati|Incercati|indrept|Indrept|partial|foloseste|cateva|pana|reactivezi|Dezactivezi|Contacteaza|Comuta|Elimina|atinsa|spatiu|gazduire)(?!\p{L})/u;
    // The domains.* texts that only the customer's domain list and form show.
    const customerOnly = /^domains\.(actions|addDomain|dns|limitReached|loadFailed|parkedLimitReached|phpDefault|remove[A-Z]|removed|ssl[A-Z])/;
    const informal = Object.keys(romanian)
      .filter((key) => (/^(domainDetail|domainForm|nameservers|wpInstall|deliverability)\./.test(key) || customerOnly.test(key)) && telltale.test(romanian[key]));

    expect(informal).toEqual([]);
  });

  it("explains analytics without naming the server software", async () => {
    await i18n.changeLanguage("en");
    const user = userEvent.setup();
    renderDomainDetailPage();
    await user.click(await screen.findByRole("tab", { name: /analytics/i }));

    const panel = screen.getByRole("tabpanel");
    expect(panel).toHaveTextContent("Visitor statistics from this domain's access log.");
    expect(panel).not.toHaveTextContent(/\b(node|agent)\b/i);
  });
});

it.each([false,true])("offers static hosting only when the server supports it (%s)", async available => {
  apiMocks.staticStatus.mockResolvedValue({data:{available}});
  renderDomainDetailPage();
  await screen.findByText("example.com", {selector:"h2"});
  await waitFor(() => expect(apiMocks.staticStatus).toHaveBeenCalledWith("domain-1"));
  if (available) expect(await screen.findByRole("tab",{name:"Static hosting"})).toBeVisible();
  else expect(screen.queryByRole("tab",{name:"Static hosting"})).toBeNull();
});

it("lets a parked domain follow another website and closes its editor when the domain changes", async () => {
  installRadixSelectDOMStubs();
  const user = userEvent.setup();
  const parked = { ...baseDomain, type: "parked" };
  const target = { ...baseDomain, id: "domain-2", name: "target.example" };
  apiMocks.domainsGet.mockResolvedValueOnce({ data: { domain: parked } }).mockResolvedValue({ data: { domain: target } });
  apiMocks.domainsList.mockResolvedValue({ data: [parked, target] });
  apiMocks.follow.mockResolvedValue({ data: { ...parked, alias_target_domain_id: target.id } });
  renderDomainDetailPage({ withSecondDomainLink: true });

  await user.click(await screen.findByRole("button", { name: "Change website folder" }));
  await user.click(await screen.findByRole("combobox", { name: "Website to show" }));
  const choice = await screen.findByRole("option", { name: target.name });
  expect(screen.queryByRole("option", { name: parked.name })).not.toBeInTheDocument();
  await user.click(choice);
  await user.click(within(screen.getByRole("dialog")).getByRole("button", { name: "Save" }));
  expect(apiMocks.follow).toHaveBeenCalledWith(parked.id, target.id);
  expect(apiMocks.updateDocumentRoot).not.toHaveBeenCalled();

  await user.click(await screen.findByRole("button", { name: "Change website folder" }));
  fireEvent.click(screen.getByText("second domain"));
  await waitFor(() => expect(apiMocks.domainsGet).toHaveBeenCalledWith(target.id));
  await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
});

function dnsNotEnabled() {
  return new ApiError(translateError("dns_not_enabled"), "dns_not_enabled", 404);
}

describe("DNS zone of a static site", () => {
  const record = { id: "r1", zone_id: "z1", type: "A", name: "shop", content: "192.0.2.5", ttl: 3600, priority: 0 };
  const names = { names: [], canonical: "", ipv4: "192.0.2.1", ipv6: "" };

  function detail(hasZone: boolean, domain: object = baseDomain) {
    return { data: { domain, dns_supported: true, has_dns_zone: hasZone } };
  }

  beforeEach(() => {
    vi.mocked(toast.error).mockClear();
    apiMocks.dnsListRecords.mockReset();
    apiMocks.domainsGet.mockResolvedValue(detail(true));
    apiMocks.siteNames.mockResolvedValue({ data: names });
    apiMocks.nameserversList.mockClear();
    apiMocks.dnsZone.mockResolvedValue({ data: { id: "domain-1", name: "example.com", nameservers: ["ns1.host.test.", "ns2.host.test."] } });
    apiMocks.nameserversGet.mockResolvedValue({ data: {
      domain_id: "domain-1", name: "example.com", status: "not_pointed", observed_ns: [], sole_parent: false,
      checked_at: "2026-12-01T00:00:00Z", stale: false, error: "",
    } });
  });

  it.each([
    ["the site does not have", false],
    ["removed since the page asked", true],
  ])("says nothing about a zone %s", async (_, hadZone) => {
    apiMocks.domainsGet.mockResolvedValue(detail(hadZone));
    apiMocks.dnsListRecords.mockRejectedValue(dnsNotEnabled());
    renderDomainDetailPage({ kind: "static" });
    expect(await screen.findByText("192.0.2.1")).toBeVisible();
    await act(() => Promise.resolve());
    expect(apiMocks.dnsListRecords).toHaveBeenCalledTimes(hadZone ? 1 : 0);

    expect(screen.queryByRole("tab", { name: /DNS/ })).not.toBeInTheDocument();
    // The site itself is what the mocks report as unavailable.
    for (const alert of screen.queryAllByRole("alert")) expect(alert).not.toHaveTextContent(/DNS/);
    expect(document.body).not.toHaveTextContent(/zone|DNS is not turned on|DNS tab/i);
    expect(screen.getByText("Set these records at your DNS provider for each name below.")).toBeVisible();
    expect(toast.error).not.toHaveBeenCalled();
    expect(apiMocks.dnsZone).not.toHaveBeenCalled();
  });

  it.each([
    ["a server error", () => new ApiError(translateError("zone_get_failed"), "zone_get_failed", 500), "Could not load DNS zone"],
    ["a network failure", () => new Error("Failed to fetch"), "Failed to fetch"],
  ])("reports %s in the tab and loads the records on retry", async (_, failure, message) => {
    const user = userEvent.setup();
    apiMocks.dnsListRecords.mockRejectedValueOnce(failure()).mockResolvedValue({ data: [record] });
    renderDomainDetailPage({ kind: "static" });

    await user.click(await screen.findByRole("tab", { name: "DNS" }));
    const alert = (await screen.findByText(message)).closest<HTMLElement>("[role=alert]")!;
    await user.click(within(alert).getByRole("button", { name: "Retry" }));
    expect(await screen.findByRole("tab", { name: "DNS (1)" })).toBeVisible();
    expect(screen.queryByText(message)).not.toBeInTheDocument();
  });

  it("edits the records without the routes a static account cannot use", async () => {
    const user = userEvent.setup();
    apiMocks.dnsListRecords.mockResolvedValue({ data: [record] });
    apiMocks.dnsCreateRecord.mockReset().mockResolvedValue({ data: record });
    apiMocks.dnsDeleteRecord.mockReset().mockResolvedValue({});
    renderDomainDetailPage({ kind: "static" });
    await user.click(await screen.findByRole("tab", { name: "DNS (1)" }));

    expect(screen.getByText("192.0.2.5")).toBeVisible();
    // The zone's own nameservers, since the account's list is refused here.
    expect(await screen.findByText("ns1.host.test")).toBeVisible();
    expect(await screen.findByText("Not pointed here")).toBeVisible();
    expect(apiMocks.nameserversList).not.toHaveBeenCalled();
    expect(apiMocks.ownershipGet).not.toHaveBeenCalled();
    expect(screen.queryByRole("switch", { name: /CAA/ })).not.toBeInTheDocument();

    await user.type(screen.getByLabelText("Name"), "blog");
    await user.type(screen.getByLabelText("Content"), "192.0.2.6");
    await user.click(screen.getByRole("button", { name: "Add" }));
    expect(apiMocks.dnsCreateRecord).toHaveBeenCalledWith("domain-1", { type: "A", name: "blog", content: "192.0.2.6", ttl: 3600 });
    await user.click(screen.getByRole("button", { name: "Delete" }));
    await user.click(within(screen.getByRole("alertdialog")).getByRole("button", { name: "Delete" }));
    await waitFor(() => expect(apiMocks.dnsDeleteRecord).toHaveBeenCalledWith("domain-1", "r1"));
  });

  it("leaves the DNS tab when the next site has no zone", async () => {
    const user = userEvent.setup();
    apiMocks.dnsListRecords.mockResolvedValue({ data: [record] });
    apiMocks.domainsGet.mockImplementation((id: string) => Promise.resolve(
      detail(id === "domain-1", { ...baseDomain, id, name: id === "domain-1" ? "example.com" : "second.example" })));
    renderDomainDetailPage({ kind: "static", withSecondDomainLink: true });
    await user.click(await screen.findByRole("tab", { name: "DNS (1)" }));
    fireEvent.click(screen.getByText("second domain"));

    await screen.findByText("second.example", { selector: "h2" });
    await waitFor(() => expect(screen.queryByRole("tab", { name: /DNS/ })).not.toBeInTheDocument());
    expect(screen.getByRole("tab", { name: "Site" })).toHaveAttribute("aria-selected", "true");
    expect(screen.queryByText("192.0.2.5")).not.toBeInTheDocument();
    expect(apiMocks.dnsListRecords).not.toHaveBeenCalledWith("domain-2");
  });

  it("sends only the names outside the zone to their own DNS provider", async () => {
    apiMocks.dnsListRecords.mockResolvedValue({ data: [record] });
    apiMocks.siteNames.mockResolvedValue({ data: { ...names, names: ["www.example.com", "notexample.com", "other.test"] } });
    renderDomainDetailPage({ kind: "static" });

    const here = await screen.findByText("Check each name below in the DNS tab and add the records that are missing.");
    expect(here.nextElementSibling).toHaveTextContent(/^example\.com, www\.example\.com$/);
    const elsewhere = screen.getByText("Set these records at your DNS provider for each name below.");
    expect(elsewhere.nextElementSibling).toHaveTextContent(/^notexample\.com, other\.test$/);
  });

  it("names no DNS provider when every name is in the zone", async () => {
    apiMocks.dnsListRecords.mockResolvedValue({ data: [record] });
    apiMocks.siteNames.mockResolvedValue({ data: { ...names, names: ["www.example.com"] } });
    renderDomainDetailPage({ kind: "static" });

    expect(await screen.findByText(/in the DNS tab/)).toBeVisible();
    expect(screen.queryByText(/DNS provider/)).not.toBeInTheDocument();
  });
});

it("offers site names, DNS instructions and protection without querying hosting services", async () => {
  const user = userEvent.setup();
  apiMocks.siteNames.mockResolvedValue({ data: {
    names: ["www.example.com"], canonical: "example.com", ipv4: "192.0.2.1", ipv6: "2001:db8::1",
  } });
  apiMocks.setCanonical.mockResolvedValue({ data: {} });
  apiMocks.dnsListRecords.mockClear();
  renderDomainDetailPage({ kind: "static" });
  expect(await screen.findByText("192.0.2.1")).toBeVisible();
  expect(screen.getByText("2001:db8::1")).toBeVisible();
  for (const name of ["Site", "Names", "SSL", "Redirects", "Protection", "Logs"]) {
    expect(screen.getByRole("tab", { name })).toBeVisible();
  }
  expect(screen.queryByRole("tab", { name: /DNS|Subdomains|Apps/ })).not.toBeInTheDocument();
  expect(screen.queryByRole("switch", { name: /CAA/ })).not.toBeInTheDocument();
  for (const call of [apiMocks.dnsListRecords, apiMocks.nameserversList, apiMocks.ownershipGet, apiMocks.domainPhpVersionGet, apiMocks.wordPressStatus, apiMocks.directoryIndexRulesList]) {
    expect(call).not.toHaveBeenCalled();
  }
  await user.click(screen.getByRole("tab", { name: "Names" }));
  await user.click(screen.getByRole("radio", { name: "www.example.com" }));
  expect(apiMocks.setCanonical).toHaveBeenCalledWith("domain-1", "www.example.com");
});

it("adds and removes a name, enforcing the ten-name limit and reloading after each change", async () => {
  const user = userEvent.setup();
  const names = Array.from({ length: 9 }, (_, i) => "extra" + i + ".example.com");
  const data = { names, canonical: "", ipv4: "192.0.2.1", ipv6: "" };
  apiMocks.siteNames.mockResolvedValueOnce({ data })
    .mockResolvedValueOnce({ data: { ...data, names: ["www.example.com", ...names] } })
    .mockResolvedValue({ data });
  apiMocks.addName.mockResolvedValue({ data: { ok: true } });
  apiMocks.removeName.mockResolvedValue({ data: { ok: true } });
  renderDomainDetailPage({ kind: "static" });
  await user.click(await screen.findByRole("tab", { name: "Names" }));
  await user.type(await screen.findByLabelText("Extra name"), "www.example.com");
  await user.click(screen.getByRole("button", { name: "Add" }));
  expect(apiMocks.addName).toHaveBeenCalledWith("domain-1", "www.example.com");
  await screen.findByRole("radio", { name: "www.example.com" });
  expect(screen.queryByLabelText("Extra name")).not.toBeInTheDocument();
  await user.click(screen.getAllByRole("button", { name: "Delete" })[0]);
  expect(apiMocks.removeName).not.toHaveBeenCalled();
  await user.click(screen.getByRole("button", { name: "Confirm deletion" }));
  expect(apiMocks.removeName).toHaveBeenCalledWith("domain-1", "www.example.com");
  expect(await screen.findByLabelText("Extra name")).toHaveValue("");
  expect(screen.queryByRole("radio", { name: "www.example.com" })).not.toBeInTheDocument();
});
