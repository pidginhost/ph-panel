import { AccountKindContext } from "@phpanel/core-shared/lib/account-kind";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router";

const apiMocks = vi.hoisted(() => ({
  domainsList: vi.fn(),
  domainsRemove: vi.fn(),
  domainsSetSSL: vi.fn(),
  runtimeGet: vi.fn(),
  nameserversList: vi.fn(),
}));

vi.mock("../../lib/api/account", () => ({
  domains: {
    list: apiMocks.domainsList,
    remove: apiMocks.domainsRemove,
    setSSL: apiMocks.domainsSetSSL,
  },
  runtime: {
    get: apiMocks.runtimeGet,
  },
  nameservers: {
    list: apiMocks.nameserversList,
  },
}));

vi.mock("../../lib/launch-app", () => ({
  launchAppWindow: vi.fn(),
}));

const quota = vi.hoisted(() => ({ error: null as string | null }));

vi.mock("../../hooks/useQuota", () => ({
  useQuota: () => ({
    atLimit: () => false,
    remainingLabel: () => "",
    refresh: vi.fn(),
    error: quota.error,
  }),
}));

vi.mock("sonner", () => ({
  toast: {
    success: vi.fn(),
    error: vi.fn(),
    warning: vi.fn(),
  },
}));

import { toast } from "sonner";
import { launchAppWindow } from "../../lib/launch-app";
import i18n from "@phpanel/core-shared/i18n";
import { TooltipProvider } from "@phpanel/ui/components/tooltip";
import { DomainsPage } from "./DomainsPage";

const domains = [
  {
    id: "domain-1",
    account_id: "account-1",
    name: "inherited.test",
    type: "main",
    document_root: "public_html",
    status: "active",
    mail_routing: "local",
    ssl_enabled: true,
    created_at: "2026-08-03T00:00:00Z",
  },
  {
    id: "domain-2",
    account_id: "account-1",
    name: "override.test",
    type: "addon",
    document_root: "public_html/override.test",
    status: "active",
    mail_routing: "local",
    php_version: "8.3",
    ssl_enabled: true,
    created_at: "2026-08-03T00:00:00Z",
  },
];

function renderDomainsPage() {
  return render(
    <TooltipProvider>
      <MemoryRouter>
        <DomainsPage />
      </MemoryRouter>
    </TooltipProvider>,
  );
}

beforeEach(() => {
  Object.values(apiMocks).forEach((mock) => mock.mockReset());
  [toast.success, toast.error, toast.warning, launchAppWindow].forEach((mock) => vi.mocked(mock).mockReset());
  apiMocks.domainsList.mockResolvedValue({ data: domains });
  apiMocks.runtimeGet.mockResolvedValue({
    data: { name: "php", version: "8.4", choices: { php: ["8.3", "8.4", "8.5"] } },
  });
  apiMocks.nameserversList.mockResolvedValue({ data: { configured: false, nameservers: [], domains: [] } });
  quota.error = null;
});

describe("DomainsPage PHP versions", () => {
  it("shows inherited and overridden versions for PHP accounts", async () => {
    renderDomainsPage();

    expect(await screen.findByRole("columnheader", { name: "PHP" })).toBeInTheDocument();
    expect(within(screen.getByRole("row", { name: /inherited\.test/i })).getByText("Default (8.4)")).toBeInTheDocument();
    expect(within(screen.getByRole("row", { name: /override\.test/i })).getByText("8.3")).toBeInTheDocument();
  });

  it("hides PHP versions for accounts using another runtime", async () => {
    apiMocks.runtimeGet.mockResolvedValue({
      data: { name: "python", version: "3.13", choices: { python: ["3.12", "3.13"] } },
    });
    renderDomainsPage();

    await screen.findByText("inherited.test");
    expect(screen.queryByRole("columnheader", { name: "PHP" })).not.toBeInTheDocument();
    expect(screen.queryByText("Default (3.13)")).not.toBeInTheDocument();
    expect(screen.queryByText("8.3")).not.toBeInTheDocument();
  });
});

