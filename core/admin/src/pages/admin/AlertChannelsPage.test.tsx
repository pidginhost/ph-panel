/**
 * AlertChannelsPage payload format. A Slack incoming webhook rejects the
 * generic JSON payload, so the form lets the operator pick Slack, and an
 * edit keeps the stored format.
 */

import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router";
import { TooltipProvider } from "@phpanel/ui/components/tooltip";
import i18n from "@phpanel/core-shared/i18n";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";

const { mockList, mockCreate, mockUpdate, mockTest, mockDelete } = vi.hoisted(() => ({
  mockList: vi.fn(),
  mockCreate: vi.fn(),
  mockUpdate: vi.fn(),
  mockTest: vi.fn(),
  mockDelete: vi.fn(),
}));

vi.mock("../../lib/api/admin", () => ({
  alertChannels: { list: mockList, create: mockCreate, update: mockUpdate, delete: mockDelete, test: mockTest },
}));
vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }));

import { toast } from "sonner";
import { AlertChannelsPage } from "./AlertChannelsPage";

// Radix Select drives its listbox with pointer capture and scrollIntoView,
// which jsdom does not implement.
beforeAll(() => {
  Element.prototype.hasPointerCapture ??= () => false;
  Element.prototype.setPointerCapture ??= () => {};
  Element.prototype.releasePointerCapture ??= () => {};
  Element.prototype.scrollIntoView ??= () => {};
});

function renderPage() {
  render(
    <MemoryRouter>
      <TooltipProvider>
        <AlertChannelsPage />
      </TooltipProvider>
    </MemoryRouter>,
  );
}

const CHANNEL = {
  id: "c1", name: "ops", kind: "webhook", url: "https://hooks.slack.com/services/T/B/X",
  secret_set: false, format: "slack", enabled: true, min_severity: "warn",
  created_at: "2026-10-01T00:00:00Z", updated_at: "2026-10-01T00:00:00Z",
};

