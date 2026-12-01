import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { TooltipProvider } from "@phpanel/ui/components/tooltip";
import type { WebhookDelivery, WebhookEndpoint } from "@phpanel/core-shared/lib/types";

const toast = vi.hoisted(() => ({ success: vi.fn(), error: vi.fn() }));
vi.mock("sonner", () => ({ toast }));

import i18n from "@phpanel/core-shared/i18n";
import { WebhooksPanel } from "@phpanel/core-shared/components/WebhooksPanel";
import { formatDateTime } from "@phpanel/core-shared/lib/format";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";

const api = {
  events: vi.fn(),
  list: vi.fn(),
  create: vi.fn(),
  update: vi.fn(),
  delete: vi.fn(),
  deliveries: vi.fn(),
};

const eventNames = [
  "*", "account.created", "domain.created", "domain.deleted", "subdomain.created", "email.created",
  "email.deleted", "database.created", "database.deleted", "cron_job.created", "cron_job.deleted",
  "backup.completed", "backup.restored", "backup.failed",
];

const endpoint: WebhookEndpoint = {
  id: "wh-1",
  name: "Billing",
  url: "https://example.test/hook",
  secret_set: true,
  event_types: ["domain.created"],
  enabled: false,
  created_at: "2026-11-01T10:00:00Z",
  updated_at: "2026-11-01T10:00:00Z",
};

function delivery(overrides: Partial<WebhookDelivery>): WebhookDelivery {
  return {
    id: "d-1",
    endpoint_id: "wh-1",
    event_type: "domain.created",
    payload: {},
    status: "sent",
    attempts: 1,
    error: "",
    created_at: "2026-11-02T08:30:00Z",
    updated_at: "2026-11-02T08:30:00Z",
    ...overrides,
  };
}

async function renderPanel(rows: WebhookEndpoint[] = [endpoint]) {
  api.list.mockResolvedValue({ data: rows });
  const user = userEvent.setup();
  render(<TooltipProvider><WebhooksPanel title="Webhooks" api={api} /></TooltipProvider>);
  await screen.findByRole("button", { name: "backup.failed" });
  return user;
}