describe("DomainsPage partial failures", () => {
  it("says the PHP versions could not be loaded and loads them on retry", async () => {
    apiMocks.runtimeGet.mockRejectedValueOnce(new Error("boom"));
    const user = userEvent.setup();
    renderDomainsPage();

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Could not load the PHP versions. Try again.");
    // The list itself loaded and stays usable.
    expect(screen.getByRole("row", { name: /inherited\.test/i })).toBeInTheDocument();

    await user.click(within(alert).getByRole("button", { name: "Retry" }));
    expect(await screen.findByRole("columnheader", { name: "PHP" })).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("says when the plan limits could not be checked", async () => {
    quota.error = "Could not check your plan limits. Reload the page to try again.";
    renderDomainsPage();

    expect(await screen.findByText("Could not check your plan limits. Reload the page to try again.")).toBeInTheDocument();
  });
});

describe("DomainsPage delegation column", () => {
  it("shows each domain's delegation status before the status column", async () => {
    apiMocks.nameserversList.mockResolvedValue({
      data: {
        configured: true,
        nameservers: ["ns1.fleet.example.net", "ns2.fleet.example.net"],
        domains: [
          { domain_id: "domain-1", name: "inherited.test", status: "pointed", observed_ns: [], sole_parent: false, checked_at: null, stale: true, error: "" },
          { domain_id: "domain-2", name: "override.test", status: "not_delegated", observed_ns: [], sole_parent: false, checked_at: null, stale: true, error: "" },
        ],
      },
    });
    renderDomainsPage();

    const header = await screen.findByRole("columnheader", { name: "Nameservers" });
    const headers = screen.getAllByRole("columnheader").map((h) => h.textContent);
    expect(headers.indexOf("Nameservers")).toBe(headers.indexOf("Status") - 1);
    expect(header).toBeInTheDocument();
    expect(within(screen.getByRole("row", { name: /inherited\.test/i })).getByText("Pointed here")).toBeInTheDocument();
    expect(within(screen.getByRole("row", { name: /override\.test/i })).getByText("No nameservers set")).toBeInTheDocument();
  });

  it("leaves the column out until nameservers are configured", async () => {
    renderDomainsPage();

    await screen.findByText("inherited.test");
    await waitFor(() => expect(apiMocks.nameserversList).toHaveBeenCalled());
    await act(() => Promise.resolve());
    expect(screen.queryByRole("columnheader", { name: "Nameservers" })).not.toBeInTheDocument();
  });
});

describe("DomainsPage load failure", () => {
  it("shows the error with a retry in place of the table and the empty state", async () => {
    apiMocks.domainsList.mockRejectedValueOnce(new Error("Service unavailable"));
    renderDomainsPage();

    expect(await screen.findByRole("alert")).toHaveTextContent("Service unavailable");
    expect(screen.queryByText("No domains yet")).not.toBeInTheDocument();

    await act(async () => { screen.getByRole("button", { name: "Retry" }).click(); });

    expect(await screen.findByText("inherited.test")).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });
});

describe("DomainsPage type and status labels", () => {
  it("shows readable labels in place of the stored values", async () => {
    renderDomainsPage();

    const addon = await screen.findByRole("row", { name: /override\.test/i });
    expect(within(addon).getByText("Addon")).toBeInTheDocument();
    expect(within(addon).getByText("Active")).toBeInTheDocument();
    expect(within(addon).queryByText("addon")).not.toBeInTheDocument();
    expect(within(addon).queryByText("active")).not.toBeInTheDocument();
    expect(within(screen.getByRole("row", { name: /inherited\.test/i })).getByText("Primary")).toBeInTheDocument();
  });
});

describe("DomainsPage status badge", () => {
  it("shows a waiting domain as waiting, not as broken, and names a status it does not know", async () => {
    apiMocks.domainsList.mockResolvedValue({
      data: [{ ...domains[0], status: "pending_dns" }, { ...domains[1], status: "needs_review", type: "subdomain" }],
    });
    renderDomainsPage();

    const waiting = within(await screen.findByRole("row", { name: /inherited\.test/i })).getByText("Waiting for DNS");
    expect(waiting).toHaveAttribute("data-variant", "outline");
    const other = screen.getByRole("row", { name: /override\.test/i });
    expect(within(other).getByText("Needs review")).toBeInTheDocument();
    expect(within(other).getByText("Subdomain")).toBeInTheDocument();
  });
});

describe("DomainsPage remove domain", () => {
  async function openRemoveDialog(user: ReturnType<typeof userEvent.setup>, row: RegExp) {
    await user.click(within(await screen.findByRole("row", { name: row })).getByRole("button", { name: "Delete" }));
    return screen.findByRole("alertdialog");
  }

  it("names the domain and says its mail, forwarders and subdomains are deleted too", async () => {
    const user = userEvent.setup();
    renderDomainsPage();

    const dialog = await openRemoveDialog(user, /override\.test/i);

    expect(dialog).toHaveTextContent(/permanently deletes override\.test/i);
    expect(dialog).toHaveTextContent(/mailboxes/i);
    expect(dialog).toHaveTextContent(/forwarders/i);
    expect(dialog).toHaveTextContent(/subdomains/i);
    expect(dialog).toHaveTextContent(/unless another site uses the same folder/i);
    expect(dialog).not.toHaveTextContent("document_root");
    expect(apiMocks.domainsRemove).not.toHaveBeenCalled();
  });

  it("warns when the server could not delete the files and databases", async () => {
    apiMocks.domainsRemove.mockResolvedValue({ data: { status: "deleted", files: "failed" } });
    const user = userEvent.setup();
    renderDomainsPage();

    const dialog = await openRemoveDialog(user, /override\.test/i);
    await user.click(within(dialog).getByRole("button", { name: "Delete" }));

    await waitFor(() => expect(toast.warning).toHaveBeenCalledWith(expect.stringMatching(/could not be deleted/i)));
    expect(toast.success).not.toHaveBeenCalled();
    expect(screen.queryByText("override.test")).not.toBeInTheDocument();
  });

  it.each([
    { type: "addon", files: "wiped", text: "Domain deleted" },
    { type: "addon", files: "shared", text: "Domain deleted. Its website files and databases were kept because another site uses the same folder." },
    { type: "parked", files: "shared", text: "Domain deleted" },
  ])("reports a removed $type domain whose files were $files", async ({ type, files, text }) => {
    apiMocks.domainsList.mockResolvedValue({ data: [domains[0], { ...domains[1], type }] });
    apiMocks.domainsRemove.mockResolvedValue({ data: { status: "deleted", files } });
    const user = userEvent.setup();
    renderDomainsPage();

    const dialog = await openRemoveDialog(user, /override\.test/i);
    await user.click(within(dialog).getByRole("button", { name: "Delete" }));

    await waitFor(() => expect(toast.success).toHaveBeenCalledWith(text));
    expect(apiMocks.domainsRemove).toHaveBeenCalledWith("domain-2");
    expect(toast.warning).not.toHaveBeenCalled();
  });
});

describe("DomainsPage pending confirmations", () => {
  it("holds the remove dialog until the domain is removed", async () => {
    let finish!: (value: object) => void;
    apiMocks.domainsRemove.mockImplementation(() => new Promise((resolve) => { finish = resolve; }));
    const user = userEvent.setup();
    renderDomainsPage();

    await user.click(within(await screen.findByRole("row", { name: /override\.test/i })).getByRole("button", { name: "Delete" }));
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Delete" }));

    const pending = within(dialog).getByRole("button", { name: "Deleting..." });
    expect(pending).toBeDisabled();
    expect(within(dialog).getByRole("button", { name: "Cancel" })).toBeDisabled();
    await user.click(pending);
    await user.keyboard("{Escape}");
    expect(screen.getByRole("alertdialog")).toBe(dialog);
    expect(apiMocks.domainsRemove).toHaveBeenCalledTimes(1);

    await act(async () => { finish({ data: { status: "deleted", files: "wiped" } }); });
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(screen.queryByText("override.test")).not.toBeInTheDocument();
  });

  it("keeps the remove dialog open when the removal fails", async () => {
    apiMocks.domainsRemove.mockRejectedValueOnce(new Error("The server did not answer")).mockResolvedValue({ data: { status: "deleted" } });
    const user = userEvent.setup();
    renderDomainsPage();

    await user.click(within(await screen.findByRole("row", { name: /override\.test/i })).getByRole("button", { name: "Delete" }));
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Delete" }));

    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("The server did not answer"));
    expect(screen.getByRole("alertdialog")).toHaveTextContent(/permanently deletes override\.test/i);
    const retry = within(dialog).getByRole("button", { name: "Delete" });
    expect(retry).toBeEnabled();

    await user.click(retry);
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(apiMocks.domainsRemove).toHaveBeenCalledTimes(2);
  });

  it("holds the HTTPS dialog until HTTPS is off", async () => {
    let finish!: (value: object) => void;
    apiMocks.domainsSetSSL.mockImplementation(() => new Promise((resolve) => { finish = resolve; }));
    const user = userEvent.setup();
    renderDomainsPage();

    await user.click(await screen.findByRole("switch", { name: "Toggle HTTPS for inherited.test" }));
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Turn off HTTPS" }));

    expect(within(dialog).getByRole("button", { name: "Turning off..." })).toBeDisabled();
    expect(within(dialog).getByRole("button", { name: "Cancel" })).toBeDisabled();
    expect(screen.getByRole("alertdialog")).toBe(dialog);

    await act(async () => { finish({ data: {} }); });
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(apiMocks.domainsSetSSL).toHaveBeenCalledTimes(1);
  });
});

describe("DomainsPage HTTPS switch", () => {
  it("asks before turning HTTPS off and changes nothing until confirmed", async () => {
    apiMocks.domainsSetSSL.mockResolvedValue({ data: {} });
    const user = userEvent.setup();
    renderDomainsPage();

    await user.click(await screen.findByRole("switch", { name: "Toggle HTTPS for inherited.test" }));

    const dialog = await screen.findByRole("alertdialog");
    expect(dialog).toHaveTextContent("Turn off HTTPS for inherited.test?");
    expect(dialog).toHaveTextContent(/https:\/\/inherited\.test will get an error/i);
    expect(apiMocks.domainsSetSSL).not.toHaveBeenCalled();
    expect(screen.getByRole("switch", { name: "Toggle HTTPS for inherited.test", hidden: true })).toBeChecked();

    await user.click(within(dialog).getByRole("button", { name: "Turn off HTTPS" }));

    await waitFor(() => expect(apiMocks.domainsSetSSL).toHaveBeenCalledWith("domain-1", false));
    await waitFor(() => expect(toast.success).toHaveBeenCalledWith("HTTPS turned off"));
    expect(await screen.findByRole("switch", { name: "Toggle HTTPS for inherited.test" })).not.toBeChecked();
  });

  it("leaves HTTPS on when the dialog is cancelled", async () => {
    const user = userEvent.setup();
    renderDomainsPage();

    await user.click(await screen.findByRole("switch", { name: "Toggle HTTPS for inherited.test" }));
    await user.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: "Cancel" }));

    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(apiMocks.domainsSetSSL).not.toHaveBeenCalled();
    expect(screen.getByRole("switch", { name: "Toggle HTTPS for inherited.test" })).toBeChecked();
  });

  it("puts the switch back and reports the error when the change fails", async () => {
    apiMocks.domainsSetSSL.mockRejectedValue(new Error("Could not reach the server"));
    const user = userEvent.setup();
    renderDomainsPage();

    await user.click(await screen.findByRole("switch", { name: "Toggle HTTPS for inherited.test" }));
    await user.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: "Turn off HTTPS" }));

    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("Could not reach the server"));
    // The dialog stays open after a failure so the change can be tried again.
    await user.click(within(screen.getByRole("alertdialog")).getByRole("button", { name: "Cancel" }));
    const toggle = await screen.findByRole("switch", { name: "Toggle HTTPS for inherited.test" });
    expect(toggle).toBeChecked();
    expect(toggle).toBeEnabled();
    expect(toast.success).not.toHaveBeenCalled();
  });

  it("turns HTTPS on without asking and locks the switch while saving", async () => {
    apiMocks.domainsList.mockResolvedValue({ data: [domains[0], { ...domains[1], ssl_enabled: false }] });
    let finish: (value: unknown) => void = () => {};
    apiMocks.domainsSetSSL.mockReturnValue(new Promise((resolve) => { finish = resolve; }));
    const user = userEvent.setup();
    renderDomainsPage();

    const toggle = await screen.findByRole("switch", { name: "Toggle HTTPS for override.test" });
    await user.click(toggle);

    expect(apiMocks.domainsSetSSL).toHaveBeenCalledWith("domain-2", true);
    expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument();
    expect(toggle).toBeDisabled();
    expect(screen.getByRole("switch", { name: "Toggle HTTPS for inherited.test" })).toBeEnabled();

    await act(async () => { finish({ data: {} }); });

    expect(toggle).toBeEnabled();
    expect(toggle).toBeChecked();
    expect(toast.success).toHaveBeenCalledWith(expect.stringMatching(/^HTTPS turned on\. The free certificate/));
  });
});

