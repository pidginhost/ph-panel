import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { toast } from "sonner";
import i18n from "@phpanel/core-shared/i18n";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";
import { formatDate, formatDateTime } from "@phpanel/core-shared/lib/format";

const api = vi.hoisted(() => ({ get: vi.fn(), pin: vi.fn() }));

vi.mock("../../lib/api/admin", () => ({ updates: { get: api.get, pin: api.pin } }));
vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }));

import { UpdatesPage } from "./UpdatesPage";

function version(v: string, severity = "regular") {
  return { version: v, released_at: "2026-11-01T10:00:00Z", sha256: "x", severity };
}

const stable = {
  pinned_version: "1.3.0",
  channel: "stable",
  listed_channel: "stable",
  last_fetched_at: "2026-11-20T10:00:00Z",
  apt_available: [version("1.3.1"), version("1.3.0")],
  rpm_available: [version("1.3.0"), version("1.2.9")],
  node_versions: [
    { node_id: "n1", node_name: "web-1", running_version: "1.3.0" },
    { node_id: "n2", node_name: "web-2", running_version: "1.2.8" },
  ],
};

const beta = {
  ...stable,
  listed_channel: "beta",
  apt_available: [version("1.4.0-beta.1")],
  rpm_available: [],
};

function rowOf(text: string) {
  return screen.getByText(text).closest("tr")!;
}

async function selectChannel(user: ReturnType<typeof userEvent.setup>, name: string) {
  await user.click(screen.getByRole("combobox", { name: "Channel" }));
  await user.click(await screen.findByRole("option", { name }));
}

beforeAll(() => {
  Element.prototype.hasPointerCapture ??= () => false;
  Element.prototype.setPointerCapture ??= () => {};
  Element.prototype.releasePointerCapture ??= () => {};
  Element.prototype.scrollIntoView ??= () => {};
});

