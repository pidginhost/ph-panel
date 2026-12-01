import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { TooltipProvider } from "@phpanel/ui/components/tooltip";
import i18n from "@phpanel/core-shared/i18n";
import { formatDateTime } from "@phpanel/core-shared/lib/format";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";

const { api, toast } = vi.hoisted(() => ({
  api: { orphans: vi.fn(), deleteOrphan: vi.fn(), adoptOrphan: vi.fn(), nodes: vi.fn(), accounts: vi.fn() },
  toast: { success: vi.fn(), error: vi.fn() },
}));

vi.mock("../../lib/api/admin", () => ({
  fleet: { orphans: api.orphans, deleteOrphan: api.deleteOrphan, adoptOrphan: api.adoptOrphan },
  nodes: { list: api.nodes },
  accounts: { listAll: api.accounts },
}));
vi.mock("sonner", () => ({ toast }));

import { OrphansPage } from "./OrphansPage";

// Radix Select needs browser methods that jsdom does not implement.
beforeAll(() => {
  Element.prototype.hasPointerCapture ??= () => false;
  Element.prototype.setPointerCapture ??= () => {};
  Element.prototype.releasePointerCapture ??= () => {};
  Element.prototype.scrollIntoView ??= () => {};
});

const accountId = "3f9a1c2e-0000-4000-8000-000000000001";
const unknownAccountId = "7b2d4e6f-0000-4000-8000-000000000002";
const nodeId = "aaaa1111-0000-4000-8000-000000000003";

function orphan(over: Record<string, unknown> = {}) {
  return {
    event_id: "e1", kind: "orphan_detected", severity: "warning", node_id: nodeId, tenant_id: accountId,
    resource_type: "database", resource_id: "alice_shop", message: "not in panel", received_at: new Date().toISOString(),
    ...over,
  };
}

beforeEach(() => {
  for (const fn of [...Object.values(api), ...Object.values(toast)]) fn.mockReset();
  api.orphans.mockResolvedValue({ data: { orphans: [orphan()], total: 1 } });
  api.nodes.mockResolvedValue({ data: [{ id: nodeId, name: "web1" }] });
  api.accounts.mockResolvedValue({ data: [{ id: accountId, username: "alice", main_domain: "shop.example.test" }] });
  api.deleteOrphan.mockResolvedValue({ data: null });
  api.adoptOrphan.mockResolvedValue({ data: { document_root: "/home/alice/site" } });
});

function renderPage() {
  return render(<TooltipProvider><OrphansPage /></TooltipProvider>);
}

describe("OrphansPage rows", () => {
  it("names the account and the node instead of showing part of their ids", async () => {
    api.orphans.mockResolvedValue({
      data: { orphans: [orphan(), orphan({ event_id: "e2", tenant_id: unknownAccountId, resource_id: "ghost_db" })], total: 2 },
    });
    renderPage();

    const row = (await screen.findByText("alice_shop")).closest("tr")!;
    expect(await within(row).findByText("alice")).toHaveAttribute("title", accountId);
    expect(within(row).getByText("web1")).toBeInTheDocument();
    expect(screen.queryByText("3f9a1c2e")).not.toBeInTheDocument();
    // An account the panel no longer lists keeps the short id, with the full id on hover.
    const ghost = screen.getByText("ghost_db").closest("tr")!;
    expect(within(ghost).getByText("7b2d4e6f")).toHaveAttribute("title", unknownAccountId);
  });

  it("names nodes and accounts that are on a later page", async () => {
    api.nodes
      .mockResolvedValueOnce({ data: [{ id: "other", name: "web0" }], meta: { page: 1, per_page: 1, total: 2 } })
      .mockResolvedValueOnce({ data: [{ id: nodeId, name: "web26" }], meta: { page: 2, per_page: 1, total: 2 } });
    api.accounts
      .mockResolvedValueOnce({ data: [{ id: "other", username: "first" }], meta: { page: 1, per_page: 1, total: 2 } })
      .mockResolvedValueOnce({ data: [{ id: accountId, username: "later" }], meta: { page: 2, per_page: 1, total: 2 } });
    renderPage();

    expect(await screen.findByText("web26")).toBeInTheDocument();
    expect(await screen.findByText("later")).toBeInTheDocument();
  });
});