describe("DomainsPage DNS manager launch", () => {
  it("says the browser blocked the new tab", async () => {
    vi.mocked(launchAppWindow).mockResolvedValue({ ok: false, reason: "popup_blocked" });
    const user = userEvent.setup();
    renderDomainsPage();

    await user.click(await screen.findByRole("button", { name: "Manage DNS" }));

    await waitFor(() => expect(toast.error).toHaveBeenCalledWith(expect.stringMatching(/allow pop-ups/i)));
  });

  it("says the DNS manager could not be opened when no session comes back", async () => {
    vi.mocked(launchAppWindow).mockResolvedValue({ ok: false, reason: "no_session" });
    const user = userEvent.setup();
    renderDomainsPage();

    await user.click(await screen.findByRole("button", { name: "Manage DNS" }));

    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("Could not open the DNS manager. Try again."));
    expect(screen.getByRole("button", { name: "Manage DNS" })).toBeEnabled();
  });

  it("says who to ask when the DNS manager is not set up", async () => {
    vi.mocked(launchAppWindow).mockResolvedValue({ ok: false, reason: "no_url" });
    const user = userEvent.setup();
    renderDomainsPage();

    await user.click(await screen.findByRole("button", { name: "Manage DNS" }));

    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("The DNS manager is not available on this server. Contact your hosting provider."));
  });
});