describe("AlertChannelsPage", () => {
  beforeEach(() => {
    mockList.mockReset();
    mockCreate.mockReset();
    mockUpdate.mockReset();
    mockTest.mockReset();
    mockDelete.mockReset();
    vi.mocked(toast.error).mockReset();
    mockList.mockResolvedValue({ data: [] });
    mockCreate.mockResolvedValue({ data: null });
    mockUpdate.mockResolvedValue({ data: null });
  });

  it("creates a Slack channel", async () => {
    const user = userEvent.setup();
    renderPage();
    await waitFor(() => expect(mockList).toHaveBeenCalled());

    await user.click(screen.getByRole("button", { name: /new channel/i }));
    await user.type(screen.getByLabelText("Name"), "ops");
    await user.type(screen.getByLabelText("Webhook URL"), "https://hooks.slack.com/services/T/B/X");
    const format = screen.getAllByRole("combobox").find((el) => el.textContent === "Generic JSON");
    if (!format) throw new Error("format select not found");
    await user.click(format);
    await user.click(await screen.findByRole("option", { name: "Slack" }));
    await user.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() => expect(mockCreate).toHaveBeenCalled());
    expect(mockCreate.mock.calls[0][0].config).toMatchObject({
      url: "https://hooks.slack.com/services/T/B/X",
      format: "slack",
    });
  });

  it("keeps the stored format on edit", async () => {
    mockList.mockResolvedValue({
      data: [{
        id: "c1", name: "ops", kind: "webhook", url: "https://hooks.slack.com/services/T/B/X",
        secret_set: false, format: "slack", enabled: true, min_severity: "warn",
        created_at: "2026-10-01T00:00:00Z", updated_at: "2026-10-01T00:00:00Z",
      }],
    });
    const user = userEvent.setup();
    renderPage();

    await user.click(await screen.findByRole("button", { name: /edit/i }));
    await user.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() => expect(mockUpdate).toHaveBeenCalled());
    expect(mockUpdate.mock.calls[0][1].config).toEqual({
      url: "https://hooks.slack.com/services/T/B/X",
      format: "slack",
    });
  });

  it("shows a disabled channel as No", async () => {
    mockList.mockResolvedValue({ data: [{ ...CHANNEL, enabled: false }] });
    renderPage();

    const row = (await screen.findByText("ops")).closest("tr");
    if (!row) throw new Error("channel row not found");
    const cells = within(row).getAllByRole("cell");
    expect(cells[4]).toHaveTextContent(/^No$/);
    expect(screen.queryByText(/common\./)).not.toBeInTheDocument();
  });

  it("keeps the form open when the URL is missing", async () => {
    const user = userEvent.setup();
    renderPage();
    await waitFor(() => expect(mockList).toHaveBeenCalled());

    await user.click(screen.getByRole("button", { name: /new channel/i }));
    await user.type(screen.getByLabelText("Name"), "ops");
    await user.click(screen.getByRole("button", { name: "Save" }));

    expect(mockCreate).not.toHaveBeenCalled();
    expect(screen.getByRole("alertdialog")).toBeInTheDocument();
    expect(screen.getByLabelText("Name")).toHaveValue("ops");
  });

  it("keeps the form open when the save fails", async () => {
    mockCreate.mockRejectedValue(new Error("URL is not valid"));
    const user = userEvent.setup();
    renderPage();
    await waitFor(() => expect(mockList).toHaveBeenCalled());

    await user.click(screen.getByRole("button", { name: /new channel/i }));
    await user.type(screen.getByLabelText("Name"), "ops");
    await user.type(screen.getByLabelText("Webhook URL"), "htps://typo");
    await user.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() => expect(mockCreate).toHaveBeenCalled());
    expect(await screen.findByRole("button", { name: "Save" })).toBeEnabled();
    expect(screen.getByLabelText("Webhook URL")).toHaveValue("htps://typo");
  });

  it("closes the form after a successful save", async () => {
    const user = userEvent.setup();
    renderPage();
    await waitFor(() => expect(mockList).toHaveBeenCalled());

    await user.click(screen.getByRole("button", { name: /new channel/i }));
    await user.type(screen.getByLabelText("Name"), "ops");
    await user.type(screen.getByLabelText("Webhook URL"), "https://hooks.example.com/x");
    await user.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(mockList).toHaveBeenCalledTimes(2);
  });

  it("shows a failed load with a retry instead of the empty state", async () => {
    mockList.mockRejectedValueOnce(new Error("Internal error"));
    mockList.mockResolvedValue({ data: [CHANNEL] });
    const user = userEvent.setup();
    renderPage();

    const banner = await screen.findByRole("alert");
    expect(banner).toHaveTextContent("Internal error");
    expect(screen.queryByText("No alert channels")).not.toBeInTheDocument();

    await user.click(within(banner).getByRole("button", { name: "Retry" }));
    expect(await screen.findByText("ops")).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("disables the test button while a test alert is in flight", async () => {
    mockList.mockResolvedValue({ data: [CHANNEL] });
    let finish: (v: unknown) => void = () => {};
    mockTest.mockReturnValue(new Promise((resolve) => { finish = resolve; }));
    const user = userEvent.setup();
    renderPage();

    const button = await screen.findByRole("button", { name: "Send test alert" });
    await user.click(button);
    await waitFor(() => expect(button).toBeDisabled());
    await user.click(button);
    expect(mockTest).toHaveBeenCalledTimes(1);

    finish({ data: { status: "sent" } });
    await waitFor(() => expect(button).toBeEnabled());
  });

  it("says a test alert could not be sent, with the reason only when there is one", async () => {
    mockList.mockResolvedValue({ data: [CHANNEL] });
    mockTest.mockResolvedValueOnce({ data: { status: "failed", http_status: 500 } });
    mockTest.mockResolvedValueOnce({ data: { status: "failed" } });
    const user = userEvent.setup();
    renderPage();

    const button = await screen.findByRole("button", { name: "Send test alert" });
    await user.click(button);
    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("Could not send the test alert: 500"));
    await user.click(button);
    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("Could not send the test alert"));
  });

  it("keeps the delete confirmation open until the server answers", async () => {
    mockList.mockResolvedValue({ data: [CHANNEL] });
    let finish: (v: unknown) => void = () => {};
    mockDelete.mockReturnValue(new Promise((resolve) => { finish = resolve; }));
    const user = userEvent.setup();
    renderPage();

    await user.click(await screen.findByRole("button", { name: "Delete" }));
    const confirm = await screen.findByRole("alertdialog");
    expect(confirm).toHaveTextContent("ops");
    await user.click(within(confirm).getByRole("button", { name: "Delete" }));

    await waitFor(() => expect(mockDelete).toHaveBeenCalledWith("c1"));
    // Still open and locked, so the delete cannot be sent twice.
    expect(within(screen.getByRole("alertdialog")).getByRole("button", { name: "Loading..." })).toBeDisabled();

    finish({ data: null });
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(mockList).toHaveBeenCalledTimes(2);
  });

  it("keeps the channels on screen under the error when a refresh fails", async () => {
    mockList.mockResolvedValueOnce({ data: [CHANNEL] }).mockRejectedValueOnce(new Error("Refresh failed"));
    mockDelete.mockResolvedValue({ data: null });
    const user = userEvent.setup();
    renderPage();

    await user.click(await screen.findByRole("button", { name: "Delete" }));
    await user.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: "Delete" }));

    expect(await screen.findByRole("alert")).toHaveTextContent("Refresh failed");
    expect(screen.getByText("ops")).toBeInTheDocument();
  });

  it("keeps the delete confirmation open when the delete fails", async () => {
    mockList.mockResolvedValue({ data: [CHANNEL] });
    mockDelete.mockRejectedValue(new Error("Could not delete channel"));
    const user = userEvent.setup();
    renderPage();

    await user.click(await screen.findByRole("button", { name: "Delete" }));
    await user.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: "Delete" }));

    await waitFor(() => expect(mockDelete).toHaveBeenCalled());
    expect(await within(screen.getByRole("alertdialog")).findByRole("button", { name: "Delete" })).toBeEnabled();
    expect(screen.getByText("ops")).toBeInTheDocument();
  });

  it("names the minimum severity in plain words", async () => {
    mockList.mockResolvedValue({ data: [CHANNEL] });
    renderPage();

    const row = (await screen.findByText("ops")).closest("tr");
    if (!row) throw new Error("channel row not found");
    expect(within(row).getByText("Warning")).toBeInTheDocument();
  });

  it("offers the minimum severity in plain words", async () => {
    const user = userEvent.setup();
    renderPage();
    await waitFor(() => expect(mockList).toHaveBeenCalled());

    await user.click(screen.getByRole("button", { name: /new channel/i }));
    const severity = screen.getAllByRole("combobox").find((el) => el.textContent === "Warning: deliver every alert");
    if (!severity) throw new Error("minimum severity select not found");
    await user.click(severity);
    await user.click(await screen.findByRole("option", { name: "Error: deliver only error alerts" }));
    await user.type(screen.getByLabelText("Name"), "ops");
    await user.type(screen.getByLabelText("Webhook URL"), "https://hooks.example.com/x");
    await user.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() => expect(mockCreate).toHaveBeenCalled());
    expect(mockCreate.mock.calls[0][0].min_severity).toBe("error");
  });

  it("names the kind and the signing of a channel in plain words", async () => {
    mockList.mockResolvedValue({
      data: [CHANNEL, { ...CHANNEL, id: "c2", name: "pager", format: "", secret_set: true }],
    });
    renderPage();

    const cells = (name: string) => within(screen.getByText(name).closest("tr")!).getAllByRole("cell");
    await screen.findByText("ops");
    expect(cells("ops")[1]).toHaveTextContent(/^Slack$/);
    expect(cells("ops")[5]).toHaveTextContent(/^No$/);
    expect(cells("pager")[1]).toHaveTextContent(/^Webhook$/);
    expect(cells("pager")[5]).toHaveTextContent(/^Yes$/);
  });

  it("ties every form field to its own label and hint", async () => {
    const user = userEvent.setup();
    renderPage();
    await waitFor(() => expect(mockList).toHaveBeenCalled());
    await user.click(screen.getByRole("button", { name: /new channel/i }));

    expect(screen.getByRole("textbox", { name: "Name" })).toBeInTheDocument();
    expect(screen.getByRole("textbox", { name: "Webhook URL" })).toBeInTheDocument();
    expect(screen.getByRole("combobox", { name: "Payload format" })).toHaveAccessibleDescription(/Use Slack for a Slack incoming webhook/);
    expect(screen.getByRole("combobox", { name: "Minimum severity" })).toBeInTheDocument();
    expect(screen.getByLabelText("Secret (optional)")).toHaveAccessibleDescription(/signs each delivery/);
    expect(screen.getByRole("switch", { name: "Enabled" })).toBeChecked();
  });

  it("shows the page loader until the channels arrive", async () => {
    mockList.mockReturnValue(new Promise(() => {}));
    renderPage();

    expect(await screen.findByRole("status")).toHaveTextContent("Loading...");
    expect(screen.queryByText("No alert channels")).not.toBeInTheDocument();
  });

  it("shows the shared empty state and what a missing channel means", async () => {
    mockList.mockResolvedValue({ data: [] });
    renderPage();

    expect(await screen.findByRole("heading", { name: "No alert channels" })).toBeInTheDocument();
    expect(screen.getByText("Alerts fire but are not delivered until you add a channel.")).toBeInTheDocument();
  });

  describe("in Romanian", () => {
    afterEach(async () => {
      await i18n.changeLanguage("en");
    });

    it("translates the list and the form", async () => {
      await i18n.changeLanguage("ro");
      mockList.mockResolvedValue({ data: [CHANNEL] });
      const user = userEvent.setup();
      renderPage();

      await screen.findByText("ops");
      expect(screen.getByRole("heading", { name: "Canale de notificare" })).toBeInTheDocument();
      expect(screen.getByRole("columnheader", { name: "Severitate minimă" })).toBeInTheDocument();
      await user.click(screen.getByRole("button", { name: "Canal nou" }));
      expect(await screen.findByLabelText("URL webhook")).toBeInTheDocument();
      expect(rawKeys(["hooks.example.com"])).toEqual([]);
    });
  });

  it("has Romanian text for every English string of this page", () => {
    const ro = i18n.getResourceBundle("ro", "translation");
    const missing = Object.keys(i18n.getResourceBundle("en", "translation"))
      .filter((key) => key.startsWith("alertChannels.") && !(key in ro));
    expect(missing).toEqual([]);
  });
});
