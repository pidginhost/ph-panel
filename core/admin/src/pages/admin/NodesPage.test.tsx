import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { TooltipProvider } from "@phpanel/ui/components/tooltip";
import i18n from "@phpanel/core-shared/i18n";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";
import { toast } from "sonner";

const api = vi.hoisted(() => ({ list: vi.fn(), retryProvision: vi.fn(), delete: vi.fn(), setPTR: vi.fn() }));

vi.mock("../../lib/api/admin", () => ({
  nodes: { list: api.list, retryProvision: api.retryProvision, delete: api.delete, setPTR: api.setPTR },
}));
vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }));

import { NodesPage } from "./NodesPage";

function renderPage() {
  return render(<MemoryRouter><TooltipProvider><NodesPage /></TooltipProvider></MemoryRouter>);
}

const web1 = { id: "a", name: "web-1", hostname: "web-1.example.test", status: "active", node_type: "hosting", account_count: 3 };

beforeAll(() => {
  Element.prototype.hasPointerCapture ??= () => false;
  Element.prototype.setPointerCapture ??= () => {};
  Element.prototype.releasePointerCapture ??= () => {};
  Element.prototype.scrollIntoView ??= () => {};
});

describe("NodesPage node type", () => {
  it("shows each node's type and filters by it", async () => {
    api.list.mockResolvedValue({
      data: [
        { id: "a", name: "web-1", hostname: "web-1.example.test", status: "active", node_type: "hosting", account_count: 3 },
        { id: "b", name: "ns-1", hostname: "ns-1.example.test", status: "active", node_type: "dns_only", account_count: 0 },
      ],
    });
    const user = userEvent.setup();
    render(<MemoryRouter><TooltipProvider><NodesPage /></TooltipProvider></MemoryRouter>);

    const table = await screen.findByRole("table");
    expect(within(table).getByRole("columnheader", { name: "Type" })).toBeInTheDocument();
    expect(within(table).getByText("Hosting")).toBeInTheDocument();
    expect(within(table).getByText("DNS only")).toBeInTheDocument();

    await user.click(screen.getByRole("combobox"));
    expect(await screen.findByRole("option", { name: "All types" })).toBeInTheDocument();
    expect(screen.getByRole("option", { name: "Hosting" })).toBeInTheDocument();
    await user.click(await screen.findByRole("option", { name: "DNS only" }));
    expect(within(table).getByText("ns-1")).toBeInTheDocument();
    expect(within(table).queryByText("web-1")).not.toBeInTheDocument();
  });
});