describe("DomainsPage in Romanian", () => {
  // i18next prints the key itself when a translation is missing. Host names have the same shape, so they are skipped.
  function rawKeys(hosts: string[]): string[] {
    const found: string[] = [];
    const walker = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
    for (let node = walker.nextNode(); node; node = walker.nextNode()) found.push(node.textContent ?? "");
    for (const el of document.body.querySelectorAll("[aria-label],[placeholder],[title]")) {
      for (const attr of ["aria-label", "placeholder", "title"]) found.push(el.getAttribute(attr) ?? "");
    }
    return found.map((text) => text.trim()).filter((text) => /^[a-z]+[A-Za-z]*\.[A-Za-z0-9_.]+$/.test(text) && !hosts.includes(text));
  }

  const hosts = ["inherited.test", "override.test", "ns1.fleet.example.net", "ns2.fleet.example.net"];

  beforeEach(async () => {
    await i18n.changeLanguage("ro");
    return async () => { await i18n.changeLanguage("en"); };
  });

  it("shows the list, the nameserver column and the delete dialog in Romanian", async () => {
    apiMocks.domainsList.mockResolvedValue({ data: [domains[0], { ...domains[1], type: "parked", php_version: "" }] });
    apiMocks.nameserversList.mockResolvedValue({
      data: {
        configured: true,
        nameservers: ["ns1.fleet.example.net", "ns2.fleet.example.net"],
        domains: [
          { domain_id: "domain-1", name: "inherited.test", status: "pointed", observed_ns: [], sole_parent: false, checked_at: null, stale: false, error: "" },
          { domain_id: "domain-2", name: "override.test", status: "not_delegated", observed_ns: [], sole_parent: false, checked_at: null, stale: true, error: "" },
        ],
      },
    });
    apiMocks.domainsRemove.mockResolvedValue({ data: { status: "deleted", files: "wiped" } });
    const user = userEvent.setup();
    renderDomainsPage();

    expect(await screen.findByRole("heading", { name: "Domenii" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Gestionați DNS-ul" })).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Adăugați un domeniu" })).toBeInTheDocument();
    expect(await screen.findByRole("columnheader", { name: "Servere de nume" })).toBeInTheDocument();
    expect(screen.getAllByText("Implicită (8.4)")).toHaveLength(2);
    expect(screen.getByText("Alias")).toBeInTheDocument();
    expect(screen.getByText("Indică aici")).toBeInTheDocument();
    expect(screen.getByText("Fără servere de nume")).toBeInTheDocument();
    expect(screen.getByText("Se verifică...")).toBeInTheDocument();
    expect(screen.getByRole("switch", { name: "Comutați HTTPS pentru override.test" })).toBeInTheDocument();
    expect(rawKeys(hosts)).toEqual([]);

    await user.click(within(screen.getByRole("row", { name: /override\.test/i })).getByRole("button"));
    const dialog = await screen.findByRole("alertdialog");

    expect(dialog).toHaveTextContent("Ștergeți \"override.test\"?");
    expect(dialog).toHaveTextContent(/șterge definitiv override\.test împreună cu toate cutiile sale poștale/);
    expect(dialog).not.toHaveTextContent(/permanently|mailboxes/i);
    expect(rawKeys(hosts)).toEqual([]);

    const buttons = within(dialog).getAllByRole("button");
    await user.click(buttons[buttons.length - 1]);

    await waitFor(() => expect(toast.success).toHaveBeenCalledWith("Domeniul a fost șters"));
  });

  it("invites the customer to add a first domain in Romanian", async () => {
    apiMocks.domainsList.mockResolvedValue({ data: [] });
    renderDomainsPage();

    expect(await screen.findByText("Adăugați un domeniu pentru a-i găzdui site-ul aici.")).toBeInTheDocument();
    expect(rawKeys(hosts)).toEqual([]);
  });

  it("says in Romanian that the list could not be loaded", async () => {
    apiMocks.domainsList.mockRejectedValue({});
    renderDomainsPage();

    expect(await screen.findByRole("alert")).toHaveTextContent("Domeniile nu au putut fi încărcate. Încercați din nou.");
  });
});

it("lists static domains without DNS delegation or runtime calls", async () => {
  render(
    <TooltipProvider>
      <MemoryRouter>
        <AccountKindContext value="static"><DomainsPage /></AccountKindContext>
      </MemoryRouter>
    </TooltipProvider>,
  );
  expect(await screen.findByText("inherited.test")).toBeVisible();
  expect(apiMocks.runtimeGet).not.toHaveBeenCalled();
  expect(apiMocks.nameserversList).not.toHaveBeenCalled();
  expect(screen.queryByRole("button", { name: i18n.t("domains.manageDns") })).not.toBeInTheDocument();
});
