/**
 * EmailPage: the email hub. Mailboxes and forwarders of every domain load
 * up front; the domain filter (mirrored in ?domain=) and the search box
 * only narrow what is shown. Late-answer handling lives in useLoadedList
 * and has its own tests.
 */

import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, useLocation } from "react-router";
import { TooltipProvider } from "@phpanel/ui/components/tooltip";
import { toast } from "sonner";
import i18n from "@phpanel/core-shared/i18n";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";

const api = vi.hoisted(() => ({
  domainsList: vi.fn(),
  appsList: vi.fn(),
  emailsListAll: vi.fn(),
  emailsCreate: vi.fn(),
  emailsDelete: vi.fn(),
  forwardersListAll: vi.fn(),
  forwardersCreate: vi.fn(),
  forwardersDelete: vi.fn(),
  forwardersUpdate: vi.fn(),
  launch: vi.fn(),
  atLimit: vi.fn(),
  quotaError: vi.fn(),
  updateMailRouting: vi.fn(),
  updateMTASTSMode: vi.fn(),
  deliverabilityGet: vi.fn(),
  getSpamPolicy: vi.fn(),
  clientSettings: vi.fn(),
  updateSpamPolicy: vi.fn(),
}));

vi.mock("../../lib/api/account", () => ({
  domains: { list: api.domainsList, updateMailRouting: api.updateMailRouting, updateMTASTSMode: api.updateMTASTSMode, mailClientSettings: api.clientSettings },
  deliverability: { get: api.deliverabilityGet },
  mailSettings: { getSpamPolicy: api.getSpamPolicy, updateSpamPolicy: api.updateSpamPolicy },
  apps: { list: api.appsList },
  emailAccounts: {
    listAll: api.emailsListAll,
    create: api.emailsCreate,
    delete: api.emailsDelete,
  },
  emailForwarders: { listAll: api.forwardersListAll, create: api.forwardersCreate, delete: api.forwardersDelete, update: api.forwardersUpdate },
}));
vi.mock("../../lib/launch-app", () => ({ launchAppWindow: api.launch }));
vi.mock("../../hooks/useQuota", () => ({
  useQuota: () => ({ atLimit: api.atLimit, remainingLabel: () => "0 of 2 left", refresh: vi.fn(), error: api.quotaError() ?? null }),
}));
vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }));

import { EmailPage } from "./EmailPage";

beforeAll(() => {
  Element.prototype.hasPointerCapture ??= () => false;
  Element.prototype.setPointerCapture ??= () => {};
  Element.prototype.releasePointerCapture ??= () => {};
  Element.prototype.scrollIntoView ??= () => {};
});

function mailbox(id: string, local: string, domain: string, domainName: string, extra: Record<string, unknown> = {}) {
  return {
    id, domain_id: domain, local_part: local, quota_mb: 250, used_mb: 50, status: "active",
    autoresponder_enabled: false, autoresponder_subject: "", autoresponder_body: "", filters: [],
    domain_name: domainName, ...extra,
  };
}

function forwarder(id: string, domain: string, source: string, destination = "recipient@example.test") {
  return { id, domain_id: domain, source, destination };
}

function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (reason: Error) => void;
  const promise = new Promise<T>((res, rej) => { resolve = res; reject = rej; });
  return { promise, resolve, reject };
}

function LocationProbe() {
  const location = useLocation();
  return (
    <output data-testid="location" data-state={JSON.stringify(location.state)}>
      {location.pathname + location.search}
    </output>
  );
}

function renderPage(entry = "/email") {
  return render(
    <MemoryRouter initialEntries={[entry]}>
      <TooltipProvider>
        <EmailPage />
        <LocationProbe />
      </TooltipProvider>
    </MemoryRouter>,
  );
}

async function chooseOption(user: ReturnType<typeof userEvent.setup>, combobox: HTMLElement, name: string) {
  await user.click(combobox);
  await user.click(await screen.findByRole("option", { name }));
}

async function openRowMenu(user: ReturnType<typeof userEvent.setup>, address: string) {
  await user.click(await screen.findByRole("button", { name: `Actions for ${address}` }));
  return screen.findByRole("menu");
}