describe("WebhooksPanel", () => {
  beforeEach(() => {
    Object.values(api).forEach((fn) => fn.mockReset());
    toast.success.mockReset();
    toast.error.mockReset();
    api.events.mockResolvedValue({ data: eventNames });
    api.create.mockResolvedValue({ data: endpoint });
    api.update.mockResolvedValue({ data: endpoint });
    api.delete.mockResolvedValue({ data: {} });
    api.deliveries.mockResolvedValue({ data: [] });
  });

  it("shows a failed load with a retry instead of the empty state", async () => {
    api.list.mockRejectedValueOnce(new Error("boom"));
    api.list.mockResolvedValue({ data: [endpoint] });
    const user = userEvent.setup();
    render(<TooltipProvider><WebhooksPanel title="Webhooks" api={api} /></TooltipProvider>);

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("boom");
    expect(screen.queryByText("No webhooks configured")).not.toBeInTheDocument();

    await user.click(within(alert).getByRole("button", { name: "Retry" }));

    expect(await screen.findByText("Billing")).toBeInTheDocument();
  });

  it("shows the empty state only after an empty list loaded", async () => {
    let finish: (value: { data: WebhookEndpoint[] }) => void = () => {};
    api.list.mockReturnValue(new Promise((resolve) => { finish = resolve; }));
    render(<TooltipProvider><WebhooksPanel title="Webhooks" api={api} /></TooltipProvider>);

    expect(await screen.findByRole("status")).toHaveTextContent("Loading...");
    expect(screen.queryByText("No webhooks configured")).not.toBeInTheDocument();

    finish({ data: [] });

    expect(await screen.findByText("No webhooks configured")).toBeInTheDocument();
    expect(screen.queryByRole("status")).not.toBeInTheDocument();
  });

  it("offers every event and adds each clicked one to the selection", async () => {
    const user = await renderPanel([]);
    const events = screen.getByRole("group", { name: "Events" });
    expect(within(events).getAllByRole("button")).toHaveLength(eventNames.length);

    // The form starts with three events selected; clear them first.
    for (const chip of within(events).getAllByRole("button", { pressed: true })) await user.click(chip);
    await user.click(within(events).getByRole("button", { name: "domain.created" }));
    await user.click(within(events).getByRole("button", { name: "backup.failed" }));
    await user.type(screen.getByLabelText("Name"), "Ops");
    await user.type(screen.getByLabelText("URL"), "https://example.test/ops");
    await user.click(screen.getByRole("button", { name: "Create" }));

    await waitFor(() => expect(api.create).toHaveBeenCalledTimes(1));
    expect(api.create).toHaveBeenCalledWith({
      name: "Ops",
      url: "https://example.test/ops",
      secret: undefined,
      event_types: ["domain.created", "backup.failed"],
      enabled: true,
    });
  });

  it("lets All events replace the selection and a single event replace All events", async () => {
    const user = await renderPanel([]);
    const events = screen.getByRole("group", { name: "Events" });

    await user.click(within(events).getByRole("button", { name: "All events" }));
    expect(within(events).getAllByRole("button", { pressed: true })).toHaveLength(1);

    await user.click(within(events).getByRole("button", { name: "backup.failed" }));
    expect(within(events).getByRole("button", { name: "All events" })).toHaveAttribute("aria-pressed", "false");
    expect(within(events).getByRole("button", { name: "backup.failed" })).toHaveAttribute("aria-pressed", "true");
  });

  // The save would be refused with the stale event still in the list and no chip to remove it.
  it("lets the user drop a stored event the panel no longer offers", async () => {
    const user = await renderPanel([{ ...endpoint, event_types: ["domain.created", "legacy.removed"] }]);
    await user.click(screen.getByRole("button", { name: "Edit Billing" }));
    const events = screen.getByRole("group", { name: "Events" });

    const stale = within(events).getByRole("button", { name: "legacy.removed" });
    expect(stale).toHaveAttribute("aria-pressed", "true");
    await user.click(stale);
    await user.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() => expect(api.update).toHaveBeenCalledWith("wh-1", expect.objectContaining({
      event_types: ["domain.created"],
    })));
  });

  it("keeps Create disabled until an event is selected and explains the secret", async () => {
    const user = await renderPanel([]);
    const events = screen.getByRole("group", { name: "Events" });
    await user.type(screen.getByLabelText("Name"), "Ops");
    await user.type(screen.getByLabelText("URL"), "https://example.test/ops");
    expect(screen.getByRole("button", { name: "Create" })).toBeEnabled();

    for (const chip of within(events).getAllByRole("button", { pressed: true })) await user.click(chip);

    expect(screen.getByRole("button", { name: "Create" })).toBeDisabled();
    expect(screen.getByLabelText("Secret")).toHaveAccessibleDescription(/X-PHPanel-Signature/);
  });

  it("enables a paused endpoint from its switch and reloads the list", async () => {
    const user = await renderPanel();

    await user.click(await screen.findByRole("switch", { name: "Billing enabled" }));

    await waitFor(() => expect(api.update).toHaveBeenCalledWith("wh-1", {
      name: "Billing",
      url: "https://example.test/hook",
      event_types: ["domain.created"],
      enabled: true,
    }));
    await waitFor(() => expect(api.list).toHaveBeenCalledTimes(2));
    expect(toast.success).toHaveBeenCalledWith("Webhook Billing enabled");
  });

  it("edits an endpoint in the form without resending the secret", async () => {
    const user = await renderPanel();

    await user.click(await screen.findByRole("button", { name: "Edit Billing" }));
    const urlInput = screen.getByLabelText("URL");
    expect(urlInput).toHaveValue("https://example.test/hook");
    await user.clear(urlInput);
    await user.type(urlInput, "https://example.test/fixed");
    await user.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() => expect(api.update).toHaveBeenCalledWith("wh-1", {
      name: "Billing",
      url: "https://example.test/fixed",
      secret: undefined,
      event_types: ["domain.created"],
      enabled: false,
    }));
    expect(api.create).not.toHaveBeenCalled();
    expect(await screen.findByRole("button", { name: "Create" })).toBeInTheDocument();
    await waitFor(() => expect(api.list).toHaveBeenCalledTimes(2));
    expect(toast.success).toHaveBeenCalledWith("Webhook saved");
  });

  it("keeps the form filled in and says why when saving fails", async () => {
    api.create.mockRejectedValue(new Error("The webhook URL must point to a public address"));
    const user = await renderPanel([]);

    await user.type(screen.getByLabelText("Name"), "Ops");
    await user.type(screen.getByLabelText("URL"), "https://10.0.0.1/hook");
    await user.click(screen.getByRole("button", { name: "Create" }));

    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("The webhook URL must point to a public address"));
    expect(screen.getByLabelText("Name")).toHaveValue("Ops");
    expect(screen.getByLabelText("URL")).toHaveValue("https://10.0.0.1/hook");
    expect(screen.getByRole("button", { name: "Create" })).toBeEnabled();
    expect(api.list).toHaveBeenCalledTimes(1);
  });

  it("asks in a dialog that names the endpoint before deleting it", async () => {
    const confirmSpy = vi.spyOn(window, "confirm").mockReturnValue(true);
    const user = await renderPanel();

    await user.click(await screen.findByRole("button", { name: "Delete Billing" }));

    const dialog = await screen.findByRole("alertdialog");
    expect(confirmSpy).not.toHaveBeenCalled();
    expect(dialog).toHaveTextContent("Billing");
    expect(dialog).toHaveTextContent("https://example.test/hook");
    expect(api.delete).not.toHaveBeenCalled();

    let finish: (value: { data: unknown }) => void = () => {};
    api.delete.mockReturnValue(new Promise((resolve) => { finish = resolve; }));
    api.list.mockResolvedValue({ data: [] });
    await user.click(within(dialog).getByRole("button", { name: "Delete webhook" }));

    // The button says what is happening and cannot be pressed twice.
    const pending = await within(dialog).findByRole("button", { name: "Deleting..." });
    expect(pending).toBeDisabled();
    expect(api.delete).toHaveBeenCalledWith("wh-1");

    finish({ data: {} });

    await waitFor(() => expect(toast.success).toHaveBeenCalledWith("Webhook Billing deleted"));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(await screen.findByText("No webhooks configured")).toBeInTheDocument();
    expect(api.delete).toHaveBeenCalledTimes(1);
    confirmSpy.mockRestore();
  });

  it("keeps the webhooks on screen under the error when a refresh fails", async () => {
    const user = await renderPanel();
    api.list.mockRejectedValueOnce(new Error("Refresh failed"));

    await user.click(await screen.findByRole("button", { name: "Delete Billing" }));
    await user.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: "Delete webhook" }));

    expect(await screen.findByRole("alert")).toHaveTextContent("Refresh failed");
    expect(screen.getByRole("button", { name: "Delete Billing" })).toBeInTheDocument();
  });

  it("keeps the delivery log on screen under the error when a refresh fails", async () => {
    api.deliveries.mockResolvedValueOnce({ data: [delivery({ id: "d-1", status: "dead", error: "connection refused" })] });
    api.deliveries.mockRejectedValueOnce(new Error("log down"));
    const user = await renderPanel();

    await user.click(await screen.findByRole("button", { name: "View deliveries for Billing" }));
    await screen.findByText("connection refused");
    await user.click(screen.getByRole("button", { name: "Refresh" }));

    expect(await screen.findByRole("alert")).toHaveTextContent("log down");
    expect(screen.getByText("connection refused")).toBeInTheDocument();
  });

  it("keeps the delete dialog open and says why when deleting fails", async () => {
    api.delete.mockRejectedValue(new Error("Could not delete the webhook"));
    const user = await renderPanel();

    await user.click(await screen.findByRole("button", { name: "Delete Billing" }));
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Delete webhook" }));

    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("Could not delete the webhook"));
    expect(screen.getByRole("alertdialog")).toBeInTheDocument();
    expect(within(dialog).getByRole("button", { name: "Delete webhook" })).toBeEnabled();
    expect(toast.success).not.toHaveBeenCalled();
  });

  it("shows the delivery log with times, the endpoint name and a neutral pending state", async () => {
    api.deliveries.mockResolvedValue({
      data: [
        delivery({ id: "d-1", status: "pending" }),
        delivery({ id: "d-2", status: "dead", attempts: 3, error: "connection refused" }),
      ],
    });
    const user = await renderPanel();

    await user.click(await screen.findByRole("button", { name: "View deliveries for Billing" }));

    expect(await screen.findByText("Recent deliveries for Billing")).toBeInTheDocument();
    const pending = await screen.findByText("Pending");
    // Waiting looks the same here as on every other page.
    expect(pending).toHaveAttribute("data-variant", "outline");
    expect(screen.getByText("Gave up")).toHaveAttribute("data-variant", "destructive");
    expect(screen.getAllByText(formatDateTime("2026-11-02T08:30:00Z"))).toHaveLength(2);
  });

  it("shows a failed delivery log load with a retry", async () => {
    api.deliveries.mockRejectedValueOnce(new Error("log down"));
    const user = await renderPanel();

    await user.click(await screen.findByRole("button", { name: "View deliveries for Billing" }));

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("log down");
    expect(screen.queryByText("No deliveries yet")).not.toBeInTheDocument();

    await user.click(within(alert).getByRole("button", { name: "Retry" }));

    expect(await screen.findByText("No deliveries yet")).toBeInTheDocument();
  });

  it("shows the whole screen in Romanian", async () => {
    await i18n.changeLanguage("ro");
    try {
      const user = await renderPanel();

      expect(screen.getByText("Endpoint nou")).toBeInTheDocument();
      expect(screen.getByLabelText("Nume")).toBeInTheDocument();
      expect(screen.getByLabelText("Secret")).toHaveAccessibleDescription(/^Secretul este opțional\. .* ca serverul dumneavoastră să poată verifica/);
      expect(screen.getByText("Alegeți evenimentele trimise către acest endpoint. Selectați cel puțin unul.")).toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Toate evenimentele" })).toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Creați" })).toBeDisabled();
      expect(screen.getByRole("columnheader", { name: "Acțiuni" })).toBeInTheDocument();
      expect(screen.getByRole("switch", { name: "Billing activat" })).toBeInTheDocument();

      await user.click(screen.getByRole("button", { name: "Vedeți livrările pentru Billing" }));
      expect(await screen.findByText("Livrări recente pentru Billing")).toBeInTheDocument();
      expect(await screen.findByText("Nicio livrare încă")).toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Reîncărcați" })).toBeInTheDocument();

      await user.click(screen.getByRole("button", { name: "Editați Billing" }));
      expect(screen.getByText("Lăsați câmpul gol pentru a păstra secretul actual.", { exact: false })).toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Salvați" })).toBeInTheDocument();

      await user.click(screen.getByRole("button", { name: "Ștergeți Billing" }));
      const dialog = await screen.findByRole("alertdialog", { name: "Ștergeți webhook-ul Billing?" });
      expect(within(dialog).getByRole("button", { name: "Anulați" })).toBeInTheDocument();
      expect(within(dialog).getByRole("button", { name: "Ștergeți webhook-ul" })).toBeInTheDocument();

      expect(rawKeys(eventNames)).toEqual([]);
    } finally {
      await i18n.changeLanguage("en");
    }
  });
});
