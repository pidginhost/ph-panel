import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { TooltipProvider } from "@phpanel/ui/components/tooltip";
import i18n from "@phpanel/core-shared/i18n";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";

const api = vi.hoisted(() => ({
  nameservers: vi.fn(),
  saveNameservers: vi.fn(),
  nameserverApply: vi.fn(),
  startNameserverApply: vi.fn(),
  cancelNameserverApply: vi.fn(),
  nameserverStage: vi.fn(),
  cancelNameserverStage: vi.fn(),
  listNodes: vi.fn(),
}));

vi.mock("../lib/api/admin", () => ({
  dns: {
    nameservers: api.nameservers,
    saveNameservers: api.saveNameservers,
    nameserverApply: api.nameserverApply,
    startNameserverApply: api.startNameserverApply,
    cancelNameserverApply: api.cancelNameserverApply,
    nameserverStage: api.nameserverStage,
    cancelNameserverStage: api.cancelNameserverStage,
  },
  nodes: { list: api.listNodes },
}));
vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }));

import { FleetNameserversCard } from "./FleetNameserversCard";

function renderCard() {
  return render(<TooltipProvider><FleetNameserversCard /></TooltipProvider>);
}

beforeAll(() => {
  Element.prototype.hasPointerCapture ??= () => false;
  Element.prototype.setPointerCapture ??= () => {};
  Element.prototype.releasePointerCapture ??= () => {};
  Element.prototype.scrollIntoView ??= () => {};
});

const nodes = [
  { id: "n-a", name: "ns-a", status: "active", dns_enabled: true },
  { id: "n-b", name: "web-b", status: "active", dns_enabled: false },
  { id: "n-c", name: "ns-c", status: "disabled", dns_enabled: true },
  { id: "n-d", name: "ns-d", status: "active", dns_enabled: true },
];

const saved = {
  revision: 3,
  entries: [
    { name: "ns1.example.test", node_id: "n-a", node_name: "ns-a", warnings: ["does not resolve to node address"] },
  ],
};

function job(over: Record<string, unknown>) {
  return {
    id: "j1", settings_revision: 3, nameservers: ["ns1.example.test"], phase: "apply",
    changed: 0, unchanged: 0, failed: 0, verified: 0, pending: 0, not_served: 0, last_error: "",
    created_at: "2026-11-14T10:00:00Z", updated_at: "2026-11-14T10:00:00Z", ...over,
  };
}

function stage(over: Record<string, unknown>) {
  return {
    id: "s1", base_revision: 3,
    entries: [
      { name: "ns1.example.test", node_id: "n-a" },
      { name: "ns2.example.test", node_id: "n-d" },
    ],
    candidates: ["n-d"], phase: "staging", blocked_reason: "", zones_total: 3, zones_ready: 2,
    activated_revision: null, converged_at: null, created_at: "2026-11-15T10:00:00Z",
    updated_at: "2026-11-15T10:00:00Z", checked_at: null, activated_at: null,
    cancel_requested_at: null, canceled_at: null, ...over,
  };
}

function value(label: string) {
  return screen.getByText(label).nextElementSibling;
}