describe("OrphansPage load states", () => {
  it("shows a failed first load as an error with a retry, not as no drift", async () => {
    api.orphans.mockRejectedValueOnce(new Error("Fleet unavailable"));
    const user = userEvent.setup();
    renderPage();

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Fleet unavailable");
    expect(screen.queryByText(/No orphaned or missing resources/)).not.toBeInTheDocument();

    await user.click(within(alert).getByRole("button", { name: "Retry" }));
    expect(await screen.findByText("alice_shop")).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("says there is no drift only after an empty load", async () => {
    api.orphans.mockResolvedValue({ data: { orphans: [], total: 0 } });
    renderPage();

    expect(await screen.findByRole("heading", { name: "No orphaned or missing resources" })).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: "Orphaned resources" })).toBeInTheDocument();
    expect(screen.queryByRole("table")).not.toBeInTheDocument();
  });
});

describe("OrphansPage delete", () => {
  it("says what is erased and keeps the dialog open until the node answers", async () => {
    let finish!: () => void;
    api.deleteOrphan.mockImplementation(() => new Promise((resolve) => { finish = () => resolve({ data: null }); }));
    const user = userEvent.setup();
    renderPage();

    await user.click(await screen.findByRole("button", { name: "Delete from node" }));
    const dialog = screen.getByRole("alertdialog");
    expect(within(dialog).getByRole("heading", { name: "Delete this database from web1?" })).toBeInTheDocument();
    expect(dialog).toHaveTextContent('"alice_shop" will be permanently deleted from the server, including its data.');
    expect(dialog).toHaveTextContent("cannot be undone");

    await user.click(within(dialog).getByRole("button", { name: "Delete from node" }));
    const pending = await within(screen.getByRole("alertdialog")).findByRole("button", { name: "Loading..." });
    expect(pending).toBeDisabled();
    expect(api.deleteOrphan).toHaveBeenCalledTimes(1);

    await act(async () => { finish(); });
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(toast.success).toHaveBeenCalledWith("Deleted from the node");
  });

  it("keeps the dialog open after a failed delete so it can be retried", async () => {
    api.deleteOrphan.mockRejectedValueOnce(new Error("Node offline"));
    const user = userEvent.setup();
    renderPage();

    await user.click(await screen.findByRole("button", { name: "Delete from node" }));
    await user.click(within(screen.getByRole("alertdialog")).getByRole("button", { name: "Delete from node" }));

    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("Node offline"));
    expect(within(screen.getByRole("alertdialog")).getByRole("button", { name: "Delete from node" })).toBeEnabled();
  });

  it("reads the list again after a delete, so the deleted row is gone", async () => {
    api.orphans.mockResolvedValueOnce({ data: { orphans: [orphan()], total: 1 } }).mockResolvedValue({ data: { orphans: [], total: 0 } });
    const user = userEvent.setup();
    renderPage();

    await user.click(await screen.findByRole("button", { name: "Delete from node" }));
    await user.click(within(screen.getByRole("alertdialog")).getByRole("button", { name: "Delete from node" }));

    expect(await screen.findByRole("heading", { name: "No orphaned or missing resources" })).toBeInTheDocument();
    expect(screen.queryByText("alice_shop")).not.toBeInTheDocument();
  });
});

describe("OrphansPage reload after an action", () => {
  it("lets the next row be deleted while the list is still reloading", async () => {
    api.orphans
      .mockResolvedValueOnce({ data: { orphans: [orphan(), orphan({ event_id: "e2", resource_id: "bob_shop" })], total: 2 } })
      .mockReturnValue(new Promise(() => {}));
    const user = userEvent.setup();
    renderPage();

    const first = (await screen.findByText("alice_shop")).closest("tr")!;
    await user.click(within(first).getByRole("button", { name: "Delete from node" }));
    await user.click(within(screen.getByRole("alertdialog")).getByRole("button", { name: "Delete from node" }));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());

    const second = screen.getByText("bob_shop").closest("tr")!;
    await user.click(within(second).getByRole("button", { name: "Delete from node" }));
    expect(within(await screen.findByRole("alertdialog")).getByRole("button", { name: "Delete from node" })).toBeEnabled();
  });

  it("lets the next row be adopted while the list is still reloading", async () => {
    api.orphans
      .mockResolvedValueOnce({ data: { orphans: [orphan(), orphan({ event_id: "e2", resource_id: "bob_shop" })], total: 2 } })
      .mockReturnValue(new Promise(() => {}));
    const user = userEvent.setup();
    renderPage();

    const first = (await screen.findByText("alice_shop")).closest("tr")!;
    await user.click(within(first).getByRole("button", { name: "Adopt into panel" }));
    await user.click(within(screen.getByRole("alertdialog")).getByRole("button", { name: "Adopt" }));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());

    const second = screen.getByText("bob_shop").closest("tr")!;
    await user.click(within(second).getByRole("button", { name: "Adopt into panel" }));
    expect(within(await screen.findByRole("alertdialog")).getByRole("button", { name: "Adopt" })).toBeEnabled();
  });
});

