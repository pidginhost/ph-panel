/**
 * MailboxDetailPage: one mailbox at /email/:id/:section. Every action that
 * used to hang off the list row lives in a section here, and the section
 * is part of the URL so a link or reload lands on it.
 */

import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { Link, Outlet, RouterProvider, createMemoryRouter, useLocation } from "react-router";
import { TooltipProvider } from "@phpanel/ui/components/tooltip";
import { toast } from "sonner";
import { ApiError } from "@phpanel/core-shared/lib/api/client";
import i18n from "@phpanel/core-shared/i18n";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";

const api = vi.hoisted(() => ({
  get: vi.fn(),
  usage: vi.fn(),
  cleanup: vi.fn(),
  updateAutoresponder: vi.fn(),
  updateFilters: vi.fn(),
  resetPassword: vi.fn(),
  exportMailbox: vi.fn(),
  importMailbox: vi.fn(),
  deleteMailbox: vi.fn(),
  quotaError: vi.fn(),
  forwardersListAll: vi.fn(),
  forwardersCreate: vi.fn(),
  forwardersDelete: vi.fn(),
  appsList: vi.fn(),
  launch: vi.fn(),
  clientSettings: vi.fn(),
  updateQuota: vi.fn(),
  updateSuspension: vi.fn(),
  atLimit: vi.fn(),
  remainingLabel: vi.fn(),
}));

vi.mock("../../lib/api/account", () => ({
  apps: { list: api.appsList },
  domains: { mailClientSettings: api.clientSettings },
  emailAccounts: {
    get: api.get,
    usage: api.usage,
    cleanup: api.cleanup,
    updateAutoresponder: api.updateAutoresponder,
    updateFilters: api.updateFilters,
    resetPassword: api.resetPassword,
    exportMailbox: api.exportMailbox,
    importMailbox: api.importMailbox,
    delete: api.deleteMailbox,
    updateQuota: api.updateQuota,
    updateSuspension: api.updateSuspension,
  },
  emailForwarders: { listAll: api.forwardersListAll, create: api.forwardersCreate, delete: api.forwardersDelete },
}));
vi.mock("../../lib/launch-app", () => ({ launchAppWindow: api.launch }));
vi.mock("../../hooks/useQuota", () => ({
  useQuota: () => ({ atLimit: api.atLimit, remainingLabel: api.remainingLabel, refresh: vi.fn(), error: api.quotaError() ?? null }),
}));
vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }));

import { MailboxDetailPage } from "./MailboxDetailPage";

beforeAll(() => {
  Element.prototype.hasPointerCapture ??= () => false;
  Element.prototype.setPointerCapture ??= () => {};
  Element.prototype.releasePointerCapture ??= () => {};
  Element.prototype.scrollIntoView ??= () => {};
});

function mailbox(extra: Record<string, unknown> = {}) {
  return {
    id: "m1", domain_id: "d1", local_part: "info", quota_mb: 1000, used_mb: 400, status: "active",
    autoresponder_enabled: false, autoresponder_subject: "", autoresponder_body: "", filters: [],
    login_suspended: false, incoming_suspended: false, outgoing_suspended: false,
    domain_name: "first.test", ...extra,
  };
}

function usage(folders: { name: string; bytes: number; messages: number }[]) {
  return {
    address: "info@first.test",
    total_bytes: folders.reduce((sum, f) => sum + f.bytes, 0),
    total_messages: folders.reduce((sum, f) => sum + f.messages, 0),
    folders: folders.map((f) => ({ folder: f.name, display_name: f.name, bytes: f.bytes, messages: f.messages })),
  };
}

function deferred<T>() {
  let resolve!: (value: T) => void;
  const promise = new Promise<T>((res) => { resolve = res; });
  return { promise, resolve };
}

function LocationProbe() {
  const location = useLocation();
  return <output data-testid="location">{location.pathname + location.search}</output>;
}

type Entry = string | { pathname: string; state?: unknown };

// A data router, as in the app, so the page can block navigation. The
// layout adds a link outside the page, standing in for the sidebar.
function renderAt(entry: Entry, history: Entry[] = []) {
  const router = createMemoryRouter([
    {
      element: (
        <>
          <Outlet />
          <Link to="/apps">Elsewhere</Link>
          <LocationProbe />
        </>
      ),
      children: [
        { path: "/email", element: <p>Email list</p> },
        { path: "/apps", element: <p>Apps</p> },
        { path: "/email/:id/:section?", element: <MailboxDetailPage /> },
      ],
    },
  ], { initialEntries: [...history, entry], initialIndex: history.length });
  const view = render(<TooltipProvider><RouterProvider router={router} /></TooltipProvider>);
  return { ...view, router };
}

const MB = 1024 * 1024;