describe("UpdatesPage", () => {
  beforeEach(() => {
    api.get.mockReset();
    api.pin.mockReset();
    api.get.mockResolvedValue({ data: stable });
    api.pin.mockResolvedValue({ data: null });
  });

  afterEach(async () => {
    await i18n.changeLanguage("en");
  });

  it("shows a failed load with the reason and a retry", async () => {
    api.get.mockRejectedValueOnce(new Error("boom"));
    const user = userEvent.setup();
    render(<UpdatesPage />);

    expect(await screen.findByRole("alert")).toHaveTextContent("boom");
    expect(screen.queryByText("common.loadFailed")).not.toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "Retry" }));
    expect(await screen.findByText("1.3.1")).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("lists the selected channel's versions and promotes on that channel", async () => {
    api.get.mockImplementation((ch?: string) => Promise.resolve({ data: ch === "beta" ? beta : stable }));
    const user = userEvent.setup();
    render(<UpdatesPage />);

    expect(await screen.findByText("Versions on the stable channel.")).toBeInTheDocument();
    await selectChannel(user, "beta");

    expect(await screen.findByText("1.4.0-beta.1")).toBeInTheDocument();
    expect(api.get).toHaveBeenLastCalledWith("beta");
    expect(screen.getByText("Versions on the beta channel.")).toBeInTheDocument();
    expect(screen.queryByText("1.3.1")).not.toBeInTheDocument();

    await user.click(within(rowOf("1.4.0-beta.1")).getByRole("button", { name: "Promote" }));
    const dialog = await screen.findByRole("alertdialog");
    expect(dialog).toHaveTextContent("on the beta channel");
    expect(dialog).not.toHaveTextContent("channel list");
    await user.click(within(dialog).getByRole("button", { name: "Promote" }));

    expect(api.pin).toHaveBeenCalledExactlyOnceWith("1.4.0-beta.1", "beta");
    // The refresh after the save keeps the operator's channel.
    expect(await screen.findByText("1.4.0-beta.1")).toBeInTheDocument();
    expect(api.get).toHaveBeenLastCalledWith("beta");
  });

  it("does not promote from the previous channel's list while the new list loads", async () => {
    let finishBeta: (v: unknown) => void = () => {};
    api.get.mockImplementation((ch?: string) =>
      ch === "beta" ? new Promise((resolve) => { finishBeta = resolve; }) : Promise.resolve({ data: stable }));
    const user = userEvent.setup();
    render(<UpdatesPage />);

    await screen.findByText("1.3.1");
    await selectChannel(user, "beta");
    // The stable list is still on screen: promoting from it would pin a stable version on beta.
    expect(within(rowOf("1.3.1")).getByRole("button", { name: "Promote" })).toBeDisabled();

    await act(async () => { finishBeta({ data: beta }); });
    expect(within(rowOf("1.4.0-beta.1")).getByRole("button", { name: "Promote" })).toBeEnabled();
    expect(i18n.exists("updates.promoteOtherChannel")).toBe(false);
  });

  it("ignores a slow answer for a channel the operator already left", async () => {
    let finishBeta: (v: unknown) => void = () => {};
    api.get.mockImplementation((ch?: string) =>
      ch === "beta" ? new Promise((resolve) => { finishBeta = resolve; }) : Promise.resolve({ data: stable }));
    const user = userEvent.setup();
    render(<UpdatesPage />);

    await screen.findByText("1.3.1");
    await selectChannel(user, "beta");
    await selectChannel(user, "stable");
    await act(async () => { finishBeta({ data: beta }); });

    expect(screen.getByText("Versions on the stable channel.")).toBeInTheDocument();
    expect(screen.queryByText("1.4.0-beta.1")).not.toBeInTheDocument();
  });

  it("clears the pin on the saved channel, not the selected one", async () => {
    const user = userEvent.setup();
    render(<UpdatesPage />);

    await screen.findByText("1.3.1");
    await selectChannel(user, "beta");
    await user.click(screen.getByRole("button", { name: "Clear pin" }));

    expect(api.pin).toHaveBeenCalledExactlyOnceWith("", "stable");
    expect(screen.getByText("The channel is saved when you promote a version.")).toBeInTheDocument();
  });

  it("says the pin was not cleared when clearing fails without a reason", async () => {
    api.pin.mockRejectedValue("boom");
    const user = userEvent.setup();
    render(<UpdatesPage />);

    await user.click(await screen.findByRole("button", { name: "Clear pin" }));

    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("Could not clear the pin"));
  });

  it("marks which package formats have each version", async () => {
    render(<UpdatesPage />);

    await screen.findByText("1.3.1");
    expect(within(rowOf("1.3.1")).getByText("apt")).toBeInTheDocument();
    expect(within(rowOf("1.3.1")).queryByText("rpm")).not.toBeInTheDocument();
    const both = screen.getAllByText("1.3.0").map((el) => el.closest("tr")!).find((tr) => within(tr).queryByText("apt"))!;
    expect(within(both).getByText("rpm")).toBeInTheDocument();
    expect(within(rowOf("1.2.9")).getByText("rpm")).toBeInTheDocument();
    expect(within(rowOf("1.2.9")).queryByText("apt")).not.toBeInTheDocument();
    expect(within(rowOf("1.3.1")).getByText("Regular")).toBeInTheDocument();
  });

  it("says the mirror was never reached instead of a year-1 date", async () => {
    api.get.mockResolvedValue({ data: { ...stable, last_fetched_at: "0001-01-01T00:00:00Z" } });
    render(<UpdatesPage />);

    expect(await screen.findByText("The package mirror has not been reached yet.")).toBeInTheDocument();
    expect(screen.queryByText(/Mirror last checked/)).not.toBeInTheDocument();
  });

  it("shows which nodes match the pin", async () => {
    render(<UpdatesPage />);

    await screen.findByText("web-1");
    expect(within(rowOf("web-1")).getByText("Up to date")).toBeInTheDocument();
    expect(within(rowOf("web-2")).getByText("Out of date")).toBeInTheDocument();
  });

  it("shows no match when nothing is pinned", async () => {
    api.get.mockResolvedValue({
      data: { ...stable, pinned_version: "", node_versions: [{ node_id: "n1", node_name: "web-1", running_version: "" }] },
    });
    render(<UpdatesPage />);

    const row = (await screen.findByText("web-1")).closest("tr")!;
    expect(within(row).queryByText("Up to date")).not.toBeInTheDocument();
    expect(within(row).queryByText("✓")).not.toBeInTheDocument();
    expect(within(row).getByText("-")).toBeInTheDocument();
  });

  it("shows dates and channel names in the panel language", async () => {
    const { unmount } = render(<UpdatesPage />);

    expect(await screen.findByText(`Mirror last checked: ${formatDateTime(stable.last_fetched_at)}`)).toBeInTheDocument();
    expect(within(rowOf("1.3.1")).getByText(formatDate("2026-11-01T10:00:00Z"))).toBeInTheDocument();
    unmount();

    await i18n.changeLanguage("ro");
    render(<UpdatesPage />);
    expect(
      await screen.findByText(`Ultima verificare a mirror-ului de pachete: ${formatDateTime(stable.last_fetched_at)}`),
    ).toBeInTheDocument();
    expect(within(rowOf("1.3.1")).getByText("1 nov. 2026")).toBeInTheDocument();
    expect(screen.getByText("Versiunile de pe canalul stabil.")).toBeInTheDocument();
    expect(screen.getByRole("combobox", { name: "Canal" })).toHaveTextContent("stabil");
    expect(screen.getByRole("heading", { name: "Actualizări agent" })).toBeInTheDocument();
    expect(within(rowOf("1.3.1")).getByRole("button", { name: "Promovați" })).toBeInTheDocument();
    expect(screen.getByRole("columnheader", { name: "Versiune rulată" })).toBeInTheDocument();
    expect(rawKeys()).toEqual([]);
  });

  it("keeps the promote dialog open when the save fails", async () => {
    api.pin.mockRejectedValueOnce(new Error("Request failed (HTTP 502)"));
    const user = userEvent.setup();
    render(<UpdatesPage />);

    await screen.findByText("1.3.1");
    await user.click(within(rowOf("1.3.1")).getByRole("button", { name: "Promote" }));
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Promote" }));

    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("Request failed (HTTP 502)"));
    expect(screen.getByRole("alertdialog")).toBe(dialog);
    await user.click(within(dialog).getByRole("button", { name: "Promote" }));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(api.pin).toHaveBeenCalledTimes(2);
  });

  it("says so when there are no active nodes", async () => {
    api.get.mockResolvedValue({ data: { ...stable, node_versions: [] } });
    render(<UpdatesPage />);

    expect(await screen.findByText("No active nodes")).toBeInTheDocument();
  });

  it("blocks a second promote while the first is saving", async () => {
    let finish: (v: unknown) => void = () => {};
    api.pin.mockReturnValue(new Promise((resolve) => { finish = resolve; }));
    const user = userEvent.setup();
    render(<UpdatesPage />);

    await screen.findByText("1.3.1");
    await user.click(within(rowOf("1.3.1")).getByRole("button", { name: "Promote" }));
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Promote" }));

    expect(await within(dialog).findByRole("button", { name: "Saving..." })).toBeDisabled();
    // The dialog stays on screen while the save runs, not just in memory.
    expect(screen.getByRole("alertdialog")).toBe(dialog);
    expect(within(rowOf("1.3.1")).getByRole("button", { name: "Promote", hidden: true })).toBeDisabled();

    finish({ data: null });
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(await screen.findByText("1.3.1")).toBeInTheDocument();
    expect(api.pin).toHaveBeenCalledOnce();
  });

  it("cannot be dismissed while the promote is saving", async () => {
    let finish: (v: unknown) => void = () => {};
    api.pin.mockReturnValue(new Promise((resolve) => { finish = resolve; }));
    const user = userEvent.setup();
    render(<UpdatesPage />);

    await screen.findByText("1.3.1");
    await user.click(within(rowOf("1.3.1")).getByRole("button", { name: "Promote" }));
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Promote" }));

    await waitFor(() => expect(within(dialog).getByRole("button", { name: "Cancel" })).toBeDisabled());
    await user.keyboard("{Escape}");
    expect(screen.getByRole("alertdialog")).toBe(dialog);

    finish({ data: null });
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
  });
});