describe("OrphansPage adopt", () => {
  it("keeps the dialog and the typed document root after a failed adoption", async () => {
    api.orphans.mockResolvedValue({ data: { orphans: [orphan({ resource_type: "domain", resource_id: "site.example.test" })], total: 1 } });
    api.adoptOrphan.mockRejectedValueOnce(new Error("Document root is outside the home directory"));
    const user = userEvent.setup();
    renderPage();

    await user.click(await screen.findByRole("button", { name: "Adopt into panel" }));
    const dialog = screen.getByRole("alertdialog");
    await user.type(within(dialog).getByLabelText(/Website folder/), "/home/alice/site");
    await user.click(within(dialog).getByRole("button", { name: "Adopt" }));

    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("Document root is outside the home directory"));
    expect(within(screen.getByRole("alertdialog")).getByLabelText(/Website folder/)).toHaveValue("/home/alice/site");
    expect(api.adoptOrphan).toHaveBeenCalledWith(expect.objectContaining({ document_root: "/home/alice/site", domain_type: "addon" }));
  });
});

describe("OrphansPage wording", () => {
  const fiveMinutesAgo = () => new Date(Date.now() - 5 * 60 * 1000 - 1000).toISOString();

  it("says when a row was reported in words, with the exact time on hover", async () => {
    const at = fiveMinutesAgo();
    api.orphans.mockResolvedValue({ data: { orphans: [orphan({ received_at: at })], total: 1 } });
    renderPage();

    const when = await screen.findByText("5 minutes ago");
    expect(when).toHaveAttribute("title", formatDateTime(at, true));
  });

  it("says when a row was reported in Romanian", async () => {
    api.orphans.mockResolvedValue({ data: { orphans: [orphan({ received_at: fiveMinutesAgo() })], total: 1 } });
    await i18n.changeLanguage("ro");
    try {
      renderPage();

      expect(await screen.findByText("acum 5 minute")).toBeInTheDocument();
    } finally {
      await i18n.changeLanguage("en");
    }
  });

  it("is fully translated into Romanian", async () => {
    api.orphans.mockResolvedValue({
      data: { orphans: [orphan(), orphan({ event_id: "e2", kind: "resource_missing", resource_type: "domain", resource_id: "gone.example.test" })], total: 2 },
    });
    const user = userEvent.setup();
    await i18n.changeLanguage("ro");
    try {
      renderPage();

      const row = (await screen.findByText("alice_shop")).closest("tr")!;
      expect(within(row).getByText("Orfană")).toBeInTheDocument();
      expect(within(row).getByText("Bază de date")).toBeInTheDocument();
      expect(screen.getByText("Lipsă")).toBeInTheDocument();
      expect(screen.getByRole("heading", { name: "Resurse orfane" })).toBeInTheDocument();
      expect(screen.getByRole("columnheader", { name: "Când" })).toBeInTheDocument();
      expect(screen.getByRole("columnheader", { name: "Acțiuni" })).toBeInTheDocument();

      await user.click(within(row).getByRole("button", { name: "Adoptați în panou" }));
      expect(screen.getByRole("alertdialog")).toHaveTextContent("Pe nod nu se schimbă nimic.");
      await user.click(within(screen.getByRole("alertdialog")).getByRole("button", { name: i18n.t("common.cancel") }));

      await user.click(within(row).getByRole("button", { name: "Ștergeți de pe nod" }));
      const dialog = screen.getByRole("alertdialog");
      expect(within(dialog).getByRole("heading", { name: "Ștergeți resursa de tip bază de date de pe web1?" })).toBeInTheDocument();
      expect(dialog).toHaveTextContent("acțiunea nu poate fi anulată");
      expect(rawKeys(["gone.example.test"])).toEqual([]);
    } finally {
      await i18n.changeLanguage("en");
    }
  });

  it("shows the default folder as the placeholder in the panel language", async () => {
    api.orphans.mockResolvedValue({ data: { orphans: [orphan({ resource_type: "domain", resource_id: "site.example.test" })], total: 1 } });
    const user = userEvent.setup();
    await i18n.changeLanguage("ro");
    try {
      renderPage();

      await user.click(await screen.findByRole("button", { name: "Adoptați în panou" }));
      expect(within(screen.getByRole("alertdialog")).getByPlaceholderText("/home/<utilizator-cont>/site.example.test")).toBeInTheDocument();
    } finally {
      await i18n.changeLanguage("en");
    }
  });

  it("says what adopting does without naming internal steps", async () => {
    const user = userEvent.setup();
    renderPage();

    await user.click(await screen.findByRole("button", { name: "Adopt into panel" }));
    const dialog = screen.getByRole("alertdialog");
    expect(within(dialog).getByRole("heading", { name: "Adopt this resource into the panel?" })).toBeInTheDocument();
    expect(dialog).toHaveTextContent('Adds database "alice_shop" on web1 to the panel so you can manage it here. Nothing is changed on the node.');
    expect(dialog).toHaveTextContent("The panel uses the values this resource has on the node.");
    expect(dialog).not.toHaveTextContent(/CREATE|agent/);
  });

  it("does not break the list on a row with an unreadable time", async () => {
    api.orphans.mockResolvedValue({ data: { orphans: [orphan({ received_at: "" })], total: 1 } });
    renderPage();

    expect(await screen.findByText("alice_shop")).toBeInTheDocument();
  });

  it("names the domain types in words in the adopt dialog", async () => {
    api.orphans.mockResolvedValue({ data: { orphans: [orphan({ resource_type: "domain", resource_id: "site.example.test" })], total: 1 } });
    const user = userEvent.setup();
    renderPage();

    await user.click(await screen.findByRole("button", { name: "Adopt into panel" }));
    const type = within(screen.getByRole("alertdialog")).getByRole("combobox", { name: "Domain type" });
    expect(type).toHaveTextContent("Addon");
    await user.click(type);
    await user.click(await screen.findByRole("option", { name: "Subdomain" }));
    await user.click(within(screen.getByRole("alertdialog")).getByRole("button", { name: "Adopt" }));

    await waitFor(() => expect(api.adoptOrphan).toHaveBeenCalledWith(expect.objectContaining({ domain_type: "subdomain" })));
  });
});