describe("FleetNameserversCard", () => {
  beforeEach(() => {
    for (const fn of Object.values(api)) fn.mockReset();
    api.listNodes.mockResolvedValue({ data: nodes });
    api.nameservers.mockResolvedValue({ data: saved });
    api.nameserverApply.mockResolvedValue({ data: { job: null, pending_zones: [], pending_zones_total: 0 } });
    api.nameserverStage.mockResolvedValue({ data: { stage: null } });
  });

  afterEach(async () => {
    vi.useRealTimers();
    await i18n.changeLanguage("en");
  });

  it("edits up to four rows, picks only active DNS nodes, saves with the revision and offers apply", async () => {
    const user = userEvent.setup();
    renderCard();

    expect(await screen.findByDisplayValue("ns1.example.test")).toBeInTheDocument();
    expect(screen.getByText("does not resolve to node address")).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "Add nameserver" }));
    await user.type(screen.getByLabelText("Nameserver 2 name"), "ns2.example.test");
    await user.click(screen.getByRole("combobox", { name: "Nameserver 2 node" }));
    const options = (await screen.findAllByRole("option")).map((o) => o.textContent);
    expect(options).toEqual(["ns-a", "ns-d"]);
    await user.click(screen.getByRole("option", { name: "ns-d" }));

    await user.click(screen.getByRole("button", { name: "Add nameserver" }));
    await user.click(screen.getByRole("button", { name: "Add nameserver" }));
    expect(screen.getByRole("button", { name: "Add nameserver" })).toBeDisabled();
    await user.click(screen.getByRole("button", { name: "Remove nameserver 4" }));
    await user.click(screen.getByRole("button", { name: "Remove nameserver 3" }));

    api.saveNameservers.mockResolvedValue({ data: { revision: 4, entries: [] } });
    api.nameservers.mockResolvedValue({
      data: {
        revision: 4,
        entries: [
          { name: "ns1.example.test", node_id: "n-a", node_name: "ns-a", warnings: [] },
          { name: "ns2.example.test", node_id: "n-d", node_name: "ns-d", warnings: ["node is not active"] },
        ],
      },
    });
    expect(screen.queryByRole("button", { name: "Apply to all zones" })).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Save nameservers" }));

    await waitFor(() => expect(api.saveNameservers).toHaveBeenCalledWith({
      revision: 3,
      entries: [
        { name: "ns1.example.test", node_id: "n-a" },
        { name: "ns2.example.test", node_id: "n-d" },
      ],
    }));
    expect(await screen.findByText("node is not active")).toBeInTheDocument();
    expect(api.nameservers).toHaveBeenCalledTimes(2);
    expect(screen.getByText(/Existing zones keep their old NS records/)).toBeInTheDocument();

    api.startNameserverApply.mockResolvedValue({
      data: { job: job({ settings_revision: 4 }), pending_zones: [], pending_zones_total: 0 },
    });
    await user.click(screen.getByRole("button", { name: "Apply to all zones" }));
    await waitFor(() => expect(api.startNameserverApply).toHaveBeenCalled());
    expect(await screen.findByText("Rewriting zones")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Apply to all zones" })).not.toBeInTheDocument();
  });

  it("warns that zones are not created while no list is saved", async () => {
    api.nameservers.mockResolvedValue({ data: { revision: 0, entries: [] } });
    renderCard();

    expect(await screen.findByText(/DNS zones are not being created until nameservers are set/)).toBeInTheDocument();
  });

  it("shows no unset warning when a list is saved", async () => {
    renderCard();

    expect(await screen.findByDisplayValue("ns1.example.test")).toBeInTheDocument();
    expect(screen.queryByText(/DNS zones are not being created/)).not.toBeInTheDocument();
  });

  it("disables apply while rows have unsaved edits or a conflict is shown", async () => {
    const user = userEvent.setup();
    renderCard();

    const apply = await screen.findByRole("button", { name: "Apply to all zones" });
    expect(apply).toBeEnabled();
    await user.type(screen.getByLabelText("Nameserver 1 name"), "x");
    expect(apply).toBeDisabled();
    await user.type(screen.getByLabelText("Nameserver 1 name"), "{Backspace}");
    expect(apply).toBeEnabled();

    await user.click(screen.getByRole("button", { name: "Add nameserver" }));
    expect(apply).toBeDisabled();
    await user.click(screen.getByRole("button", { name: "Remove nameserver 2" }));
    expect(apply).toBeEnabled();

    api.saveNameservers.mockRejectedValue(Object.assign(new Error("conflict"), { code: "nameservers_revision_conflict" }));
    await user.click(screen.getByRole("button", { name: "Save nameservers" }));
    expect(await screen.findByText(/Someone else changed the nameservers/)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Apply to all zones" })).toBeDisabled();
  });

  it("explains a failed node list, keeps the saved entries and blocks saving", async () => {
    const user = userEvent.setup();
    api.listNodes.mockRejectedValueOnce(new Error("Request failed (HTTP 502)"));
    renderCard();

    const alert = await screen.findByText(/Could not load the nodes: Request failed \(HTTP 502\)/);
    expect(await screen.findByDisplayValue("ns1.example.test")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Save nameservers" })).toBeDisabled();

    await user.click(within(alert.closest<HTMLElement>('[role="alert"]')!).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(screen.getByRole("button", { name: "Save nameservers" })).toBeEnabled());
    expect(screen.queryByText(/Could not load the nodes/)).not.toBeInTheDocument();
    expect(api.listNodes).toHaveBeenCalledTimes(2);
  });

  it("asks for a reload on a revision conflict", async () => {
    const user = userEvent.setup();
    renderCard();

    const name = await screen.findByLabelText("Nameserver 1 name");
    await user.clear(name);
    await user.type(name, "ns9.example.test");
    api.saveNameservers.mockRejectedValue(
      Object.assign(new Error("Revision conflict"), { code: "nameservers_revision_conflict", status: 409 }),
    );
    await user.click(screen.getByRole("button", { name: "Save nameservers" }));

    expect(await screen.findByText(/Someone else changed the nameservers/)).toBeInTheDocument();
    api.nameservers.mockResolvedValue({
      data: { revision: 5, entries: [{ name: "ns7.example.test", node_id: "n-a", node_name: "ns-a", warnings: [] }] },
    });
    await user.click(screen.getByRole("button", { name: "Reload" }));

    expect(await screen.findByDisplayValue("ns7.example.test")).toBeInTheDocument();
    expect(screen.queryByText(/Someone else changed the nameservers/)).not.toBeInTheDocument();
    api.saveNameservers.mockResolvedValue({ data: { revision: 6, entries: [] } });
    await user.click(screen.getByRole("button", { name: "Save nameservers" }));
    await waitFor(() => expect(api.saveNameservers).toHaveBeenLastCalledWith({
      revision: 5, entries: [{ name: "ns7.example.test", node_id: "n-a" }],
    }));
  });

  it("labels job progress and shows done only when the job is done", async () => {
    const user = userEvent.setup();
    api.nameserverApply.mockResolvedValue({
      data: {
        job: job({ phase: "verify", changed: 5, unchanged: 2, failed: 1, verified: 6, pending: 2, not_served: 3, last_error: "node ns-a unreachable" }),
        pending_zones: [{ domain: "slow.example.test", served: "ns1.old.test" }],
        pending_zones_total: 2,
      },
    });
    const { unmount } = renderCard();

    expect(await screen.findByText("Verifying")).toHaveAttribute("data-variant", "secondary");
    expect(value("Changed")).toHaveTextContent("5");
    expect(value("Unchanged")).toHaveTextContent("2");
    expect(value("Failed")).toHaveTextContent("1");
    expect(value("Verified")).toHaveTextContent("6");
    expect(value("Zones not yet verified")).toHaveTextContent("2");
    expect(value("Zones serving old names")).toHaveTextContent("2");
    expect(value("Zones on nodes without DNS")).toHaveTextContent("3");
    const list = screen.getByRole("list", { name: "Zones serving old names" });
    expect(within(list).getByText("slow.example.test")).toBeInTheDocument();
    expect(within(list).getByText(/ns1\.old\.test/)).toBeInTheDocument();
    expect(screen.getByText("Showing the first 1 of 2.")).toBeInTheDocument();
    expect(screen.getByText(/node ns-a unreachable/)).toBeInTheDocument();
    expect(screen.getByText(/stays pending until you cancel this job and start a new one/)).toBeInTheDocument();
    expect(screen.queryByText("Done")).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Apply to all zones" })).not.toBeInTheDocument();

    api.cancelNameserverApply.mockResolvedValue({ data: { job: job({ phase: "canceled" }), pending_zones: [], pending_zones_total: 0 } });
    api.nameserverApply.mockResolvedValue({ data: { job: job({ phase: "canceled", pending: 2 }), pending_zones: [], pending_zones_total: 2 } });
    await user.click(screen.getByRole("button", { name: "Cancel apply" }));
    await waitFor(() => expect(api.cancelNameserverApply).toHaveBeenCalled());
    expect(await screen.findByText("Canceled")).toHaveAttribute("data-variant", "outline");
    expect(screen.getByRole("button", { name: "Apply to all zones" })).toBeInTheDocument();
    unmount();

    api.nameserverApply.mockResolvedValue({
      data: { job: job({ phase: "done", changed: 7, verified: 9 }), pending_zones: [], pending_zones_total: 0 },
    });
    await act(async () => { renderCard(); });
    expect(await screen.findByText("Done")).toHaveAttribute("data-variant", "default");
  });

  it("shows a loader until the saved list arrives", async () => {
    let finish: (v: unknown) => void = () => {};
    api.nameservers.mockReturnValue(new Promise((resolve) => { finish = resolve; }));
    renderCard();

    expect(await screen.findByRole("status")).toBeInTheDocument();
    await act(async () => { finish({ data: saved }); });
    expect(await screen.findByDisplayValue("ns1.example.test")).toBeInTheDocument();
    expect(screen.queryByRole("status")).not.toBeInTheDocument();
  });

  it("shows the load error without a loader", async () => {
    api.nameservers.mockRejectedValue(new Error("Request failed (HTTP 502)"));
    renderCard();

    expect(await screen.findByRole("alert")).toHaveTextContent("Request failed (HTTP 502)");
    expect(screen.queryByRole("status")).not.toBeInTheDocument();
  });

  it("explains the remove button on hover", async () => {
    const user = userEvent.setup();
    api.nameservers.mockResolvedValue({ data: { revision: 3, entries: [...saved.entries, { name: "ns2.example.test", node_id: "n-d", node_name: "ns-d", warnings: [] }] } });
    renderCard();

    await user.hover(await screen.findByRole("button", { name: "Remove nameserver 2" }));
    expect(await screen.findByRole("tooltip")).toHaveTextContent("Remove nameserver 2");
  });

  it("stages an added nameserver and shows its copy progress and blocked reason", async () => {
    const user = userEvent.setup();
    renderCard();

    await screen.findByDisplayValue("ns1.example.test");
    await user.click(screen.getByRole("button", { name: "Add nameserver" }));
    await user.type(screen.getByLabelText("Nameserver 2 name"), "ns2.example.test");
    await user.click(screen.getByRole("combobox", { name: "Nameserver 2 node" }));
    await user.click(await screen.findByRole("option", { name: "ns-d" }));

    const staged = stage({ blocked_reason: "ns-d: first transfer of shop.example.test pending" });
    api.saveNameservers.mockResolvedValue({ data: { revision: 3, entries: saved.entries, stage: staged } });
    api.nameserverStage.mockResolvedValue({ data: { stage: staged } });
    await user.click(screen.getByRole("button", { name: "Save nameservers" }));

    expect(await screen.findByText("Staging ns2.example.test: 2 of 3 zones copied")).toBeInTheDocument();
    expect(screen.getByText(/ns-d: first transfer of shop\.example\.test pending/)).toBeInTheDocument();
    expect(screen.queryByText(/Existing zones keep their old NS records/)).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Cancel staging" })).toBeInTheDocument();
  });

  it("shows a canceled stage as pending cleanup until the nodes confirm, then canceled", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    api.nameserverStage.mockResolvedValue({ data: { stage: stage({}) } });
    renderCard();

    expect(await screen.findByText("Staging ns2.example.test: 2 of 3 zones copied")).toBeInTheDocument();
    const canceling = stage({ phase: "canceling", cancel_requested_at: "2026-11-15T10:05:00Z" });
    api.cancelNameserverStage.mockResolvedValue({ data: { stage: canceling } });
    api.nameserverStage.mockResolvedValue({ data: { stage: canceling } });
    await user.click(screen.getByRole("button", { name: "Cancel staging" }));

    await waitFor(() => expect(api.cancelNameserverStage).toHaveBeenCalled());
    expect(await screen.findByText("Canceling ns2.example.test: waiting for the nodes to remove it")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Cancel staging" })).not.toBeInTheDocument();

    api.nameserverStage.mockResolvedValue({
      data: { stage: stage({ phase: "canceled", cancel_requested_at: "2026-11-15T10:05:00Z", canceled_at: "2026-11-15T10:06:00Z" }) },
    });
    await act(async () => { await vi.advanceTimersByTimeAsync(5000); });
    expect(await screen.findByText("Staging of ns2.example.test canceled")).toBeInTheDocument();
    expect(screen.queryByText(/waiting for the nodes to remove it/)).not.toBeInTheDocument();
  });

  it("shows the server's reason when a removal is refused", async () => {
    const user = userEvent.setup();
    api.nameservers.mockResolvedValue({
      data: {
        revision: 3,
        entries: [
          ...saved.entries,
          { name: "ns2.example.test", node_id: "n-d", node_name: "ns-d", warnings: [] },
        ],
      },
    });
    renderCard();

    await screen.findByDisplayValue("ns2.example.test");
    await user.click(screen.getByRole("button", { name: "Remove nameserver 2" }));
    api.saveNameservers.mockRejectedValue(Object.assign(
      new Error("Nameserver not removed: removing a nameserver requires the later publisher retirement feature"),
      { code: "publisher_retirement_unavailable", status: 409 },
    ));
    await user.click(screen.getByRole("button", { name: "Save nameservers" }));

    expect(await screen.findByRole("alert")).toHaveTextContent(
      "Nameserver not removed: removing a nameserver requires the later publisher retirement feature",
    );
  });

  it("reloads the published list when a stage activates, so the next save uses the new revision", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    api.nameserverStage.mockResolvedValue({ data: { stage: stage({}) } });
    renderCard();

    expect(await screen.findByText("Staging ns2.example.test: 2 of 3 zones copied")).toBeInTheDocument();
    expect(screen.queryByDisplayValue("ns2.example.test")).not.toBeInTheDocument();

    api.nameservers.mockResolvedValue({
      data: {
        revision: 4,
        entries: [...saved.entries, { name: "ns2.example.test", node_id: "n-d", node_name: "ns-d", warnings: [] }],
      },
    });
    api.nameserverStage.mockResolvedValue({
      data: { stage: stage({ phase: "activated", activated_revision: 4, activated_at: "2026-11-15T10:10:00Z",
        zones_ready: 3, blocked_reason: "waiting for nodes to apply the new nameserver set" }) },
    });
    await act(async () => { await vi.advanceTimersByTimeAsync(5000); });

    expect(await screen.findByText("ns2.example.test published, waiting for every node to apply the new list")).toBeInTheDocument();
    expect(await screen.findByDisplayValue("ns2.example.test")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Cancel staging" })).not.toBeInTheDocument();

    api.saveNameservers.mockResolvedValue({ data: { revision: 5, entries: [] } });
    await user.clear(screen.getByLabelText("Nameserver 1 name"));
    await user.type(screen.getByLabelText("Nameserver 1 name"), "ns1.example.test");
    await user.click(screen.getByRole("button", { name: "Save nameservers" }));
    await waitFor(() => expect(api.saveNameservers).toHaveBeenCalledWith(expect.objectContaining({ revision: 4 })));
  });

  it.each([false, true])("preserves edits when activation reloads the list (edit during request: %s)", async (duringRequest) => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    api.nameserverStage.mockResolvedValue({ data: { stage: stage({}) } });
    renderCard();
    await screen.findByDisplayValue("ns1.example.test");

    let finish!: (value: unknown) => void;
    api.nameservers.mockImplementationOnce(() => new Promise((resolve) => { finish = resolve; }));
    if (!duringRequest) await user.type(screen.getByLabelText("Nameserver 1 name"), ".edited");
    api.nameserverStage.mockResolvedValue({ data: { stage: stage({ phase: "activated", activated_revision: 4 }) } });
    await act(async () => { await vi.advanceTimersByTimeAsync(5000); });
    if (duringRequest) {
      expect(api.nameservers).toHaveBeenCalledTimes(2);
      await user.type(screen.getByLabelText("Nameserver 1 name"), ".edited");
    }
    if (finish) await act(async () => { finish({ data: { revision: 4, entries: saved.entries } }); });

    expect(screen.getByLabelText("Nameserver 1 name")).toHaveValue("ns1.example.test.edited");
    expect(screen.getByText(/Someone else changed the nameservers/)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Save nameservers" })).toBeDisabled();
    expect(screen.getByRole("button", { name: "Apply to all zones" })).toBeDisabled();
  });

  it("keeps a cancellation refusal visible after refreshing and polling the stage", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    api.nameserverStage.mockResolvedValue({ data: { stage: stage({}) } });
    renderCard();
    await screen.findByRole("button", { name: "Cancel staging" });
    api.cancelNameserverStage.mockRejectedValue(new Error("Staging not canceled: the nameserver is already published"));
    api.nameserverStage.mockResolvedValue({ data: { stage: stage({ phase: "activated", activated_revision: 3 }) } });
    await user.click(screen.getByRole("button", { name: "Cancel staging" }));
    await waitFor(() => expect(api.nameserverStage).toHaveBeenCalledTimes(2));
    expect(screen.getByRole("alert")).toHaveTextContent("Staging not canceled: the nameserver is already published");
    await act(async () => { await vi.advanceTimersByTimeAsync(5000); });
    expect(screen.getByRole("alert")).toHaveTextContent("Staging not canceled: the nameserver is already published");
  });

  it("clears a failed status poll once the next poll succeeds", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    api.nameserverApply.mockResolvedValue({ data: { job: job({}), pending_zones: [], pending_zones_total: 0 } });
    renderCard();
    expect(await screen.findByText("Rewriting zones")).toBeInTheDocument();

    api.nameserverApply.mockRejectedValueOnce(new Error("Request failed (HTTP 502)"));
    await act(async () => { await vi.advanceTimersByTimeAsync(5000); });
    expect(await screen.findByText(/Could not load the apply status: Request failed \(HTTP 502\)/)).toBeInTheDocument();

    await act(async () => { await vi.advanceTimersByTimeAsync(5000); });
    expect(api.nameserverApply).toHaveBeenCalledTimes(3);
    expect(screen.queryByText(/Request failed \(HTTP 502\)/)).not.toBeInTheDocument();
    expect(screen.getByText("Rewriting zones")).toBeInTheDocument();
  });

  it("keeps a refused start visible while the running job is polled", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    renderCard();
    const apply = await screen.findByRole("button", { name: "Apply to all zones" });
    api.startNameserverApply.mockRejectedValue(new Error("Another apply job is already running"));
    api.nameserverApply.mockResolvedValue({ data: { job: job({}), pending_zones: [], pending_zones_total: 0 } });
    await user.click(apply);

    expect(await screen.findByRole("alert")).toHaveTextContent("Another apply job is already running");
    expect(await screen.findByText("Rewriting zones")).toBeInTheDocument();
    await act(async () => { await vi.advanceTimersByTimeAsync(5000); });
    expect(screen.getByRole("alert")).toHaveTextContent("Another apply job is already running");
  });

  it("asks for a reload when the list changed before apply started, not with a raw code", async () => {
    const user = userEvent.setup();
    renderCard();
    api.startNameserverApply.mockRejectedValue(
      Object.assign(new Error("nameservers_revision_conflict"), { code: "nameservers_revision_conflict", status: 409 }),
    );
    await user.click(await screen.findByRole("button", { name: "Apply to all zones" }));

    expect(await screen.findByText(/Someone else changed the nameservers/)).toBeInTheDocument();
    expect(screen.queryByText("nameservers_revision_conflict")).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Reload" })).toBeInTheDocument();
  });

  it("shows the finished job, not an error, when the job ended before the cancel arrived", async () => {
    const user = userEvent.setup();
    api.nameserverApply.mockResolvedValue({ data: { job: job({ phase: "verify" }), pending_zones: [], pending_zones_total: 0 } });
    renderCard();
    const cancel = await screen.findByRole("button", { name: "Cancel apply" });
    api.cancelNameserverApply.mockRejectedValue(
      Object.assign(new Error("nameserver_apply_not_running"), { code: "nameserver_apply_not_running", status: 409 }),
    );
    api.nameserverApply.mockResolvedValue({ data: { job: job({ phase: "done" }), pending_zones: [], pending_zones_total: 0 } });
    await user.click(cancel);

    expect(await screen.findByText("Done")).toBeInTheDocument();
    expect(screen.queryByText("nameserver_apply_not_running")).not.toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it.each([
    ["en", 1, "Staging ns2.example.test: 0 of 1 zone copied"],
    ["ro", 1, "Se pregătește ns2.example.test: 0 din 1 zonă copiată"],
    ["ro", 3, "Se pregătește ns2.example.test: 0 din 3 zone copiate"],
    ["ro", 25, "Se pregătește ns2.example.test: 0 din 25 de zone copiate"],
  ])("counts the staged zones in %s for %d", async (language, total, text) => {
    await i18n.changeLanguage(language);
    api.nameserverStage.mockResolvedValue({ data: { stage: stage({ zones_total: total, zones_ready: 0 }) } });
    renderCard();

    expect(await screen.findByText(text)).toBeInTheDocument();
  });

  it("keeps unsaved edits and reads nothing again when the language changes", async () => {
    const user = userEvent.setup();
    renderCard();

    await user.type(await screen.findByLabelText("Nameserver 1 name"), "x");
    await act(async () => { await i18n.changeLanguage("ro"); });

    expect(await screen.findByLabelText("Numele serverului de nume 1")).toHaveValue("ns1.example.testx");
    expect(api.nameservers).toHaveBeenCalledOnce();
    expect(api.nameserverApply).toHaveBeenCalledOnce();
    expect(api.nameserverStage).toHaveBeenCalledOnce();
    expect(api.listNodes).toHaveBeenCalledOnce();
  });

  it("shows a failed status read in the language picked after it failed", async () => {
    api.nameserverApply.mockRejectedValue(new Error("boom"));
    api.nameserverStage.mockRejectedValue(new Error("bang"));
    renderCard();

    expect(await screen.findByText("Could not load the apply status: boom")).toBeInTheDocument();
    await act(async () => { await i18n.changeLanguage("ro"); });

    expect(screen.getByText("Starea aplicării nu a putut fi încărcată: boom")).toBeInTheDocument();
    expect(screen.getByText("Pregătirea serverelor de nume nu a putut fi încărcată: bang")).toBeInTheDocument();
  });

  it("shows the editor and a running job in Romanian", async () => {
    await i18n.changeLanguage("ro");
    api.nameserverApply.mockResolvedValue({
      data: { job: job({ phase: "verify", last_error: "node ns-a unreachable" }), pending_zones: [], pending_zones_total: 0 },
    });
    renderCard();

    expect(await screen.findByLabelText("Numele serverului de nume 1")).toHaveValue("ns1.example.test");
    expect(screen.getByText("Servere de nume")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Adăugați un server de nume" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Salvați serverele de nume" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Eliminați serverul de nume 1" })).toBeInTheDocument();
    expect(await screen.findByText("Se verifică")).toBeInTheDocument();
    expect(screen.getByText("Aplicare pentru revizia 3")).toBeInTheDocument();
    expect(value("Zone încă neverificate")).toHaveTextContent("0");
    expect(screen.getByText("Ultima eroare: node ns-a unreachable")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Anulați aplicarea" })).toBeInTheDocument();
    expect(rawKeys()).toEqual([]);
  });

  it("says to save first while unsaved edits keep apply disabled", async () => {
    const user = userEvent.setup();
    renderCard();

    const apply = await screen.findByRole("button", { name: "Apply to all zones" });
    expect(screen.queryByText(/Save the list before applying/)).not.toBeInTheDocument();
    await user.type(screen.getByLabelText("Nameserver 1 name"), "x");
    expect(apply).toBeDisabled();
    expect(screen.getByText("Save the list before applying it to all zones.")).toBeInTheDocument();
    await user.type(screen.getByLabelText("Nameserver 1 name"), "{Backspace}");
    expect(screen.queryByText(/Save the list before applying/)).not.toBeInTheDocument();
  });
});