describe("NodesPage", () => {
  beforeEach(() => {
    api.list.mockReset();
    api.retryProvision.mockReset();
    api.delete.mockReset();
    api.setPTR.mockReset();
    vi.mocked(toast.success).mockReset();
    vi.mocked(toast.error).mockReset();
  });

  afterEach(async () => {
    vi.useRealTimers();
    await i18n.changeLanguage("en");
  });

  it("warns that deleting a provider node also deletes its cloud server", async () => {
    api.list.mockResolvedValue({
      data: [
        web1,
        { ...web1, id: "c", name: "cloud-1", provider_id: "p1", provider_vm_id: "vm-123", provision_state: "ready" },
      ],
    });
    const user = userEvent.setup();
    renderPage();

    const cloudRow = (await screen.findByText("cloud-1")).closest("tr")!;
    await user.click(within(cloudRow).getByRole("button", { name: "Delete" }));
    const dialog = await screen.findByRole("alertdialog");
    expect(dialog).toHaveTextContent("vm-123");
    expect(dialog).toHaveTextContent("This also deletes the cloud server");
    await user.click(within(dialog).getByRole("button", { name: "Cancel" }));

    const manualRow = screen.getByText("web-1").closest("tr")!;
    await user.click(within(manualRow).getByRole("button", { name: "Delete" }));
    expect(await screen.findByRole("alertdialog")).not.toHaveTextContent("cloud server");
  });

  it("reloads the list after a provisioning retry and points at the install command", async () => {
    const failed = { ...web1, provider_id: "p1", provider_vm_id: "vm-1", provision_state: "error", provision_error: "boom" };
    api.list.mockResolvedValueOnce({ data: [failed] });
    api.list.mockResolvedValue({ data: [{ ...failed, provision_state: "creating", provision_error: "" }] });
    api.retryProvision.mockResolvedValue({ data: { node_id: "a", install_url: "u", install_command: "c" } });
    const user = userEvent.setup();
    renderPage();

    expect(await screen.findByText("Error")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Retry provisioning" }));

    expect(await screen.findByText("Creating")).toBeInTheDocument();
    expect(screen.queryByText("Error")).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Retry provisioning" })).not.toBeInTheDocument();
    expect(api.retryProvision).toHaveBeenCalledExactlyOnceWith("a");
    expect(api.list).toHaveBeenCalledTimes(2);
    expect(toast.success).toHaveBeenCalledWith(
      "Provisioning restarted. Open the node, copy the new install command and run it on the server.",
    );
  });

  it("blocks a second retry while the first runs and shows why a retry failed", async () => {
    const failed = { ...web1, provider_id: "p1", provider_vm_id: "vm-1", provision_state: "error", provision_error: "boom" };
    api.list.mockResolvedValue({ data: [failed] });
    let fail: (reason: Error) => void = () => {};
    api.retryProvision.mockReturnValue(new Promise((_, reject) => { fail = reject; }));
    const user = userEvent.setup();
    renderPage();

    await user.click(await screen.findByRole("button", { name: "Retry provisioning" }));
    expect(screen.getByRole("button", { name: "Retry provisioning" })).toBeDisabled();
    await user.click(screen.getByRole("button", { name: "Retry provisioning" }));
    expect(api.retryProvision).toHaveBeenCalledOnce();

    await act(async () => { fail(new Error("provider is unreachable")); });
    expect(toast.error).toHaveBeenCalledWith("provider is unreachable");
    expect(toast.success).not.toHaveBeenCalled();
    expect(screen.getByRole("button", { name: "Retry provisioning" })).toBeEnabled();
    expect(api.list).toHaveBeenCalledOnce();
  });

  it("names the capability icons and makes them focusable", async () => {
    api.list.mockResolvedValue({
      data: [{ ...web1, name: "", dns_enabled: true, mysql_enabled: true, postgresql_enabled: true }],
    });
    renderPage();

    const dns = await screen.findByRole("img", { name: "DNS server" });
    expect(dns).toHaveAttribute("tabindex", "0");
    expect(screen.getByRole("img", { name: "MySQL / MariaDB" })).toBeInTheDocument();
    expect(screen.getByRole("img", { name: "PostgreSQL" })).toBeInTheDocument();
    expect(screen.queryByRole("img", { name: "Mail server" })).not.toBeInTheDocument();
    expect(screen.getByText("Unnamed")).toBeInTheDocument();
    expect(screen.getByText("Active")).toBeInTheDocument();
  });

  it("translates capabilities and status in Romanian", async () => {
    await i18n.changeLanguage("ro");
    api.list.mockResolvedValue({
      data: [{ ...web1, name: "", dns_enabled: true, provider_id: "p1", provision_state: "cloud_init" }],
    });
    renderPage();

    expect(await screen.findByRole("img", { name: "Server DNS" })).toBeInTheDocument();
    expect(screen.getByText("Fără nume")).toBeInTheDocument();
    expect(screen.getByText("Activ")).toBeInTheDocument();
    expect(screen.getByText("Cloud init")).toBeInTheDocument();
    expect(screen.getByRole("img", { name: "Provizionat automat" })).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "De la furnizor" })).toBeInTheDocument();
    expect(screen.getByRole("columnheader", { name: "Capabilități" })).toBeInTheDocument();
    expect(screen.getByText("Găzduire")).toBeInTheDocument();
    expect(rawKeys()).toEqual([]);
  });

  it("names statuses the same way as the rest of the panel and lets the keyboard reach the provisioning detail", async () => {
    api.list.mockResolvedValue({
      data: [
        { ...web1, status: "disabled" },
        { ...web1, id: "b", name: "web-2", status: "provisioning", provider_id: "p1", provision_state: "error", provision_error: "quota exceeded" },
      ],
    });
    renderPage();

    expect(await screen.findByText("Disabled")).toBeInTheDocument();
    expect(screen.getByText("Provisioning")).toBeInTheDocument();
    const detail = screen.getByText("Error").parentElement!;
    expect(detail).toHaveAttribute("tabindex", "0");
    expect(screen.getByRole("img", { name: "Auto-provisioned" })).toHaveAttribute("tabindex", "0");
    act(() => detail.focus());
    expect((await screen.findAllByText("quota exceeded")).length).toBeGreaterThan(0);
  });

  it("keeps the delete dialog open until the node is deleted", async () => {
    api.list.mockResolvedValue({ data: [web1] });
    let finish: (v: unknown) => void = () => {};
    api.delete.mockReturnValue(new Promise((resolve) => { finish = resolve; }));
    const user = userEvent.setup();
    renderPage();

    await user.click(await screen.findByRole("button", { name: "Delete" }));
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Delete" }));

    expect(await within(dialog).findByRole("button", { name: "Deleting..." })).toBeDisabled();
    expect(within(dialog).getByRole("button", { name: "Cancel" })).toBeDisabled();
    expect(screen.getByRole("alertdialog")).toBe(dialog);

    await act(async () => { finish({ data: null }); });
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(toast.success).toHaveBeenCalledWith("Node deleted");
    expect(api.delete).toHaveBeenCalledExactlyOnceWith("a");
  });

  it("keeps the delete dialog open when the delete fails", async () => {
    api.list.mockResolvedValue({ data: [web1] });
    api.delete.mockRejectedValueOnce(new Error("node has accounts"));
    api.delete.mockResolvedValue({ data: null });
    const user = userEvent.setup();
    renderPage();

    await user.click(await screen.findByRole("button", { name: "Delete" }));
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Delete" }));

    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("node has accounts"));
    expect(screen.getByRole("alertdialog")).toBe(dialog);
    await user.click(within(dialog).getByRole("button", { name: "Delete" }));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
  });

  it.each([
    ["node_migration_in_progress", "An account migration is using this node. Wait for it to finish or cancel it, then delete the node."],
    ["node_cpanel_migration_in_progress", "A cPanel migration is using this node. Wait for it to finish or cancel it, then delete the node."],
  ])("explains a delete refused with %s", async (code, text) => {
    api.list.mockResolvedValue({ data: [web1] });
    api.delete.mockRejectedValue(Object.assign(new Error(code), { code }));
    const user = userEvent.setup();
    renderPage();

    await user.click(await screen.findByRole("button", { name: "Delete" }));
    await user.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: "Delete" }));

    await waitFor(() => expect(toast.error).toHaveBeenCalledWith(text));
  });

  it.each([
    ["providers_not_configured", "Cloud providers are not set up on this panel. Check the panel configuration."],
    ["provider_not_found", "The cloud provider of this node no longer exists. Add it again on the Cloud providers page."],
    ["open_adapter", "Could not connect to the cloud provider. Check its credentials on the Cloud providers page."],
  ])("explains a reverse DNS change refused with %s", async (code, text) => {
    api.list.mockResolvedValue({ data: [{ ...web1, provider_id: "p1", provision_state: "ready", ip_address: "192.0.2.10" }] });
    api.setPTR.mockRejectedValue(Object.assign(new Error(code), { code }));
    const user = userEvent.setup();
    renderPage();

    await user.click(await screen.findByRole("button", { name: "Set reverse DNS to the hostname" }));

    await waitFor(() => expect(toast.error).toHaveBeenCalledWith(text));
  });

  it("explains a retry refused because auto-provisioning is not set up, in Romanian too", async () => {
    const failed = { ...web1, provider_id: "p1", provider_vm_id: "vm-1", provision_state: "error", provision_error: "boom" };
    api.list.mockResolvedValue({ data: [failed] });
    api.retryProvision.mockRejectedValue(Object.assign(new Error("provisioner_not_configured"), { code: "provisioner_not_configured" }));
    const user = userEvent.setup();
    renderPage();

    await user.click(await screen.findByRole("button", { name: "Retry provisioning" }));
    await waitFor(() =>
      expect(toast.error).toHaveBeenCalledWith("Auto-provisioning is not set up on this panel. Check the panel configuration."));

    await act(async () => { await i18n.changeLanguage("ro"); });
    await user.click(await screen.findByRole("button", { name: "Reîncercați provizionarea" }));
    await waitFor(() =>
      expect(toast.error).toHaveBeenCalledWith("Provizionarea automată nu este configurată pe acest panou. Verificați configurația panoului."));
  });

  it("says what the reverse DNS action did and when it failed", async () => {
    api.list.mockResolvedValue({ data: [{ ...web1, provider_id: "p1", provision_state: "ready", ip_address: "192.0.2.10" }] });
    api.setPTR.mockResolvedValueOnce({ data: { ip: "192.0.2.10", hostname: "web-1.example.test" } });
    api.setPTR.mockRejectedValueOnce("boom");
    const user = userEvent.setup();
    renderPage();

    await user.click(await screen.findByRole("button", { name: "Set reverse DNS to the hostname" }));
    await waitFor(() =>
      expect(toast.success).toHaveBeenCalledWith("Reverse DNS for 192.0.2.10 now points to web-1.example.test"));
    await user.click(screen.getByRole("button", { name: "Set reverse DNS to the hostname" }));
    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("Could not set reverse DNS"));
  });

  describe("while a node is provisioning", () => {
    const many = Array.from({ length: 12 }, (_, i) => ({
      ...web1, id: `n${i + 1}`, name: `node-${String(i + 1).padStart(2, "0")}`,
    }));
    const inFlight = { ...many[0], provider_id: "p1", provision_state: "creating" };

    it("stays on the current page when the status poll replaces the rows", async () => {
      vi.useFakeTimers({ shouldAdvanceTime: true });
      api.list.mockResolvedValue({ data: [inFlight, ...many.slice(1)] });
      const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime.bind(vi) });
      renderPage();

      await screen.findByText("node-01");
      await user.click(screen.getByRole("button", { name: "Next page" }));
      expect(screen.getByText("Page 2 of 2")).toBeInTheDocument();

      await act(async () => { await vi.advanceTimersByTimeAsync(5000); });
      expect(api.list).toHaveBeenCalledTimes(2);
      await act(async () => { await vi.advanceTimersByTimeAsync(50); });
      expect(screen.getByText("Page 2 of 2")).toBeInTheDocument();
      expect(screen.getByText("node-12")).toBeInTheDocument();
    });
  });
});