describe("OrphansPage resource types and totals", () => {
  it("names the resource type in words in the list and in the delete question", async () => {
    api.orphans.mockResolvedValue({
      data: { orphans: [orphan({ resource_type: "email_forwarder", resource_id: "sales@example.test" }), orphan({ event_id: "e2", resource_type: "volume", resource_id: "vol1" })], total: 2 },
    });
    const user = userEvent.setup();
    renderPage();

    const row = (await screen.findByText("sales@example.test")).closest("tr")!;
    expect(within(row).getByText("Email forwarder")).toBeInTheDocument();
    expect(screen.queryByText("email_forwarder")).not.toBeInTheDocument();
    // A type this build does not know is shown as sent, with a capital.
    expect(within(screen.getByText("vol1").closest("tr")!).getByText("Volume")).toBeInTheDocument();

    await user.click(within(row).getByRole("button", { name: "Delete from node" }));
    expect(within(screen.getByRole("alertdialog")).getByRole("heading", { name: "Delete this email forwarder from web1?" })).toBeInTheDocument();
  });

  it("names the resource type in words in the adopt question", async () => {
    api.orphans.mockResolvedValue({
      data: { orphans: [orphan({ resource_type: "email_forwarder", resource_id: "sales@example.test" })], total: 1 },
    });
    const user = userEvent.setup();
    renderPage();

    await user.click(await screen.findByRole("button", { name: "Adopt into panel" }));
    expect(screen.getByRole("alertdialog")).toHaveTextContent('Adds email forwarder "sales@example.test" on web1 to the panel');
  });

  it("says so when the server sent only the newest part of a long list", async () => {
    api.orphans.mockResolvedValue({ data: { orphans: [orphan()], total: 1234 } });
    renderPage();

    await screen.findByText("alice_shop");
    expect(screen.getByText("Showing the newest 1 of 1234. Adopt or delete rows to see the rest.")).toBeInTheDocument();
  });

  it("does not mention a total when the whole list is shown", async () => {
    renderPage();

    await screen.findByText("alice_shop");
    expect(screen.queryByText(/Showing the newest/)).not.toBeInTheDocument();
  });
});

describe("OrphansPage missing values", () => {
  it("shows the shared placeholder for a row without an account or an action", async () => {
    api.orphans.mockResolvedValue({ data: { orphans: [orphan({ tenant_id: "", resource_type: "unix_user", resource_id: "ghost" })], total: 1 } });
    renderPage();

    const row = (await screen.findByText("ghost")).closest("tr")!;
    expect(within(row).getAllByText("-").length).toBeGreaterThanOrEqual(1);
    expect(row).not.toHaveTextContent("\u2014");
  });
});