describe("MailboxDetailPage", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    for (const fn of Object.values(api)) fn.mockReset();
    api.get.mockResolvedValue({ data: mailbox() });
    api.usage.mockResolvedValue({ data: usage([{ name: "Inbox", bytes: 3 * MB, messages: 9 }, { name: "Trash", bytes: MB, messages: 2 }]) });
    api.forwardersListAll.mockResolvedValue({ data: [] });
    api.appsList.mockResolvedValue({ data: [{ app: "webmail", enabled: true }] });
    api.atLimit.mockReturnValue(false);
    api.remainingLabel.mockReturnValue("");
  });

  it("shows the mailbox header and its storage overview", async () => {
    renderAt("/email/m1");
    expect(await screen.findByRole("heading", { name: "info@first.test" })).toBeInTheDocument();
    expect(screen.getByText("400 MB of 1000 MB")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Open webmail" })).toBeInTheDocument();
    expect(await screen.findByRole("listitem", { name: "Inbox" })).toHaveTextContent("3 MB, 9 messages");
    expect(api.get).toHaveBeenCalledWith("m1");
  });

  it("shows a large quota in GB", async () => {
    api.get.mockResolvedValue({ data: mailbox({ used_mb: 1536, quota_mb: 5120 }) });
    renderAt("/email/m1");
    expect(await screen.findByText("1.5 GB of 5 GB")).toBeInTheDocument();
    expect(screen.getByRole("progressbar", { name: "Storage used by info@first.test" })).toHaveAttribute("aria-valuetext", "1.5 GB of 5 GB");
  });

  it("says to allow pop-ups when the browser blocks the webmail tab", async () => {
    const user = userEvent.setup();
    api.launch.mockResolvedValue({ ok: false, reason: "popup_blocked" });
    renderAt("/email/m1");
    await user.click(await screen.findByRole("button", { name: "Open webmail" }));
    expect(api.launch).toHaveBeenCalledWith("webmail");
    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("Your browser blocked the new tab. Allow pop-ups for this site and try again."));
  });

  it("says when the mailbox does not exist", async () => {
    api.get.mockRejectedValue(new ApiError("Email account not found", "email_account_not_found", 404));
    renderAt("/email/gone");
    expect(await screen.findByText("This mailbox does not exist or was deleted.")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Back to email" })).toHaveAttribute("href", "/email");
  });

  it("opens the section named in the URL and switches sections through links", async () => {
    const user = userEvent.setup();
    renderAt("/email/m1/filters");
    expect(await screen.findByRole("button", { name: "Add filter" })).toBeInTheDocument();
    await user.click(screen.getByRole("link", { name: "Password" }));
    expect(screen.getByTestId("location")).toHaveTextContent("/email/m1/password");
    expect(screen.getByLabelText("New password")).toBeInTheDocument();
  });

  it("keeps the list filter in the back link", async () => {
    renderAt({ pathname: "/email/m1", state: { listSearch: "?domain=d1" } });
    expect(await screen.findByRole("link", { name: "Email" })).toHaveAttribute("href", "/email?domain=d1");
  });

  describe("manage storage", () => {
    it("deletes old messages at the chosen age", async () => {
      const user = userEvent.setup();
      api.cleanup.mockResolvedValue({ data: { message: "Removed 4 messages", removed_messages: 4, usage: usage([{ name: "Inbox", bytes: MB, messages: 5 }]) } });
      renderAt("/email/m1");
      const inbox = await screen.findByRole("listitem", { name: "Inbox" });
      // The live usage check reloads the mailbox once by itself.
      await waitFor(() => expect(api.get).toHaveBeenCalledTimes(2));
      await user.click(screen.getByRole("combobox", { name: "Delete messages older than" }));
      await user.click(await screen.findByRole("option", { name: "90 days" }));
      await user.click(within(inbox).getByRole("button", { name: "Delete older than 90 days" }));

      const confirm = await screen.findByRole("alertdialog", { name: "Delete messages older than 90 days from Inbox?" });
      expect(confirm).toHaveTextContent("cannot be restored");
      expect(api.cleanup).not.toHaveBeenCalled();
      await user.click(within(confirm).getByRole("button", { name: "Delete messages" }));

      expect(api.cleanup).toHaveBeenCalledWith("m1", { action: "delete_older_than", folder: "Inbox", older_than_days: 90 });
      expect(toast.success).toHaveBeenCalledWith("4 messages deleted");
      await waitFor(() => expect(screen.getByRole("listitem", { name: "Inbox" })).toHaveTextContent("1 MB, 5 messages"));
      expect(api.get).toHaveBeenCalledTimes(3);
    });

    it("changes the quota and reloads the mailbox", async () => {
      const user = userEvent.setup();
      api.updateQuota.mockResolvedValue({ data: mailbox({ quota_mb: 2000 }) });
      renderAt("/email/m1");
      await screen.findByRole("listitem", { name: "Inbox" });
      // The live usage check reloads the mailbox once by itself.
      await waitFor(() => expect(api.get).toHaveBeenCalledTimes(2));
      const quota = screen.getByLabelText("Quota (MB)");
      expect(quota).toHaveValue(1000);
      await user.clear(quota);
      await user.type(quota, "2000");
      await user.click(screen.getByRole("button", { name: "Save quota" }));
      expect(api.updateQuota).toHaveBeenCalledWith("m1", { quota_mb: 2000 });
      await waitFor(() => expect(api.get).toHaveBeenCalledTimes(3));
    });

    it("checks the quota against the usage the storage check just reported", async () => {
      const user = userEvent.setup();
      // The cached usage is 400 MB; the live check finds 200 MB and the
      // mailbox reloaded after it reports that.
      api.get.mockResolvedValueOnce({ data: mailbox() }).mockResolvedValue({ data: mailbox({ used_mb: 200 }) });
      api.usage.mockResolvedValue({ data: usage([{ name: "Inbox", bytes: 200 * MB, messages: 9 }]) });
      api.updateQuota.mockResolvedValue({ data: mailbox({ used_mb: 200, quota_mb: 300 }) });
      renderAt("/email/m1");
      await screen.findByRole("listitem", { name: "Inbox" });
      await waitFor(() => expect(api.get).toHaveBeenCalledTimes(2));
      const quota = screen.getByLabelText("Quota (MB)");
      await user.clear(quota);
      await user.type(quota, "300");
      expect(screen.queryByText(/Clean it up before setting a lower quota/)).not.toBeInTheDocument();
      await user.click(screen.getByRole("button", { name: "Save quota" }));
      expect(api.updateQuota).toHaveBeenCalledWith("m1", { quota_mb: 300 });
    });

    it("refuses a quota below the current usage without asking the server", async () => {
      const user = userEvent.setup();
      renderAt("/email/m1");
      const quota = await screen.findByLabelText("Quota (MB)");
      await user.clear(quota);
      await user.type(quota, "300");
      expect(screen.getByText("The mailbox already uses 400 MB. Clean it up before setting a lower quota.")).toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Save quota" })).toBeDisabled();
      expect(api.updateQuota).not.toHaveBeenCalled();
    });

    it("empties the trash", async () => {
      const user = userEvent.setup();
      api.cleanup.mockResolvedValue({ data: { message: "", usage: usage([{ name: "Inbox", bytes: 3 * MB, messages: 9 }]) } });
      renderAt("/email/m1");
      const trash = await screen.findByRole("listitem", { name: "Trash" });
      await user.click(within(trash).getByRole("button", { name: "Empty" }));
      const confirm = await screen.findByRole("alertdialog", { name: "Delete every message in Trash?" });
      expect(api.cleanup).not.toHaveBeenCalled();
      await user.click(within(confirm).getByRole("button", { name: "Delete messages" }));
      expect(api.cleanup).toHaveBeenCalledWith("m1", { action: "empty_folder", folder: "Trash" });
      await waitFor(() => expect(screen.queryByRole("listitem", { name: "Trash" })).not.toBeInTheDocument());
    });

    it("keeps the cleanup confirmation open when Escape is pressed while it runs", async () => {
      const user = userEvent.setup();
      const request = deferred<unknown>();
      api.cleanup.mockReturnValue(request.promise);
      renderAt("/email/m1");
      const trash = await screen.findByRole("listitem", { name: "Trash" });
      await user.click(within(trash).getByRole("button", { name: "Empty" }));
      const confirm = await screen.findByRole("alertdialog", { name: "Delete every message in Trash?" });
      await user.click(within(confirm).getByRole("button", { name: "Delete messages" }));
      expect(within(confirm).getByRole("button", { name: "Deleting..." })).toBeDisabled();
      await user.keyboard("{Escape}");
      expect(screen.getByRole("alertdialog")).toBeInTheDocument();

      await act(async () => { request.resolve({ data: { message: "", removed_messages: 2, usage: usage([{ name: "Inbox", bytes: 3 * MB, messages: 9 }]) } }); });
      await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
      expect(toast.success).toHaveBeenCalledWith("2 messages deleted");
    });

    it("keeps the mail when a cleanup is cancelled", async () => {
      const user = userEvent.setup();
      renderAt("/email/m1");
      const inbox = await screen.findByRole("listitem", { name: "Inbox" });
      await user.click(within(inbox).getByRole("button", { name: "Delete older than 30 days" }));
      await user.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: "Cancel" }));

      await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
      expect(api.cleanup).not.toHaveBeenCalled();
      expect(toast.success).not.toHaveBeenCalled();
    });

    it("shows small folders in KB and large ones in GB so they can be compared", async () => {
      api.usage.mockResolvedValue({
        data: usage([
          { name: "Tiny", bytes: 300, messages: 1 },
          { name: "Notes", bytes: 3 * 1024, messages: 1 },
          { name: "Drafts", bytes: 900 * 1024, messages: 4 },
          { name: "Sent", bytes: 1.5 * MB, messages: 7 },
          { name: "Archive", bytes: 2560 * MB, messages: 30 },
          { name: "Empty", bytes: 0, messages: 0 },
        ]),
      });
      renderAt("/email/m1");
      expect(await screen.findByRole("listitem", { name: "Notes" })).toHaveTextContent("3 KB, 1 message");
      expect(screen.getByRole("listitem", { name: "Tiny" })).toHaveTextContent("300 B, 1 message");
      expect(screen.getByRole("listitem", { name: "Drafts" })).toHaveTextContent("900 KB, 4 messages");
      expect(screen.getByRole("listitem", { name: "Sent" })).toHaveTextContent("1.5 MB, 7 messages");
      expect(screen.getByRole("listitem", { name: "Archive" })).toHaveTextContent("2.5 GB, 30 messages");
      expect(screen.getByRole("listitem", { name: "Empty" })).toHaveTextContent("0 B, 0 messages");
      expect(screen.getByText("2.5 GB in 43 messages")).toBeInTheDocument();
    });

    // The server answers a mail server it cannot reach with the bare code, which the client words.
    it("says in the server's plain words that the mail server cannot be reached", async () => {
      const user = userEvent.setup();
      const unreachable = new ApiError(i18n.t("errors.agent_call_failed"), "agent_call_failed", 502);
      api.usage.mockRejectedValueOnce(unreachable);
      api.cleanup.mockRejectedValue(unreachable);
      renderAt("/email/m1");
      const banner = await screen.findByRole("alert");
      expect(banner).toHaveTextContent("The server did not complete the request. Try again in a moment.");

      await user.click(within(banner).getByRole("button", { name: "Retry" }));
      const trash = await screen.findByRole("listitem", { name: "Trash" });
      await user.click(within(trash).getByRole("button", { name: "Empty" }));
      await user.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: "Delete messages" }));
      await waitFor(() => expect(toast.error).toHaveBeenCalledWith("The server did not complete the request. Try again in a moment."));
    });

    it("still shows a translated server error", async () => {
      api.usage.mockRejectedValue(new ApiError("Could not connect to the hosting node", "agent_dial_failed", 502));
      renderAt("/email/m1");
      expect(await screen.findByRole("alert")).toHaveTextContent("Could not connect to the hosting node");
    });

    it("ignores storage from an earlier visit to the section", async () => {
      const user = userEvent.setup();
      const first = deferred<{ data: ReturnType<typeof usage> }>();
      api.usage.mockReturnValueOnce(first.promise).mockResolvedValueOnce({ data: usage([{ name: "Fresh", bytes: 0, messages: 0 }]) });
      renderAt("/email/m1");
      await screen.findByRole("heading", { name: "info@first.test" });
      await user.click(screen.getByRole("link", { name: "Filters" }));
      await user.click(screen.getByRole("link", { name: "Manage storage" }));
      expect(await screen.findByRole("listitem", { name: "Fresh" })).toBeInTheDocument();

      await act(async () => { first.resolve({ data: usage([{ name: "Stale", bytes: 0, messages: 0 }]) }); });
      expect(screen.queryByRole("listitem", { name: "Stale" })).not.toBeInTheDocument();
    });
  });

  describe("status", () => {
    it("explains each suspension and saves the three together", async () => {
      const user = userEvent.setup();
      api.updateSuspension.mockResolvedValue({ data: mailbox({ login_suspended: true }) });
      renderAt("/email/m1/status");

      const login = await screen.findByRole("switch", { name: "Suspend sign-in" });
      expect(login).not.toBeChecked();
      expect(screen.getByRole("switch", { name: "Suspend incoming mail" })).not.toBeChecked();
      expect(screen.getByRole("switch", { name: "Suspend outgoing mail" })).not.toBeChecked();
      expect(login).toHaveAccessibleDescription(/open sessions are signed out/i);
      expect(screen.getByRole("switch", { name: "Suspend incoming mail" })).toHaveAccessibleDescription(/forwarders/i);
      expect(screen.getByRole("switch", { name: "Suspend outgoing mail" })).toHaveAccessibleDescription(/auto-reply/i);
      expect(screen.getByRole("button", { name: "Save" })).toBeDisabled();

      await user.click(login);
      await user.click(screen.getByRole("button", { name: "Save" }));
      expect(api.updateSuspension).toHaveBeenCalledWith("m1", { login: true, incoming: false, outgoing: false });
      await waitFor(() => expect(api.get).toHaveBeenCalledTimes(2));
      expect(toast.success).toHaveBeenCalledWith("Mailbox status saved");
    });

    it("shows the current suspensions in the switches and the header", async () => {
      api.get.mockResolvedValue({ data: mailbox({ incoming_suspended: true, outgoing_suspended: true }) });
      renderAt("/email/m1/status");
      expect(await screen.findByRole("switch", { name: "Suspend incoming mail" })).toBeChecked();
      expect(screen.getByRole("switch", { name: "Suspend outgoing mail" })).toBeChecked();
      expect(screen.getByRole("switch", { name: "Suspend sign-in" })).not.toBeChecked();
      expect(screen.getByText("Incoming suspended")).toBeInTheDocument();
      expect(screen.getByText("Outgoing suspended")).toBeInTheDocument();
      expect(screen.queryByText("Active")).not.toBeInTheDocument();
    });

    it("keeps the change when saving fails", async () => {
      const user = userEvent.setup();
      api.updateSuspension.mockRejectedValue(new ApiError("Email account not found", "email_account_not_found", 404));
      renderAt("/email/m1/status");
      await user.click(await screen.findByRole("switch", { name: "Suspend outgoing mail" }));
      await user.click(screen.getByRole("button", { name: "Save" }));
      await waitFor(() => expect(toast.error).toHaveBeenCalledWith("Email account not found"));
      expect(screen.getByRole("switch", { name: "Suspend outgoing mail" })).toBeChecked();
      expect(api.get).toHaveBeenCalledTimes(1);
    });

    it("asks before leaving with an unsaved change", async () => {
      const user = userEvent.setup();
      renderAt("/email/m1/status");
      await user.click(await screen.findByRole("switch", { name: "Suspend incoming mail" }));
      await user.click(screen.getByRole("link", { name: "Filters" }));
      await user.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: "Keep editing" }));
      expect(screen.getByTestId("location")).toHaveTextContent("/email/m1/status");
      expect(screen.getByRole("switch", { name: "Suspend incoming mail" })).toBeChecked();
    });
  });

  describe("autoresponder", () => {
    it("saves the reply and reloads the mailbox", async () => {
      const user = userEvent.setup();
      api.updateAutoresponder.mockResolvedValue({ data: mailbox({ autoresponder_enabled: true }) });
      renderAt("/email/m1/autoresponder");
      await user.click(await screen.findByRole("checkbox", { name: "Turn on auto-reply" }));
      await user.type(screen.getByLabelText("Message"), "Back on Monday.");
      await user.click(screen.getByRole("button", { name: "Save" }));

      expect(api.updateAutoresponder).toHaveBeenCalledWith("m1", {
        enabled: true, subject: "Out of office", body: "Back on Monday.",
      });
      await waitFor(() => expect(api.get).toHaveBeenCalledTimes(2));
      expect(toast.success).toHaveBeenCalledWith("Auto-reply saved");
      await user.click(screen.getByRole("link", { name: "Filters" }));
      expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument();
      expect(screen.getByTestId("location")).toHaveTextContent("/email/m1/filters");
    });

    it("shows what the server stored after a save", async () => {
      const user = userEvent.setup();
      api.get.mockResolvedValue({ data: mailbox({ autoresponder_enabled: true, autoresponder_subject: "Away", autoresponder_body: "Back Monday" }) });
      // The server stores what it is sent, and it can trim it.
      api.updateAutoresponder.mockResolvedValue({ data: mailbox({ autoresponder_subject: "Away", autoresponder_body: "Back Monday." }) });
      renderAt("/email/m1/autoresponder");
      expect(await screen.findByLabelText("Message")).toHaveValue("Back Monday");
      await user.click(screen.getByRole("checkbox", { name: "Turn on auto-reply" }));
      await user.click(screen.getByRole("button", { name: "Save" }));

      // Turning the reply off sends the text along, so the server keeps it for next time.
      expect(api.updateAutoresponder).toHaveBeenCalledWith("m1", { enabled: false, subject: "Away", body: "Back Monday" });
      await waitFor(() => expect(screen.getByLabelText("Message")).toHaveValue("Back Monday."));
      expect(screen.getByLabelText("Subject")).toHaveValue("Away");
      expect(screen.getByRole("checkbox", { name: "Turn on auto-reply" })).not.toBeChecked();
      await user.click(screen.getByRole("link", { name: "Password" }));
      expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument();
    });

    it("asks before leaving the section with unsaved changes", async () => {
      const user = userEvent.setup();
      renderAt("/email/m1/autoresponder");
      await user.click(await screen.findByRole("checkbox", { name: "Turn on auto-reply" }));
      await user.click(screen.getByRole("link", { name: "Filters" }));

      const confirm = await screen.findByRole("alertdialog", { name: "Discard unsaved changes?" });
      await user.click(within(confirm).getByRole("button", { name: "Keep editing" }));
      expect(screen.getByTestId("location")).toHaveTextContent("/email/m1/autoresponder");
      expect(screen.getByRole("checkbox", { name: "Turn on auto-reply" })).toBeChecked();

      await user.click(screen.getByRole("link", { name: "Filters" }));
      await user.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: "Discard changes" }));
      expect(screen.getByTestId("location")).toHaveTextContent("/email/m1/filters");
    });

    it("asks before following a link outside the page", async () => {
      const user = userEvent.setup();
      renderAt("/email/m1/autoresponder");
      await user.click(await screen.findByRole("checkbox", { name: "Turn on auto-reply" }));
      await user.click(screen.getByRole("link", { name: "Elsewhere" }));
      await user.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: "Keep editing" }));
      expect(screen.getByTestId("location")).toHaveTextContent("/email/m1/autoresponder");
      expect(screen.getByRole("checkbox", { name: "Turn on auto-reply" })).toBeChecked();
    });

    it("asks before going back in history", async () => {
      const user = userEvent.setup();
      const { router } = renderAt("/email/m1/autoresponder", ["/email"]);
      await user.click(await screen.findByRole("checkbox", { name: "Turn on auto-reply" }));
      await act(async () => { await router.navigate(-1); });
      await user.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: "Discard changes" }));
      await waitFor(() => expect(screen.getByTestId("location")).toHaveTextContent(/^\/email$/));
    });

    it("keeps the draft without asking when the current section is clicked", async () => {
      const user = userEvent.setup();
      renderAt("/email/m1/autoresponder");
      await user.click(await screen.findByRole("checkbox", { name: "Turn on auto-reply" }));
      await user.click(screen.getByRole("link", { name: "Auto-reply" }));
      expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument();
      expect(screen.getByRole("checkbox", { name: "Turn on auto-reply" })).toBeChecked();
      await user.click(screen.getByRole("link", { name: "Filters" }));
      expect(await screen.findByRole("alertdialog", { name: "Discard unsaved changes?" })).toBeInTheDocument();
    });

    it("keeps a draft when an unrelated refresh finishes", async () => {
      const user = userEvent.setup();
      // A quota save that is still running when the user moves on reloads
      // the mailbox once it ends.
      const saving = deferred<{ data: unknown }>();
      api.updateQuota.mockReturnValue(saving.promise);
      renderAt("/email/m1");
      await screen.findByRole("listitem", { name: "Inbox" });
      await waitFor(() => expect(api.get).toHaveBeenCalledTimes(2));
      const quota = screen.getByLabelText("Quota (MB)");
      await user.clear(quota);
      await user.type(quota, "2000");
      await user.click(screen.getByRole("button", { name: "Save quota" }));
      await user.click(screen.getByRole("link", { name: "Auto-reply" }));
      await user.click(await screen.findByRole("checkbox", { name: "Turn on auto-reply" }));
      await user.type(screen.getByLabelText("Message"), "Draft text");

      api.get.mockResolvedValue({ data: mailbox({ quota_mb: 2000 }) });
      await act(async () => { saving.resolve({ data: mailbox({ quota_mb: 2000 }) }); });
      // The header shows the reloaded mailbox, so the refresh has landed.
      expect(await screen.findByText("400 MB of 2 GB")).toBeInTheDocument();
      expect(screen.getByLabelText("Message")).toHaveValue("Draft text");
      expect(screen.getByRole("checkbox", { name: "Turn on auto-reply" })).toBeChecked();
    });

    it("leaves without asking when nothing changed", async () => {
      const user = userEvent.setup();
      renderAt("/email/m1/autoresponder");
      await screen.findByRole("checkbox", { name: "Turn on auto-reply" });
      await user.click(screen.getByRole("link", { name: "Filters" }));
      expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument();
      expect(screen.getByTestId("location")).toHaveTextContent("/email/m1/filters");
    });
  });

  it("saves filters", async () => {
    const user = userEvent.setup();
    api.updateFilters.mockResolvedValue({ data: mailbox() });
    renderAt("/email/m1/filters");
    await user.click(await screen.findByRole("button", { name: "Add filter" }));
    await user.type(screen.getByLabelText("Value"), "invoice");
    await user.type(screen.getByLabelText("Destination"), "Invoices");
    await user.click(screen.getByRole("button", { name: "Save" }));

    expect(api.updateFilters).toHaveBeenCalledWith("m1", [expect.objectContaining({
      field: "subject", operator: "contains", value: "invoice", action: "fileinto", destination: "Invoices",
    })]);
  });

  describe("filter rules", () => {
    function filter(extra: Record<string, unknown> = {}) {
      return { id: "r1", name: "Invoices", enabled: true, field: "subject", operator: "contains", value: "invoice", action: "fileinto", destination: "Invoices", ...extra };
    }

    it("says when the mailbox has no filters", async () => {
      const user = userEvent.setup();
      renderAt("/email/m1/filters");
      expect(await screen.findByText("No filters yet")).toBeInTheDocument();
      await user.click(screen.getByRole("button", { name: "Add filter" }));
      expect(screen.queryByText("No filters yet")).not.toBeInTheDocument();
    });

    it("shows an example of what the destination takes", async () => {
      const user = userEvent.setup();
      api.get.mockResolvedValue({ data: mailbox({ filters: [filter({ destination: "" })] }) });
      renderAt("/email/m1/filters");
      expect(await screen.findByLabelText("Destination")).toHaveAttribute("placeholder", "Folder");
      await user.click(screen.getByRole("combobox", { name: "Action" }));
      await user.click(await screen.findByRole("option", { name: "Forward to address" }));
      expect(screen.getByLabelText("Destination")).toHaveAttribute("placeholder", "name@example.com");
    });

    it("does not save a rule without a value", async () => {
      const user = userEvent.setup();
      renderAt("/email/m1/filters");
      await user.click(await screen.findByRole("button", { name: "Add filter" }));
      await user.click(screen.getByRole("button", { name: "Save" }));

      expect(screen.getByLabelText("Value")).toBeInvalid();
      expect(api.updateFilters).not.toHaveBeenCalled();
    });

    it("asks for a destination only when the action needs one", async () => {
      const user = userEvent.setup();
      api.updateFilters.mockResolvedValue({ data: mailbox() });
      renderAt("/email/m1/filters");
      await user.click(await screen.findByRole("button", { name: "Add filter" }));
      await user.type(screen.getByLabelText("Value"), "invoice");
      await user.click(screen.getByRole("button", { name: "Save" }));
      expect(screen.getByLabelText("Destination")).toBeInvalid();
      expect(api.updateFilters).not.toHaveBeenCalled();

      await user.click(screen.getByRole("combobox", { name: "Action" }));
      await user.click(await screen.findByRole("option", { name: "Keep in inbox" }));
      expect(screen.getByLabelText("Destination")).toBeDisabled();
      await user.click(screen.getByRole("button", { name: "Save" }));
      expect(api.updateFilters).toHaveBeenCalledWith("m1", [expect.objectContaining({ action: "keep", value: "invoice", destination: "" })]);
    });

    it("takes only an email address as a forwarding destination", async () => {
      const user = userEvent.setup();
      api.get.mockResolvedValue({ data: mailbox({ filters: [filter({ action: "redirect", destination: "not an address" })] }) });
      renderAt("/email/m1/filters");
      expect(await screen.findByRole("combobox", { name: "Action" })).toHaveTextContent("Forward to address");
      await user.click(screen.getByRole("button", { name: "Save" }));

      expect(screen.getByLabelText("Destination")).toBeInvalid();
      expect(api.updateFilters).not.toHaveBeenCalled();
    });

    it("limits the length of what a rule accepts", async () => {
      api.get.mockResolvedValue({ data: mailbox({ filters: [filter()] }) });
      renderAt("/email/m1/filters");
      expect(await screen.findByLabelText("Name")).toHaveAttribute("maxlength", "80");
      expect(screen.getByLabelText("Value")).toHaveAttribute("maxlength", "255");
      expect(screen.getByLabelText("Destination")).toHaveAttribute("maxlength", "255");
    });

    it("stops adding rules at the limit and says why", async () => {
      const user = userEvent.setup();
      api.get.mockResolvedValue({
        data: mailbox({ filters: Array.from({ length: 24 }, (_, i) => filter({ id: `r${i}`, name: `Rule ${i}` })) }),
      });
      renderAt("/email/m1/filters");
      const add = await screen.findByRole("button", { name: "Add filter" });
      expect(add).toBeEnabled();
      expect(screen.queryByText("A mailbox can have up to 25 filters.")).not.toBeInTheDocument();
      await user.click(add);
      expect(add).toBeDisabled();
      expect(screen.getByText("A mailbox can have up to 25 filters.")).toBeInTheDocument();
    });

    it("lays a rule out as condition first, then what to do", async () => {
      api.get.mockResolvedValue({ data: mailbox({ filters: [filter()] }) });
      renderAt("/email/m1/filters");
      await screen.findByLabelText("Value");
      const labels = screen.getAllByText(/^(Name|Field|Match|Value|Action|Destination)$/).map((label) => label.textContent);
      expect(labels).toEqual(["Name", "Field", "Match", "Value", "Action", "Destination"]);
    });

    it("says what each action does", async () => {
      const user = userEvent.setup();
      api.get.mockResolvedValue({ data: mailbox({ filters: [filter()] }) });
      renderAt("/email/m1/filters");
      await user.click(await screen.findByRole("combobox", { name: "Action" }));
      const options = (await screen.findAllByRole("option")).map((option) => option.textContent);
      expect(options).toEqual(["Move to folder", "Forward to address", "Delete the message", "Keep in inbox"]);
    });

    it("names the rule in each delete button", async () => {
      const user = userEvent.setup();
      api.get.mockResolvedValue({ data: mailbox({ filters: [filter()] }) });
      renderAt("/email/m1/filters");
      expect(await screen.findByRole("button", { name: "Delete Invoices" })).toBeInTheDocument();
      await user.click(screen.getByRole("button", { name: "Add filter" }));
      expect(screen.getByRole("button", { name: "Delete filter 2" })).toBeInTheDocument();
    });
  });

  it("lists only forwarders that involve this mailbox", async () => {
    api.forwardersListAll.mockResolvedValue({
      data: [
        { id: "f1", domain_id: "d1", source: "info@first.test", destination: "me@example.test" },
        { id: "f2", domain_id: "d1", source: "sales@first.test", destination: "info@first.test" },
        { id: "f3", domain_id: "d1", source: "other@first.test", destination: "else@example.test" },
      ],
    });
    renderAt("/email/m1/forwarding");
    expect(await screen.findByText("me@example.test")).toBeInTheDocument();
    expect(screen.getByText("sales@first.test")).toBeInTheDocument();
    expect(screen.queryByText("other@first.test")).not.toBeInTheDocument();
  });

  it("keeps typed forwarder input when the forwarder list finishes loading", async () => {
    const user = userEvent.setup();
    const list = deferred<{ data: [] }>();
    api.forwardersListAll.mockReturnValue(list.promise);
    renderAt("/email/m1/forwarding");
    await user.click(await screen.findByRole("button", { name: "New forwarder" }));
    const dialog = await screen.findByRole("dialog", { name: "New forwarder" });
    // The source starts as this mailbox's own name.
    await user.clear(within(dialog).getByLabelText("Address"));
    await user.type(within(dialog).getByLabelText("Address"), "hello");
    await act(async () => { list.resolve({ data: [] }); });
    expect(within(dialog).getByLabelText("Address")).toHaveValue("hello");
  });

  it("starts a new forwarder from this mailbox's address", async () => {
    const user = userEvent.setup();
    api.forwardersCreate.mockResolvedValue({ data: { id: "f9", domain_id: "d1", source: "info@first.test", destination: "me@example.test" } });
    renderAt("/email/m1/forwarding");
    await user.click(await screen.findByRole("button", { name: "New forwarder" }));
    const dialog = await screen.findByRole("dialog", { name: "New forwarder" });
    expect(within(dialog).getByLabelText("Address")).toHaveValue("info");
    await user.type(within(dialog).getByLabelText("Forwards to"), "me@example.test");
    await user.click(within(dialog).getByRole("button", { name: "Create forwarder" }));
    expect(api.forwardersCreate).toHaveBeenCalledWith("d1", { source: "info", destination: "me@example.test", catch_all: false });
  });

  it("keeps this mailbox's forwarders on screen under the error when a refresh fails", async () => {
    const user = userEvent.setup();
    api.forwardersListAll
      .mockResolvedValueOnce({ data: [{ id: "f1", domain_id: "d1", source: "info@first.test", destination: "me@example.test" }] })
      .mockRejectedValueOnce(new Error("Refresh failed"));
    api.forwardersCreate.mockResolvedValue({ data: { id: "f9", domain_id: "d1", source: "info@first.test", destination: "two@example.test" } });
    renderAt("/email/m1/forwarding");
    await screen.findByText("me@example.test");
    await user.click(screen.getByRole("button", { name: "New forwarder" }));
    const dialog = await screen.findByRole("dialog", { name: "New forwarder" });
    await user.type(within(dialog).getByLabelText("Forwards to"), "two@example.test");
    await user.click(within(dialog).getByRole("button", { name: "Create forwarder" }));

    expect(await screen.findByRole("alert")).toHaveTextContent("Refresh failed");
    expect(screen.getByText("me@example.test")).toBeInTheDocument();
  });

  it("says on the forwarding section when the plan limits could not be read", async () => {
    api.quotaError.mockReturnValue("Could not check your plan limits. Reload the page to try again.");
    renderAt("/email/m1/forwarding");

    expect(await screen.findByText("Could not check your plan limits. Reload the page to try again.")).toBeInTheDocument();
  });

  it("says why a new forwarder cannot be added at the plan limit", async () => {
    api.atLimit.mockImplementation((key: string) => key === "email_forwarders");
    api.remainingLabel.mockReturnValue("5 of 5 used");
    renderAt("/email/m1/forwarding");
    expect(await screen.findByRole("button", { name: "New forwarder" })).toBeDisabled();
    expect(screen.getByText(/Forwarder limit reached/)).toHaveTextContent("5 of 5 used");
  });

  describe("connect a mail app", () => {
    it("lists the servers with the mailbox address as the username", async () => {
      api.clientSettings.mockResolvedValue({
        data: {
          domain: "first.test", mail_routing: "local",
          incoming: { protocol: "imap", host: "mail.first.test", port: 993, security: "tls" },
          outgoing: { protocol: "smtp", host: "mail.first.test", port: 587, security: "starttls" },
        },
      });
      renderAt("/email/m1/connect");
      const incoming = await screen.findByRole("group", { name: "Incoming mail (IMAP)" });
      expect(incoming).toHaveTextContent("mail.first.test");
      expect(incoming).toHaveTextContent("993");
      expect(incoming).toHaveTextContent("SSL/TLS");
      const outgoing = screen.getByRole("group", { name: "Outgoing mail (SMTP)" });
      expect(outgoing).toHaveTextContent("587");
      expect(outgoing).toHaveTextContent("STARTTLS");
      expect(screen.getByRole("group", { name: "Sign in" })).toHaveTextContent("info@first.test");
      expect(screen.getByRole("button", { name: "Copy info@first.test" })).toBeInTheDocument();
      expect(api.clientSettings).toHaveBeenCalledWith("d1");
    });

    it("points a remotely routed domain at its provider", async () => {
      api.clientSettings.mockResolvedValue({ data: { domain: "first.test", mail_routing: "remote" } });
      renderAt("/email/m1/connect");
      expect(await screen.findByText(/handled by another provider/)).toBeInTheDocument();
      expect(screen.queryByRole("group", { name: "Incoming mail (IMAP)" })).not.toBeInTheDocument();
    });
  });

  it("says in the server's plain words that an import cannot reach the mail server", async () => {
    const user = userEvent.setup();
    api.importMailbox.mockRejectedValue(new ApiError(i18n.t("errors.agent_call_failed"), "agent_call_failed", 502));
    const { container } = renderAt("/email/m1/backup");
    await screen.findByRole("button", { name: "Export mailbox" });
    await user.upload(container.querySelector('input[type="file"]') as HTMLInputElement, new File(["a"], "a.tar.gz"));
    await user.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: "Import" }));
    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("The server did not complete the request. Try again in a moment."));
  });

  it("imports an archive after confirmation", async () => {
    const user = userEvent.setup();
    api.importMailbox.mockResolvedValue({ data: { message: "Imported 12 messages" } });
    const { container } = renderAt("/email/m1/backup");
    await screen.findByRole("button", { name: "Export mailbox" });
    const file = new File(["archive"], "info.maildir.tar.gz", { type: "application/gzip" });
    await user.upload(container.querySelector('input[type="file"]') as HTMLInputElement, file);

    const confirm = await screen.findByRole("alertdialog", { name: "Import into info@first.test?" });
    expect(confirm).toHaveTextContent("Messages already in the mailbox stay");
    await user.click(within(confirm).getByRole("button", { name: "Import" }));
    expect(api.importMailbox).toHaveBeenCalledWith("m1", file);
    expect(toast.success).toHaveBeenCalledWith("Mailbox imported");
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
  });

  it("keeps the import confirmation open when Escape is pressed while the archive uploads", async () => {
    const user = userEvent.setup();
    const request = deferred<unknown>();
    api.importMailbox.mockReturnValue(request.promise);
    renderAt("/email/m1/backup");
    await user.upload(await screen.findByLabelText("Import mailbox"), new File(["archive"], "info.maildir.tar.gz", { type: "application/gzip" }));
    const confirm = await screen.findByRole("alertdialog", { name: "Import into info@first.test?" });
    await user.click(within(confirm).getByRole("button", { name: "Import" }));
    expect(within(confirm).getByRole("button", { name: "Importing..." })).toBeDisabled();
    await user.keyboard("{Escape}");
    expect(screen.getByRole("alertdialog")).toBeInTheDocument();

    await act(async () => { request.resolve({ data: { message: "" } }); });
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(api.importMailbox).toHaveBeenCalledTimes(1);
  });

  it("refuses an archive over the import limit before uploading it", async () => {
    const user = userEvent.setup();
    const { container } = renderAt("/email/m1/backup");
    await screen.findByRole("button", { name: "Export mailbox" });
    expect(screen.getByText(/archive of up to 512 MB/)).toBeInTheDocument();
    const file = new File(["archive"], "huge.tar.gz", { type: "application/gzip" });
    Object.defineProperty(file, "size", { value: 512 * 1024 * 1024 + 1 });
    await user.upload(container.querySelector('input[type="file"]') as HTMLInputElement, file);

    expect(toast.error).toHaveBeenCalledWith("huge.tar.gz is larger than 512 MB. Choose a smaller archive.");
    expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument();
    expect(api.importMailbox).not.toHaveBeenCalled();
  });

  it("accepts an archive exactly at the import limit", async () => {
    const user = userEvent.setup();
    const { container } = renderAt("/email/m1/backup");
    await screen.findByRole("button", { name: "Export mailbox" });
    const file = new File(["archive"], "full.tar.gz", { type: "application/gzip" });
    Object.defineProperty(file, "size", { value: 512 * 1024 * 1024 });
    await user.upload(container.querySelector('input[type="file"]') as HTMLInputElement, file);
    expect(await screen.findByRole("alertdialog", { name: "Import into info@first.test?" })).toBeInTheDocument();
    expect(toast.error).not.toHaveBeenCalled();
  });

  describe("password", () => {
    it("rejects a mismatched confirmation", async () => {
      const user = userEvent.setup();
      renderAt("/email/m1/password");
      await user.type(await screen.findByLabelText("New password"), "first-secret");
      await user.type(screen.getByLabelText("Confirm password"), "other-secret");
      await user.click(screen.getByRole("button", { name: "Change password" }));
      expect(toast.error).toHaveBeenCalledWith("Passwords do not match");
      expect(api.resetPassword).not.toHaveBeenCalled();
    });

    it("explains the icon buttons beside the password in a tooltip", async () => {
      const user = userEvent.setup();
      renderAt("/email/m1/password");
      // Copy is disabled, and skipped by the keyboard, until something is typed.
      await user.type(await screen.findByLabelText("New password"), "x");
      await user.tab();
      expect(screen.getByRole("button", { name: "Show password" })).toHaveFocus();
      expect(await screen.findByRole("tooltip")).toHaveTextContent("Show password");
      await user.tab();
      expect(screen.getByRole("button", { name: "Copy password" })).toHaveFocus();
      await waitFor(() => expect(screen.getByRole("tooltip")).toHaveTextContent("Copy password"));
    });

    it("generates a password into both fields, shows it and saves it", async () => {
      const user = userEvent.setup();
      api.resetPassword.mockResolvedValue({ data: mailbox() });
      renderAt("/email/m1/password");
      const password = await screen.findByLabelText("New password") as HTMLInputElement;
      expect(password).toHaveAttribute("type", "password");
      expect(screen.getByRole("button", { name: "Copy password" })).toBeDisabled();
      await user.click(screen.getByRole("button", { name: "Generate" }));

      const generated = password.value;
      expect(generated).toHaveLength(20);
      expect(screen.getByLabelText("Confirm password")).toHaveValue(generated);
      expect(password).toHaveAttribute("type", "text");
      expect(screen.getByRole("button", { name: "Copy password" })).toBeEnabled();
      await user.click(screen.getByRole("button", { name: "Change password" }));

      expect(api.resetPassword).toHaveBeenCalledWith("m1", { password: generated });
      await waitFor(() => expect(screen.getByLabelText("New password")).toHaveValue(""));
      // The next password is typed hidden again.
      expect(screen.getByLabelText("New password")).toHaveAttribute("type", "password");
    });

    it("shows and hides what is typed", async () => {
      const user = userEvent.setup();
      renderAt("/email/m1/password");
      await user.type(await screen.findByLabelText("New password"), "typed-secret");
      await user.click(screen.getByRole("button", { name: "Show password" }));
      expect(screen.getByLabelText("New password")).toHaveAttribute("type", "text");
      expect(screen.getByLabelText("Confirm password")).toHaveAttribute("type", "text");
      await user.click(screen.getByRole("button", { name: "Hide password" }));
      expect(screen.getByLabelText("New password")).toHaveAttribute("type", "password");
    });

    it("changes the password", async () => {
      const user = userEvent.setup();
      api.resetPassword.mockResolvedValue({ data: mailbox() });
      renderAt("/email/m1/password");
      await user.type(await screen.findByLabelText("New password"), "same-secret");
      await user.type(screen.getByLabelText("Confirm password"), "same-secret");
      await user.click(screen.getByRole("button", { name: "Change password" }));
      expect(api.resetPassword).toHaveBeenCalledWith("m1", { password: "same-secret" });
      await waitFor(() => expect(screen.getByLabelText("New password")).toHaveValue(""));
    });
  });

  it("shows that an export from the delete section is running", async () => {
    const user = userEvent.setup();
    api.exportMailbox.mockReturnValue(deferred<unknown>().promise);
    renderAt("/email/m1/delete");
    await user.click(await screen.findByRole("button", { name: "Export mailbox" }));

    expect(screen.getByRole("button", { name: "Exporting..." })).toBeDisabled();
    expect(screen.queryByRole("button", { name: "Export mailbox" })).not.toBeInTheDocument();
    expect(api.exportMailbox).toHaveBeenCalledWith("m1");
  });

  it("deletes only after the address is typed and returns to the list", async () => {
    const user = userEvent.setup();
    api.deleteMailbox.mockResolvedValue({});
    renderAt({ pathname: "/email/m1/delete", state: { listSearch: "?domain=d1" } });
    const button = await screen.findByRole("button", { name: "Delete mailbox" });
    expect(button).toBeDisabled();
    await user.type(screen.getByLabelText("Type info@first.test to confirm"), "info@first");
    expect(button).toBeDisabled();
    await user.type(screen.getByLabelText("Type info@first.test to confirm"), ".test");
    await user.click(button);

    expect(api.deleteMailbox).toHaveBeenCalledWith("m1");
    await waitFor(() => expect(screen.getByTestId("location")).toHaveTextContent("/email?domain=d1"));
  });

  describe("in Romanian", () => {
    // Domain and host names have the shape of a translation key.
    const NAMES = ["first.test", "mail.first.test"];

    beforeEach(async () => {
      await i18n.changeLanguage("ro");
      api.clientSettings.mockResolvedValue({
        data: {
          domain: "first.test", mail_routing: "local",
          incoming: { protocol: "imap", host: "mail.first.test", port: 993, security: "tls" },
          outgoing: { protocol: "smtp", host: "mail.first.test", port: 587, security: "starttls" },
        },
      });
    });
    afterEach(async () => { await i18n.changeLanguage("en"); });

    it.each([
      ["", "button", "Salvați cota"],
      ["/status", "switch", "Suspendați autentificarea"],
      ["/autoresponder", "checkbox", "Activați răspunsul automat"],
      ["/filters", "button", "Adăugați un filtru"],
      ["/forwarding", "button", "Redirecționare nouă"],
      ["/connect", "group", "Mesaje primite (IMAP)"],
      ["/backup", "button", "Exportați cutia poștală"],
      ["/password", "button", "Schimbați parola"],
      ["/delete", "textbox", "Scrieți info@first.test pentru a confirma"],
    ])("translates the section at /email/m1%s", async (path, role, name) => {
      renderAt(`/email/m1${path}`);

      expect(await screen.findByRole(role, { name })).toBeInTheDocument();
      const sections = screen.getByRole("navigation", { name: "Secțiunile cutiei poștale" });
      expect(within(sections).getByRole("link", { name: "Backup" })).toBeInTheDocument();
      expect(screen.getByText("Activă")).toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Deschideți webmailul" })).toBeInTheDocument();
      expect(rawKeys(NAMES)).toEqual([]);
    });

    it("counts messages and days with the Romanian plural forms", async () => {
      api.usage.mockResolvedValue({
        data: usage([{ name: "Inbox", bytes: 3 * MB, messages: 25 }, { name: "Trash", bytes: MB, messages: 1 }]),
      });
      renderAt("/email/m1");

      const inbox = await screen.findByRole("listitem", { name: "Inbox" });
      expect(inbox).toHaveTextContent("3 MB, 25 de mesaje");
      expect(within(inbox).getByRole("button", { name: "Ștergeți mesajele mai vechi de 30 de zile" })).toBeInTheDocument();
      const trash = screen.getByRole("listitem", { name: "Trash" });
      expect(trash).toHaveTextContent("1 MB, 1 mesaj");
      expect(within(trash).getByRole("button", { name: "Goliți" })).toBeInTheDocument();
      expect(screen.getByText("4 MB în 26 de mesaje")).toBeInTheDocument();
      expect(rawKeys(NAMES)).toEqual([]);
    });

    it("translates the not found page and the unsaved changes prompt", async () => {
      api.get.mockRejectedValueOnce(new ApiError("Email account not found", "email_account_not_found", 404));
      const first = renderAt("/email/gone");
      expect(await screen.findByText("Această cutie poștală nu există sau a fost ștearsă.")).toBeInTheDocument();
      expect(screen.getByRole("link", { name: "Înapoi la email" })).toBeInTheDocument();
      expect(rawKeys(NAMES)).toEqual([]);
      first.unmount();

      const user = userEvent.setup();
      renderAt("/email/m1/status");
      await user.click(await screen.findByRole("switch", { name: "Suspendați autentificarea" }));
      await user.click(screen.getByRole("link", { name: "Elsewhere" }));
      const prompt = await screen.findByRole("alertdialog", { name: "Renunțați la modificările nesalvate?" });
      expect(within(prompt).getByRole("button", { name: "Continuați editarea" })).toBeInTheDocument();
      expect(within(prompt).getByRole("button", { name: "Renunțați la modificări" })).toBeInTheDocument();
      expect(rawKeys(NAMES)).toEqual([]);
    });
  });
});