describe("EmailPage", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    for (const fn of Object.values(api)) fn.mockReset();
    api.domainsList.mockResolvedValue({
      data: [
        { id: "d1", name: "first.test", mail_routing: "local", mta_sts_mode: "none" },
        { id: "d2", name: "second.test", mail_routing: "local", mta_sts_mode: "none" },
      ],
    });
    api.clientSettings.mockResolvedValue({
      data: {
        domain: "first.test", mail_routing: "local",
        incoming: { protocol: "imap", host: "mail.first.test", port: 993, security: "tls" },
        outgoing: { protocol: "smtp", host: "mail.first.test", port: 587, security: "starttls" },
      },
    });
    api.deliverabilityGet.mockResolvedValue({ data: { zone_managed: true, checks: [{ record: "MX", status: "ok" }] } });
    api.getSpamPolicy.mockResolvedValue({
      data: { spam_filter_mode: "standard", spam_subject_prefix: "[SPAM]", spam_allowlist: ["trusted@example.com"], spam_blocklist: [], spam_score_threshold: 0 },
    });
    api.appsList.mockResolvedValue({ data: [{ app: "webmail", enabled: true }] });
    api.emailsListAll.mockResolvedValue({
      data: [mailbox("m1", "info", "d1", "first.test"), mailbox("m2", "sales", "d2", "second.test")],
    });
    api.forwardersListAll.mockResolvedValue({
      data: [forwarder("f1", "d1", "hello@first.test"), forwarder("f2", "d2", "team@second.test")],
    });
    api.atLimit.mockReturnValue(false);
  });

  it("lists mailboxes of every domain without picking one", async () => {
    renderPage();
    expect(await screen.findByText("info@first.test")).toBeInTheDocument();
    expect(screen.getByText("sales@second.test")).toBeInTheDocument();
    expect(api.emailsListAll).toHaveBeenCalledTimes(1);
  });

  it("shows storage used against the quota", async () => {
    renderPage();
    const row = await screen.findByRole("row", { name: /info@first.test/ });
    expect(within(row).getByText("50 MB of 250 MB")).toBeInTheDocument();
    const bar = within(row).getByRole("progressbar", { name: "Storage used by info@first.test" });
    expect(bar).toHaveAttribute("aria-valuenow", "20");
    expect(bar).toHaveAttribute("aria-valuetext", "50 MB of 250 MB");
  });

  it("shows a large quota in GB", async () => {
    api.emailsListAll.mockResolvedValue({ data: [mailbox("m1", "info", "d1", "first.test", { used_mb: 1536, quota_mb: 2048 })] });
    renderPage();
    const row = await screen.findByRole("row", { name: /info@first.test/ });
    expect(within(row).getByText("1.5 GB of 2 GB")).toBeInTheDocument();
    expect(within(row).getByRole("progressbar")).toHaveAttribute("aria-valuetext", "1.5 GB of 2 GB");
  });

  it("shows which parts of a mailbox are suspended", async () => {
    api.emailsListAll.mockResolvedValue({
      data: [
        mailbox("m1", "info", "d1", "first.test", { login_suspended: true, outgoing_suspended: true }),
        mailbox("m2", "sales", "d2", "second.test"),
      ],
    });
    renderPage();
    const suspended = await screen.findByRole("row", { name: /info@first.test/ });
    expect(within(suspended).getByText("Sign-in suspended")).toBeInTheDocument();
    expect(within(suspended).getByText("Outgoing suspended")).toBeInTheDocument();
    expect(within(suspended).queryByText("Incoming suspended")).not.toBeInTheDocument();
    expect(within(suspended).queryByText("Active")).not.toBeInTheDocument();
    expect(within(screen.getByRole("row", { name: /sales@second.test/ })).getByText("Active")).toBeInTheDocument();
    // The shared status colours: suspended parts stand out from an active mailbox.
    expect(within(suspended).getByText("Sign-in suspended")).toHaveAttribute("data-variant", "destructive");
    expect(within(suspended).getByText("Outgoing suspended")).toHaveAttribute("data-variant", "destructive");
    expect(screen.getByText("Active")).toHaveAttribute("data-variant", "default");
  });

  it("reports storage as a whole percentage", async () => {
    api.emailsListAll.mockResolvedValue({ data: [mailbox("m1", "info", "d1", "first.test", { used_mb: 1900, quota_mb: 2048 })] });
    renderPage();
    const row = await screen.findByRole("row", { name: /info@first.test/ });
    expect(within(row).getByRole("progressbar")).toHaveAttribute("aria-valuenow", "93");
  });

  it("narrows to the chosen domain and records it in the URL", async () => {
    const user = userEvent.setup();
    renderPage();
    await screen.findByText("info@first.test");
    await chooseOption(user, screen.getByRole("combobox", { name: "Domain" }), "second.test");

    expect(screen.queryByText("info@first.test")).not.toBeInTheDocument();
    expect(screen.getByText("sales@second.test")).toBeInTheDocument();
    expect(screen.getByTestId("location")).toHaveTextContent("/email?domain=d2");

    await chooseOption(user, screen.getByRole("combobox", { name: "Domain" }), "All domains");
    expect(screen.getByText("info@first.test")).toBeInTheDocument();
    expect(screen.getByTestId("location")).toHaveTextContent(/^\/email$/);
  });

  it("preselects the domain from the query string", async () => {
    renderPage("/email?domain=d2");
    expect(await screen.findByText("sales@second.test")).toBeInTheDocument();
    await waitFor(() => expect(screen.queryByText("info@first.test")).not.toBeInTheDocument());
  });

  it("ignores a domain the account does not own", async () => {
    renderPage("/email?domain=someone-else");
    expect(await screen.findByText("info@first.test")).toBeInTheDocument();
    expect(screen.getByText("sales@second.test")).toBeInTheDocument();
    expect(screen.getByRole("combobox", { name: "Domain" })).toHaveTextContent("All domains");
  });

  it("filters by search text and says when nothing matches", async () => {
    const user = userEvent.setup();
    renderPage();
    await screen.findByText("info@first.test");
    await user.type(screen.getByRole("searchbox", { name: "Search addresses" }), "SAL");
    expect(screen.queryByText("info@first.test")).not.toBeInTheDocument();
    expect(screen.getByText("sales@second.test")).toBeInTheDocument();

    await user.type(screen.getByRole("searchbox", { name: "Search addresses" }), "zzz");
    expect(screen.getByText("No mailboxes match the filter")).toBeInTheDocument();
  });

  it("offers open, webmail and delete from a labeled menu", async () => {
    const user = userEvent.setup();
    renderPage();
    const menu = await openRowMenu(user, "info@first.test");
    const items = within(menu).getAllByRole("menuitem").map((item) => item.textContent);
    expect(items).toEqual(["Open", "Open webmail", "Delete"]);
  });

  it("opens the mailbox page from its address and remembers the list filter", async () => {
    const user = userEvent.setup();
    renderPage("/email?domain=d1");
    await user.click(await screen.findByRole("link", { name: "info@first.test" }));
    expect(screen.getByTestId("location")).toHaveTextContent(/^\/email\/m1$/);
    expect(screen.getByTestId("location")).toHaveAttribute("data-state", JSON.stringify({ listSearch: "?domain=d1" }));
  });

  it("hides the webmail action when webmail is not enabled", async () => {
    const user = userEvent.setup();
    api.appsList.mockResolvedValue({ data: [{ app: "webmail", enabled: false }] });
    renderPage();
    const menu = await openRowMenu(user, "info@first.test");
    expect(within(menu).queryByRole("menuitem", { name: "Open webmail" })).not.toBeInTheDocument();
  });

  it("opens webmail from the row menu", async () => {
    const user = userEvent.setup();
    api.launch.mockResolvedValue({ ok: true });
    renderPage();
    const menu = await openRowMenu(user, "info@first.test");
    await user.click(within(menu).getByRole("menuitem", { name: "Open webmail" }));
    expect(api.launch).toHaveBeenCalledWith("webmail");
  });

  it.each([
    ["the browser blocks the new tab", { ok: false, reason: "popup_blocked" }, "Your browser blocked the new tab. Allow pop-ups for this site and try again."],
    ["no webmail session comes back", { ok: false, reason: "no_session" }, "Could not open the app. Try again."],
    ["webmail has no address", { ok: false, reason: "no_url" }, "This app is not available right now. Contact your hosting provider."],
    ["the launch fails", { ok: false, reason: "error", error: new Error("Webmail is restarting") }, "Webmail is restarting"],
  ])("says why webmail did not open when %s", async (_case, result, message) => {
    const user = userEvent.setup();
    api.launch.mockResolvedValue(result);
    renderPage();
    const menu = await openRowMenu(user, "info@first.test");
    await user.click(within(menu).getByRole("menuitem", { name: "Open webmail" }));
    await waitFor(() => expect(toast.error).toHaveBeenCalledWith(message));
  });

  // Deleting a mailbox removes its mail, so the list does not do it in one
  // click: Delete opens the mailbox's delete section, which offers an
  // export and asks for the address to be typed.
  it("sends Delete to the mailbox's delete section instead of deleting from the list", async () => {
    const user = userEvent.setup();
    renderPage("/email?domain=d1");
    const menu = await openRowMenu(user, "info@first.test");
    await user.click(within(menu).getByRole("menuitem", { name: "Delete" }));

    expect(screen.getByTestId("location")).toHaveTextContent(/^\/email\/m1\/delete$/);
    expect(screen.getByTestId("location")).toHaveAttribute("data-state", JSON.stringify({ listSearch: "?domain=d1" }));
    expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument();
    expect(api.emailsDelete).not.toHaveBeenCalled();
  });

  it("does not start a refresh after leaving the page during a deletion", async () => {
    const user = userEvent.setup();
    const deletion = deferred<unknown>();
    api.forwardersDelete.mockReturnValue(deletion.promise);
    const view = renderPage("/email?tab=forwarders");
    const row = await screen.findByRole("row", { name: /hello@first.test/ });
    await user.click(within(row).getByRole("button", { name: "Delete hello@first.test" }));
    await user.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: "Delete" }));
    await waitFor(() => expect(api.forwardersDelete).toHaveBeenCalledWith("f1"));
    view.unmount();

    await act(async () => { deletion.resolve({}); });
    expect(api.emailsListAll).toHaveBeenCalledTimes(1);
    expect(api.forwardersListAll).toHaveBeenCalledTimes(1);
  });

  it.each(["mailboxes", "forwarders"])("shows a failed %s load and retries it", async (list) => {
    const user = userEvent.setup();
    const request = list === "mailboxes" ? api.emailsListAll : api.forwardersListAll;
    request.mockRejectedValueOnce(new Error("Mail list unavailable")).mockResolvedValueOnce({ data: [] });
    renderPage(list === "forwarders" ? "/email?tab=forwarders" : "/email");

    expect(await screen.findByRole("alert")).toHaveTextContent("Mail list unavailable");
    await user.click(screen.getByRole("button", { name: "Retry" }));
    expect(await screen.findByText(list === "mailboxes" ? "No mailboxes yet" : "No forwarders yet")).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(request).toHaveBeenCalledTimes(2);
  });

  it.each([
    ["mailboxes", "Could not load the mailboxes"],
    ["forwarders", "Could not load the forwarders"],
  ])("shows a fallback when a %s error has no message", async (list, message) => {
    (list === "mailboxes" ? api.emailsListAll : api.forwardersListAll).mockRejectedValueOnce(new Error());
    renderPage(list === "forwarders" ? "/email?tab=forwarders" : "/email");
    expect(await screen.findByRole("alert")).toHaveTextContent(message);
  });

  it("keeps the mailboxes on screen under the error when a refresh fails", async () => {
    const user = userEvent.setup();
    api.emailsCreate.mockResolvedValue({ data: mailbox("m3", "office", "d1", "first.test") });
    api.emailsListAll
      .mockResolvedValueOnce({ data: [mailbox("m1", "info", "d1", "first.test"), mailbox("m2", "sales", "d2", "second.test")] })
      .mockRejectedValueOnce(new Error("Refresh failed"));
    renderPage();
    await screen.findByText("info@first.test");
    await user.click(screen.getByRole("button", { name: "New mailbox" }));
    const dialog = await screen.findByRole("dialog", { name: "New mailbox" });
    await user.type(within(dialog).getByLabelText("Address"), "office");
    await user.type(within(dialog).getByLabelText("Password"), "same-secret");
    await user.type(within(dialog).getByLabelText("Confirm password"), "same-secret");
    await user.click(within(dialog).getByRole("button", { name: "Create mailbox" }));

    expect(await screen.findByRole("alert")).toHaveTextContent("Refresh failed");
    expect(screen.getByText("sales@second.test")).toBeInTheDocument();
  });

  it("keeps the forwarders on screen under the error when a refresh fails", async () => {
    const user = userEvent.setup();
    api.forwardersDelete.mockResolvedValue({});
    api.forwardersListAll
      .mockResolvedValueOnce({ data: [forwarder("f1", "d1", "hello@first.test"), forwarder("f2", "d2", "team@second.test")] })
      .mockRejectedValueOnce(new Error("Refresh failed"));
    renderPage("/email?tab=forwarders");
    const row = await screen.findByRole("row", { name: /hello@first.test/ });
    await user.click(within(row).getByRole("button", { name: "Delete hello@first.test" }));
    await user.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: "Delete" }));

    expect(await screen.findByRole("alert")).toHaveTextContent("Refresh failed");
    expect(screen.getByText("team@second.test")).toBeInTheDocument();
  });

  it.each(["/email", "/email?tab=forwarders"])("says on %s when the plan limits could not be read", async (entry) => {
    api.quotaError.mockReturnValue("Could not check your plan limits. Reload the page to try again.");
    renderPage(entry);

    expect(await screen.findByText("Could not check your plan limits. Reload the page to try again.")).toBeInTheDocument();
  });

  describe("new mailbox", () => {
    it("generates a password into both fields and creates the mailbox", async () => {
      const user = userEvent.setup();
      api.emailsCreate.mockResolvedValue({ data: mailbox("m3", "office", "d1", "first.test") });
      renderPage();
      await screen.findByText("info@first.test");
      await user.click(screen.getByRole("button", { name: "New mailbox" }));
      const dialog = await screen.findByRole("dialog", { name: "New mailbox" });

      expect(within(dialog).getByLabelText("Address")).toHaveAttribute("placeholder", "info");
      await user.type(within(dialog).getByLabelText("Address"), "office");
      await user.click(within(dialog).getByRole("button", { name: "Generate" }));
      const password = within(dialog).getByLabelText("Password") as HTMLInputElement;
      const confirm = within(dialog).getByLabelText("Confirm password") as HTMLInputElement;
      expect(password.value).toHaveLength(20);
      expect(confirm.value).toBe(password.value);
      expect(password).toHaveAttribute("type", "text");
      expect(within(dialog).getByLabelText("Quota (MB)")).toHaveValue(null);
      expect(within(dialog).getByPlaceholderText("Plan default")).toBeInTheDocument();
      await user.click(within(dialog).getByRole("button", { name: "Create mailbox" }));

      // No quota is sent, so the server applies the plan's own default.
      expect(api.emailsCreate.mock.calls[0]).toStrictEqual(["d1", { local_part: "office", password: password.value, quota_mb: undefined }]);
      await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
      expect(toast.success).toHaveBeenCalledWith("Mailbox created");
      expect(api.emailsListAll).toHaveBeenCalledTimes(2);
    });

    it("rejects mismatched passwords", async () => {
      const user = userEvent.setup();
      renderPage();
      await screen.findByText("info@first.test");
      await user.click(screen.getByRole("button", { name: "New mailbox" }));
      const dialog = await screen.findByRole("dialog", { name: "New mailbox" });
      await user.type(within(dialog).getByLabelText("Address"), "office");
      await user.type(within(dialog).getByLabelText("Password"), "first-secret");
      await user.type(within(dialog).getByLabelText("Confirm password"), "other-secret");
      await user.click(within(dialog).getByRole("button", { name: "Create mailbox" }));

      expect(toast.error).toHaveBeenCalledWith("Passwords do not match");
      expect(api.emailsCreate).not.toHaveBeenCalled();
    });

    it("creates on the filtered domain by default", async () => {
      const user = userEvent.setup();
      api.emailsCreate.mockResolvedValue({ data: mailbox("m3", "office", "d2", "second.test") });
      renderPage("/email?domain=d2");
      await screen.findByText("sales@second.test");
      await user.click(screen.getByRole("button", { name: "New mailbox" }));
      const dialog = await screen.findByRole("dialog", { name: "New mailbox" });
      expect(within(dialog).getByText("@second.test")).toBeInTheDocument();
      await user.type(within(dialog).getByLabelText("Address"), "office");
      await user.type(within(dialog).getByLabelText("Password"), "same-secret");
      await user.type(within(dialog).getByLabelText("Confirm password"), "same-secret");
      await user.click(within(dialog).getByRole("button", { name: "Create mailbox" }));

      expect(api.emailsCreate.mock.calls[0]).toStrictEqual(["d2", { local_part: "office", password: "same-secret", quota_mb: undefined }]);
    });

    it("sends the quota the user typed", async () => {
      const user = userEvent.setup();
      api.emailsCreate.mockResolvedValue({ data: mailbox("m3", "office", "d1", "first.test") });
      renderPage("/email?domain=d1");
      await screen.findByText("info@first.test");
      await user.click(screen.getByRole("button", { name: "New mailbox" }));
      const dialog = await screen.findByRole("dialog", { name: "New mailbox" });
      await user.type(within(dialog).getByLabelText("Address"), "office");
      await user.type(within(dialog).getByLabelText("Password"), "same-secret");
      await user.type(within(dialog).getByLabelText("Confirm password"), "same-secret");
      await user.type(within(dialog).getByLabelText("Quota (MB)"), "100");
      await user.click(within(dialog).getByRole("button", { name: "Create mailbox" }));

      expect(api.emailsCreate).toHaveBeenCalledWith("d1", { local_part: "office", password: "same-secret", quota_mb: 100 });
    });

    it("is disabled at the plan limit", async () => {
      api.atLimit.mockImplementation((key: string) => key === "email_accounts");
      renderPage();
      await screen.findByText("info@first.test");
      expect(screen.getByRole("button", { name: "New mailbox" })).toBeDisabled();
      expect(screen.getByText(/Mailbox limit reached/)).toHaveTextContent("0 of 2 left");
    });
  });

  describe("forwarders", () => {
    it("lists forwarders of every domain and narrows by search", async () => {
      const user = userEvent.setup();
      renderPage("/email?tab=forwarders");
      expect(await screen.findByText("hello@first.test")).toBeInTheDocument();
      expect(screen.getByText("team@second.test")).toBeInTheDocument();
      expect(screen.getByRole("columnheader", { name: "Address" })).toBeInTheDocument();
      expect(screen.getByRole("columnheader", { name: "Forwards to" })).toBeInTheDocument();
      await user.type(screen.getByRole("searchbox", { name: "Search addresses" }), "team");
      expect(screen.queryByText("hello@first.test")).not.toBeInTheDocument();
    });

    it("marks catch-all forwarders", async () => {
      api.forwardersListAll.mockResolvedValue({
        data: [forwarder("f1", "d1", "hello@first.test"), forwarder("f3", "d2", "@second.test")],
      });
      renderPage("/email?tab=forwarders");
      const catchAll = await screen.findByRole("row", { name: /@second.test/ });
      expect(within(catchAll).getByText("Catch-all")).toBeInTheDocument();
      expect(within(screen.getByRole("row", { name: /hello@first.test/ })).queryByText("Catch-all")).not.toBeInTheDocument();
    });

    it("switching tabs records the tab in the URL", async () => {
      const user = userEvent.setup();
      renderPage();
      await screen.findByText("info@first.test");
      await user.click(screen.getByRole("tab", { name: /Forwarders/ }));
      expect(await screen.findByText("hello@first.test")).toBeInTheDocument();
      expect(screen.getByTestId("location")).toHaveTextContent("/email?tab=forwarders");
    });

    it("creates a catch-all forwarder", async () => {
      const user = userEvent.setup();
      api.forwardersCreate.mockResolvedValue({ data: forwarder("f3", "d1", "@first.test") });
      renderPage("/email?tab=forwarders");
      await screen.findByText("hello@first.test");
      await user.click(screen.getByRole("button", { name: "New forwarder" }));
      const dialog = await screen.findByRole("dialog", { name: "New forwarder" });
      await user.click(within(dialog).getByRole("checkbox", { name: "Catch-all" }));
      expect(within(dialog).getByLabelText("Address")).toBeDisabled();
      await user.type(within(dialog).getByLabelText("Forwards to"), "boss@example.test");
      await user.click(within(dialog).getByRole("button", { name: "Create forwarder" }));

      expect(api.forwardersCreate).toHaveBeenCalledWith("d1", { source: undefined, destination: "boss@example.test", catch_all: true });
      await waitFor(() => expect(api.forwardersListAll).toHaveBeenCalledTimes(2));
    });

    it("edits a forwarder in place", async () => {
      const user = userEvent.setup();
      api.forwardersUpdate.mockResolvedValue({ data: forwarder("f1", "d1", "hello@first.test", "new@example.test") });
      renderPage("/email?tab=forwarders");
      const row = await screen.findByRole("row", { name: /hello@first.test/ });
      await user.click(within(row).getByRole("button", { name: "Edit hello@first.test" }));
      const dialog = await screen.findByRole("dialog", { name: "Edit forwarder" });
      expect(within(dialog).getByLabelText("Address")).toHaveValue("hello");
      expect(within(dialog).getByText("@first.test")).toBeInTheDocument();
      const destination = within(dialog).getByLabelText("Forwards to");
      expect(destination).toHaveValue("recipient@example.test");
      await user.clear(destination);
      await user.type(destination, "new@example.test");
      await user.click(within(dialog).getByRole("button", { name: "Save changes" }));

      expect(api.forwardersUpdate).toHaveBeenCalledWith("f1", { source: "hello", destination: "new@example.test", catch_all: false });
      await waitFor(() => expect(api.forwardersListAll).toHaveBeenCalledTimes(2));
      expect(api.forwardersCreate).not.toHaveBeenCalled();
    });

    it("opens a catch-all forwarder with catch-all ticked", async () => {
      const user = userEvent.setup();
      api.forwardersListAll.mockResolvedValue({ data: [forwarder("f9", "d2", "@second.test")] });
      renderPage("/email?tab=forwarders");
      await user.click(within(await screen.findByRole("row", { name: /@second.test/ })).getByRole("button", { name: "Edit @second.test" }));
      const dialog = await screen.findByRole("dialog", { name: "Edit forwarder" });
      expect(within(dialog).getByRole("checkbox", { name: "Catch-all" })).toBeChecked();
      expect(within(dialog).getByLabelText("Address")).toBeDisabled();
    });

    it("deletes a forwarder after confirmation", async () => {
      const user = userEvent.setup();
      api.forwardersDelete.mockResolvedValue({});
      renderPage("/email?tab=forwarders");
      const row = await screen.findByRole("row", { name: /hello@first.test/ });
      await user.click(within(row).getByRole("button", { name: "Delete hello@first.test" }));
      await user.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: "Delete" }));
      expect(api.forwardersDelete).toHaveBeenCalledWith("f1");
      await waitFor(() => expect(api.forwardersListAll).toHaveBeenCalledTimes(2));
      await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    });
  });

  it("keeps the delete confirmation open when Escape is pressed while the forwarder is deleted", async () => {
    const user = userEvent.setup();
    const request = deferred<unknown>();
    api.forwardersDelete.mockReturnValue(request.promise);
    renderPage("/email?tab=forwarders");
    const row = await screen.findByRole("row", { name: /hello@first.test/ });
    await user.click(within(row).getByRole("button", { name: "Delete hello@first.test" }));
    const confirm = await screen.findByRole("alertdialog", { name: 'Delete "hello@first.test"?' });
    await user.click(within(confirm).getByRole("button", { name: "Delete" }));
    expect(within(confirm).getByRole("button", { name: "Deleting..." })).toBeDisabled();
    await user.keyboard("{Escape}");
    expect(screen.getByRole("alertdialog")).toBeInTheDocument();

    await act(async () => { request.resolve({}); });
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(api.forwardersDelete).toHaveBeenCalledTimes(1);
  });

  describe("domain settings", () => {
    it("asks for a domain before showing its mail settings", async () => {
      renderPage("/email?tab=settings");
      expect(await screen.findByText("Choose a domain in the Domain filter to see its mail settings.")).toBeInTheDocument();
      expect(screen.queryByRole("searchbox")).not.toBeInTheDocument();
      expect(api.deliverabilityGet).not.toHaveBeenCalled();
    });

    it("shows the settings of the only domain without asking to pick it", async () => {
      api.domainsList.mockResolvedValue({ data: [{ id: "d1", name: "first.test", mail_routing: "local", mta_sts_mode: "none" }] });
      renderPage("/email?tab=settings");
      expect(await screen.findByRole("combobox", { name: "Mail routing" })).toHaveTextContent("Local");
      expect(screen.queryByText("Choose a domain in the Domain filter to see its mail settings.")).not.toBeInTheDocument();
      expect(api.deliverabilityGet).toHaveBeenCalledWith("d1");
    });

    it("waits for the domain list instead of asking for a domain the link already names", async () => {
      const list = deferred<{ data: { id: string; name: string; mail_routing: string; mta_sts_mode: string }[] }>();
      api.domainsList.mockReturnValue(list.promise);
      renderPage("/email?tab=settings&domain=d1");
      expect(await screen.findByText("Loading...")).toBeInTheDocument();
      expect(screen.queryByText("Choose a domain in the Domain filter to see its mail settings.")).not.toBeInTheDocument();

      await act(async () => {
        list.resolve({ data: [
          { id: "d1", name: "first.test", mail_routing: "local", mta_sts_mode: "none" },
          { id: "d2", name: "second.test", mail_routing: "local", mta_sts_mode: "none" },
        ] });
      });
      expect(await screen.findByRole("combobox", { name: "Mail routing" })).toBeInTheDocument();
    });

    it("shows a failed domain load with a retry instead of asking to choose a domain", async () => {
      const user = userEvent.setup();
      api.domainsList
        .mockRejectedValueOnce(new Error())
        .mockResolvedValue({ data: [{ id: "d1", name: "first.test", mail_routing: "local", mta_sts_mode: "none" }] });
      renderPage("/email?tab=settings");
      const banner = await screen.findByRole("alert");
      expect(banner).toHaveTextContent("Could not load the domains");
      expect(screen.queryByText("Choose a domain in the Domain filter to see its mail settings.")).not.toBeInTheDocument();
      expect(screen.queryByText("Add a domain before creating mailboxes or forwarders.")).not.toBeInTheDocument();

      await user.click(within(banner).getByRole("button", { name: "Retry" }));
      expect(await screen.findByRole("combobox", { name: "Mail routing" })).toBeInTheDocument();
      expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    });

    it("shows routing, MTA-STS and the deliverability check for the chosen domain", async () => {
      renderPage("/email?tab=settings&domain=d1");
      expect(await screen.findByRole("combobox", { name: "Mail routing" })).toHaveTextContent("Local");
      expect(screen.getByRole("combobox", { name: "MTA-STS" })).toHaveTextContent("Off");
      expect(await screen.findByText("Published and matching")).toBeInTheDocument();
      expect(api.deliverabilityGet).toHaveBeenCalledWith("d1");
      expect(await screen.findByRole("group", { name: "Incoming mail (IMAP)" })).toHaveTextContent("mail.first.test");
      expect(screen.getByRole("group", { name: "Sign in" })).toHaveTextContent("The full email address");
    });

    it("asks before routing mail to another provider, then saves and reloads the domains", async () => {
      const user = userEvent.setup();
      api.updateMailRouting.mockResolvedValue({ data: { id: "d1", name: "first.test", mail_routing: "remote" } });
      renderPage("/email?tab=settings&domain=d1");
      await chooseOption(user, await screen.findByRole("combobox", { name: "Mail routing" }), "Remote");

      const confirm = await screen.findByRole("alertdialog", { name: "Route mail for first.test to another provider?" });
      expect(confirm).toHaveTextContent("Mailboxes on this server stop receiving new mail for first.test.");
      expect(confirm).not.toHaveTextContent("MTA-STS");
      expect(api.updateMailRouting).not.toHaveBeenCalled();
      await user.click(within(confirm).getByRole("button", { name: "Switch to Remote" }));

      expect(api.updateMailRouting).toHaveBeenCalledWith("d1", "remote");
      await waitFor(() => expect(api.domainsList).toHaveBeenCalledTimes(2));
      expect(toast.success).toHaveBeenCalledWith("Mail routing updated");
      await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    });

    it("keeps the routing confirmation open until the change is saved, and after a failure", async () => {
      const user = userEvent.setup();
      const saving = deferred<unknown>();
      api.updateMailRouting
        .mockReturnValueOnce(saving.promise)
        .mockResolvedValueOnce({ data: { id: "d1", name: "first.test", mail_routing: "remote" } });
      renderPage("/email?tab=settings&domain=d1");
      await chooseOption(user, await screen.findByRole("combobox", { name: "Mail routing" }), "Remote");
      const confirm = await screen.findByRole("alertdialog", { name: "Route mail for first.test to another provider?" });
      await user.click(within(confirm).getByRole("button", { name: "Switch to Remote" }));
      expect(within(confirm).getByRole("button", { name: "Saving..." })).toBeDisabled();
      expect(within(confirm).getByRole("button", { name: "Cancel" })).toBeDisabled();
      await user.keyboard("{Escape}");
      expect(screen.getByRole("alertdialog")).toBeInTheDocument();

      await act(async () => { saving.reject(new Error("Could not update the mail records")); });
      expect(toast.error).toHaveBeenCalledWith("Could not update the mail records");
      const retry = within(screen.getByRole("alertdialog")).getByRole("button", { name: "Switch to Remote" });
      expect(retry).toBeEnabled();

      await user.click(retry);
      await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
      expect(api.updateMailRouting).toHaveBeenCalledTimes(2);
      expect(toast.success).toHaveBeenCalledWith("Mail routing updated");
    });

    it("keeps local routing when the confirmation is cancelled", async () => {
      const user = userEvent.setup();
      renderPage("/email?tab=settings&domain=d1");
      await chooseOption(user, await screen.findByRole("combobox", { name: "Mail routing" }), "Remote");
      await user.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: "Cancel" }));

      expect(api.updateMailRouting).not.toHaveBeenCalled();
      expect(screen.getByRole("combobox", { name: "Mail routing" })).toHaveTextContent("Local");
    });

    it("warns that MTA-STS is turned off when it is on", async () => {
      const user = userEvent.setup();
      api.domainsList.mockResolvedValue({ data: [{ id: "d1", name: "first.test", mail_routing: "local", mta_sts_mode: "enforce" }] });
      renderPage("/email?tab=settings&domain=d1");
      await chooseOption(user, await screen.findByRole("combobox", { name: "Mail routing" }), "Remote");
      expect(await screen.findByRole("alertdialog")).toHaveTextContent("MTA-STS is turned off too and stays off if you switch back to Local.");
    });

    it("switches back to local routing without asking", async () => {
      const user = userEvent.setup();
      api.domainsList.mockResolvedValue({ data: [{ id: "d1", name: "first.test", mail_routing: "remote", mta_sts_mode: "none" }] });
      api.updateMailRouting.mockResolvedValue({ data: { id: "d1", name: "first.test", mail_routing: "local" } });
      renderPage("/email?tab=settings&domain=d1");
      await chooseOption(user, await screen.findByRole("combobox", { name: "Mail routing" }), "Local");
      expect(api.updateMailRouting).toHaveBeenCalledWith("d1", "local");
      expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument();
    });

    it("shows the saved routing while the domain list reloads", async () => {
      const user = userEvent.setup();
      const domainList = { data: [{ id: "d1", name: "first.test", mail_routing: "local", mta_sts_mode: "testing" }] };
      api.domainsList.mockResolvedValueOnce(domainList).mockReturnValue(deferred<typeof domainList>().promise);
      api.updateMailRouting.mockResolvedValue({ data: { id: "d1", name: "first.test", mail_routing: "remote", mta_sts_mode: "none" } });
      renderPage("/email?tab=settings&domain=d1");
      await chooseOption(user, await screen.findByRole("combobox", { name: "Mail routing" }), "Remote");
      await user.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: "Switch to Remote" }));

      await waitFor(() => expect(toast.success).toHaveBeenCalledWith("Mail routing updated"));
      expect(screen.getByRole("combobox", { name: "Mail routing" })).toHaveTextContent("Remote");
      // The server turned MTA-STS off with the switch; show that too.
      expect(screen.getByRole("combobox", { name: "MTA-STS" })).toHaveTextContent("Off");
    });

    it("shows the saved MTA-STS mode while the domain list reloads", async () => {
      const user = userEvent.setup();
      const domainList = { data: [{ id: "d1", name: "first.test", mail_routing: "local", mta_sts_mode: "none" }] };
      api.domainsList.mockResolvedValueOnce(domainList).mockReturnValue(deferred<typeof domainList>().promise);
      api.updateMTASTSMode.mockResolvedValue({ data: { id: "d1", name: "first.test", mail_routing: "local", mta_sts_mode: "testing" } });
      renderPage("/email?tab=settings&domain=d1");
      await chooseOption(user, await screen.findByRole("combobox", { name: "MTA-STS" }), "Testing (report-only)");

      await waitFor(() => expect(toast.success).toHaveBeenCalledWith("MTA-STS mode updated"));
      expect(api.updateMTASTSMode).toHaveBeenCalledWith("d1", "testing");
      expect(screen.getByRole("combobox", { name: "MTA-STS" })).toHaveTextContent("Testing (report-only)");
    });

    it("puts the old value back when a mail setting fails to save", async () => {
      const user = userEvent.setup();
      api.updateMTASTSMode.mockRejectedValue(new Error("Could not publish the policy"));
      renderPage("/email?tab=settings&domain=d1");
      await chooseOption(user, await screen.findByRole("combobox", { name: "MTA-STS" }), "Enforce");

      await waitFor(() => expect(toast.error).toHaveBeenCalledWith("Could not publish the policy"));
      expect(screen.getByRole("combobox", { name: "MTA-STS" })).toHaveTextContent("Off");
      expect(api.domainsList).toHaveBeenCalledTimes(1);
    });

    it("does not offer MTA-STS on a remotely routed domain", async () => {
      api.domainsList.mockResolvedValue({ data: [{ id: "d1", name: "first.test", mail_routing: "remote", mta_sts_mode: "none" }] });
      renderPage("/email?tab=settings&domain=d1");
      expect(await screen.findByRole("combobox", { name: "MTA-STS" })).toBeDisabled();
      expect(screen.getByText("Available only when mail routing is Local.")).toBeInTheDocument();
    });
  });

  it("edits the account spam policy in its own tab", async () => {
    renderPage("/email?tab=spam");
    expect(await screen.findByDisplayValue("trusted@example.com")).toBeInTheDocument();
    expect(screen.getByRole("tab", { name: "Spam filter" })).toHaveAttribute("aria-selected", "true");
    expect(screen.queryByRole("combobox", { name: "Domain" })).not.toBeInTheDocument();
  });

  it("keeps an unsaved spam policy edit across tab switches", async () => {
    const user = userEvent.setup();
    renderPage("/email?tab=spam");
    const allowlist = await screen.findByDisplayValue("trusted@example.com");
    await user.type(allowlist, "{enter}partner.example");
    await user.click(screen.getByRole("tab", { name: /Mailboxes/ }));
    expect(await screen.findByText("info@first.test")).toBeInTheDocument();
    await user.click(screen.getByRole("tab", { name: "Spam filter" }));

    expect(screen.getByLabelText("Allowed senders (one address or domain per line)")).toHaveValue("trusted@example.com\npartner.example");
    expect(api.getSpamPolicy).toHaveBeenCalledTimes(1);
  });

  it("does not load the spam policy until its tab is opened", async () => {
    renderPage();
    expect(await screen.findByText("info@first.test")).toBeInTheDocument();
    expect(api.getSpamPolicy).not.toHaveBeenCalled();
  });

  it("points an account without domains at adding one", async () => {
    api.domainsList.mockResolvedValue({ data: [] });
    api.emailsListAll.mockResolvedValue({ data: [] });
    renderPage();
    expect(await screen.findByRole("link", { name: "Add domain" })).toHaveAttribute("href", "/domains/new");
    expect(screen.getByRole("button", { name: "New mailbox" })).toBeDisabled();
  });

  describe("in Romanian", () => {
    // Domain and host names have the shape of a translation key.
    const NAMES = ["first.test", "second.test", "mail.first.test"];

    beforeEach(async () => { await i18n.changeLanguage("ro"); });
    afterEach(async () => { await i18n.changeLanguage("en"); });

    it("translates the mailbox and forwarder lists", async () => {
      api.emailsListAll.mockResolvedValue({
        data: [
          mailbox("m1", "info", "d1", "first.test", { login_suspended: true, autoresponder_enabled: true }),
          mailbox("m2", "sales", "d2", "second.test"),
        ],
      });
      const user = userEvent.setup();
      renderPage();

      expect(await screen.findByText("info@first.test")).toBeInTheDocument();
      expect(screen.getByRole("tab", { name: "Cutii poștale (2)" })).toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Cutie poștală nouă" })).toBeEnabled();
      expect(screen.getByRole("searchbox", { name: "Căutați adrese" })).toBeInTheDocument();
      expect(screen.getByRole("columnheader", { name: "Spațiu" })).toBeInTheDocument();
      expect(screen.getByText("Autentificare suspendată")).toBeInTheDocument();
      expect(screen.getByText("Răspuns automat activ")).toBeInTheDocument();
      expect(screen.getByText("Activă")).toBeInTheDocument();
      expect(rawKeys(NAMES)).toEqual([]);

      await user.click(screen.getByRole("tab", { name: "Redirecționări (2)" }));
      expect(await screen.findByRole("columnheader", { name: "Redirecționează către" })).toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Ștergeți hello@first.test" })).toBeInTheDocument();
      expect(rawKeys(NAMES)).toEqual([]);
    });

    it("translates the empty lists", async () => {
      api.emailsListAll.mockResolvedValue({ data: [] });
      api.forwardersListAll.mockResolvedValue({ data: [] });
      const user = userEvent.setup();
      renderPage();

      expect(await screen.findByText("Nu există încă cutii poștale")).toBeInTheDocument();
      await user.click(screen.getByRole("tab", { name: "Redirecționări (0)" }));
      expect(await screen.findByText("Nu există încă redirecționări")).toBeInTheDocument();
      expect(rawKeys(NAMES)).toEqual([]);
    });

    it("translates the new mailbox and new forwarder dialogs", async () => {
      const user = userEvent.setup();
      renderPage();

      await user.click(await screen.findByRole("button", { name: "Cutie poștală nouă" }));
      const mailboxDialog = await screen.findByRole("dialog", { name: "Cutie poștală nouă" });
      expect(within(mailboxDialog).getByLabelText("Confirmați parola")).toBeInTheDocument();
      expect(within(mailboxDialog).getByRole("button", { name: "Afișați parola" })).toBeInTheDocument();
      expect(within(mailboxDialog).getByRole("button", { name: "Creați cutia poștală" })).toBeDisabled();
      expect(rawKeys(NAMES)).toEqual([]);
      await user.click(within(mailboxDialog).getByRole("button", { name: "Anulați" }));

      await user.click(screen.getByRole("tab", { name: "Redirecționări (2)" }));
      await user.click(await screen.findByRole("button", { name: "Redirecționare nouă" }));
      const forwarderDialog = await screen.findByRole("dialog", { name: "Redirecționare nouă" });
      expect(within(forwarderDialog).getByPlaceholderText("nume@example.com")).toBeInTheDocument();
      expect(within(forwarderDialog).getByRole("button", { name: "Creați redirecționarea" })).toBeDisabled();
      expect(rawKeys(NAMES)).toEqual([]);
    });

    it("translates the domain settings and the spam filter", async () => {
      const user = userEvent.setup();
      renderPage("/email?tab=settings&domain=d1");

      expect(await screen.findByText("Setări de email pentru first.test")).toBeInTheDocument();
      expect(screen.getByRole("combobox", { name: "Rutare email" })).toHaveTextContent("Locală");
      expect(screen.getByRole("combobox", { name: "MTA-STS" })).toHaveTextContent("Dezactivat");
      expect(await screen.findByRole("group", { name: "Mesaje primite (IMAP)" })).toBeInTheDocument();
      expect(rawKeys(NAMES)).toEqual([]);

      await user.click(screen.getByRole("tab", { name: "Filtru spam" }));
      expect(await screen.findByLabelText("Expeditori permiși (o adresă sau un domeniu pe rând)")).toHaveValue("trusted@example.com");
      expect(screen.getByLabelText("Prag de scor spam")).toHaveAccessibleDescription(/Lăsați 0/);
      expect(screen.getByText(/Se aplică tuturor cutiilor poștale ale acestui cont\./)).toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Salvați filtrul spam" })).toBeEnabled();
      expect(rawKeys(NAMES)).toEqual([]);
    });
  });
});
