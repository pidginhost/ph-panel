import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import i18n from "@phpanel/core-shared/i18n";
import { formatDateTime } from "@phpanel/core-shared/lib/format";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";

const api = vi.hoisted(() => ({
  health: vi.fn(),
  dnssecStatus: vi.fn(),
  setDnssec: vi.fn(),
  rotateDnssecKey: vi.fn(),
  confirmDnssecKskSubmitted: vi.fn(),
}));

vi.mock("../../lib/api/admin", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../lib/api/admin")>()),
  dns: api,
}));
vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }));

import { toast } from "sonner";
import { DNSPage } from "./DNSPage";

const POLL = "2026-11-15T09:58:00Z";

function zone(over: Record<string, unknown>) {
  return {
    node_id: "n1", zone: "a.example.test", type: "slave", state: "equal", serial: 9, primary_serial: 9,
    expires_in: 600000, last_ok_serial: 9, last_ok_expires_in: 600000, last_ok_at: POLL,
    last_apply_generation: 4, last_apply_state: "applied", reason: "", first_lag_at: null, checked_at: POLL,
    ...over,
  };
}

function node(id: string, name: string, over: Record<string, unknown>) {
  return {
    node: { id, name, hostname: `${name}.example.test` }, status: "healthy", apply: null,
    transfers_interrupted_by: [], pending_deletions: [], zones: [], ...over,
  };
}

function health() {
  return {
    checked_at: "2026-11-15T10:00:00Z",
    last_poll_at: POLL,
    next_poll_at: "2026-11-15T10:03:00Z",
    poll_error: "DNS zone ownership changed during the poll 3 times; sampling again at the next poll",
    nodes: [
      node("n1", "ns-a", {
        status: "degraded",
        zones: [
          zone({ zone: "lag.example.test", state: "behind", serial: 7, reason: "serial 7 is behind the primary's 9" }),
          zone({ zone: "new.example.test", state: "unknown", serial: null, expires_in: null, reason: "first transfer pending" }),
        ],
      }),
      node("n2", "ns-b", {
        status: "error",
        zones: [zone({ node_id: "n2", zone: "lost.example.test", state: "missing", serial: null, reason: "the copy is missing" })],
      }),
      node("n3", "ns-c", { zones: [zone({ node_id: "n3", zone: "ok.example.test" })] }),
    ],
    publications: [
      { zone: "wait.example.test", primary_node_id: "n1", wait_reason: "waiting for ns-b to apply", last_error: "", attempts: 2 },
    ],
  };
}

function row(name: string) {
  return screen.getByText(name, { selector: "td" }).closest("tr")!;
}

function dnssec(zoneName: string, over: Record<string, unknown> = {}) {
  return {
    node_id: "n1", zone: zoneName, enabled: true, policy: "",
    ds_records: [`${zoneName}. 3600 IN DS 1 13 2 AAAA`], key_summary: ["ksk 1 active"], ...over,
  };
}

// The agent's text arrives as "<code>: <reason>" in the error code.
function apiError(code: string) {
  return Object.assign(new Error("mangled"), { code });
}

async function openZones(user: ReturnType<typeof userEvent.setup>, zones: string[]) {
  api.health.mockResolvedValue({
    data: { ...health(), nodes: [node("n1", "ns-a", { zones: zones.map((z) => zone({ zone: z, type: "master" })) })] },
  });
  render(<DNSPage />);
  await user.click(within(await screen.findByText("ns-a", { selector: "td" }).then((c) => c.closest("tr")!))
    .getByRole("button", { name: "Show zones of ns-a" }));
}

async function openDNSSEC(user: ReturnType<typeof userEvent.setup>, zoneName: string) {
  await user.click(within(row(zoneName)).getByRole("button", { name: "DNSSEC" }));
  return screen.findByRole("dialog");
}

describe("DNSPage", () => {
  beforeEach(() => {
    for (const fn of Object.values(api)) fn.mockReset();
    api.health.mockResolvedValue({ data: health() });
  });

  it("shows degraded nodes and lagging, missing and unknown zone copies", async () => {
    const user = userEvent.setup();
    render(<DNSPage />);

    await screen.findByText("ns-a", { selector: "td" });
    expect(row("ns-a")).toHaveTextContent("Degraded");
    expect(row("ns-a")).not.toHaveTextContent("Healthy");
    expect(row("ns-b")).toHaveTextContent("Error");
    expect(row("ns-c")).toHaveTextContent("Healthy");
    expect(within(row("ns-a")).getByText("Degraded")).toHaveAttribute("data-variant", "warning");
    expect(within(row("ns-b")).getByText("Error")).toHaveAttribute("data-variant", "destructive");
    expect(within(row("ns-c")).getByText("Healthy")).toHaveAttribute("data-variant", "default");
    expect(screen.getByText(/Cluster health/)).toHaveTextContent("Degraded");
    expect(screen.getByText(formatDateTime(POLL), { exact: false })).toHaveTextContent("Last health check");
    expect(screen.getByText(/ownership changed during the poll/)).toBeInTheDocument();
    expect(screen.getByText(/wait\.example\.test/).closest("li")).toHaveTextContent("waiting for ns-b to apply");

    await user.click(within(row("ns-a")).getByRole("button", { name: "Show zones of ns-a" }));
    expect(within(row("lag.example.test")).getByText("Behind")).toHaveAttribute("data-variant", "warning");
    expect(row("lag.example.test")).toHaveTextContent("serial 7 is behind the primary's 9");
    expect(within(row("new.example.test")).getByText("Unknown")).toHaveAttribute("data-variant", "outline");
    expect(row("new.example.test")).toHaveTextContent("first transfer pending");

    await user.click(within(row("ns-b")).getByRole("button", { name: "Show zones of ns-b" }));
    expect(within(row("lost.example.test")).getByText("Missing")).toHaveAttribute("data-variant", "destructive");
  });

  it("lets the node table scroll sideways instead of clipping it", async () => {
    render(<DNSPage />);

    await screen.findByText("ns-a", { selector: "td" });
    expect(row("ns-a").closest("table")!.parentElement).toHaveClass("overflow-x-auto");
  });

  it("shows the agent-reported cluster state with its reason", async () => {
    api.health.mockResolvedValue({
      data: {
        ...health(),
        poll_error: "",
        nodes: [
          node("n1", "ns-a", { status: "degraded", error: "csm service not active" }),
          node("n2", "ns-b", { status: "configuring", error: "verifying dns cluster state" }),
          node("n3", "ns-c", { zones: [zone({ node_id: "n3", zone: "ok.example.test" })] }),
        ],
      },
    });
    render(<DNSPage />);

    await screen.findByText("ns-a", { selector: "td" });
    expect(row("ns-a")).toHaveTextContent("Degraded");
    expect(row("ns-a")).toHaveTextContent("csm service not active");
    expect(row("ns-b")).toHaveTextContent("Configuring");
    expect(row("ns-b")).not.toHaveTextContent("Healthy");
    expect(row("ns-b")).toHaveTextContent("verifying dns cluster state");
    expect(screen.getByText(/Cluster health/)).toHaveTextContent("Degraded");
  });

  it("offers no promote or DNSSEC action on cluster copies and says why", async () => {
    const user = userEvent.setup();
    api.health.mockResolvedValue({
      data: {
        ...health(),
        nodes: [node("n1", "ns-a", { zones: [zone({ zone: "copy.example.test" }), zone({ zone: "own.example.test", type: "master" })] })],
      },
    });
    render(<DNSPage />);

    await user.click(within(await screen.findByText("ns-a", { selector: "td" }).then((c) => c.closest("tr")!))
      .getByRole("button", { name: "Show zones of ns-a" }));
    const copy = row("copy.example.test");
    expect(within(copy).queryByRole("button", { name: "Promote" })).not.toBeInTheDocument();
    expect(within(copy).queryByRole("button", { name: "DNSSEC" })).not.toBeInTheDocument();
    expect(within(copy).getByText("Cluster copy")).toHaveAttribute(
      "title",
      "Managed by the DNS cluster. To promote a zone the panel does not manage, use the API.",
    );
    const own = row("own.example.test");
    expect(within(own).getByRole("button", { name: "DNSSEC" })).toBeInTheDocument();
    expect(within(own).queryByRole("button", { name: "Promote" })).not.toBeInTheDocument();
  });

  it("marks the fleet clustered from the health report, without a node count rule", async () => {
    const applied = {
      desired_generation: 4, applied_generation: 4, applied_at: POLL, state: "applied", reason: "",
      conflict_count: 0, failed_zones: 0, conflicts: null, incompatible: false, attempts: 0,
      problem_since: null, last_result_at: POLL,
    };
    api.health.mockResolvedValue({
      data: {
        checked_at: POLL, last_poll_at: POLL, next_poll_at: null, publications: null, clustered: true,
        nodes: [
          node("n1", "ns-a", { apply: applied, zones: [zone({})] }),
          node("n2", "ns-b", { apply: applied, zones: [zone({ node_id: "n2" })] }),
        ],
      },
    });
    render(<DNSPage />);

    await screen.findByText("ns-a", { selector: "td" });
    expect(screen.getByText("Clustered")).toHaveAttribute("data-variant", "default");
    expect(screen.queryByText(/At least 3 DNS nodes/)).not.toBeInTheDocument();
  });

  it("colours the cluster badge amber while a node is degraded and keeps a node without zones neutral", async () => {
    api.health.mockResolvedValue({
      data: {
        checked_at: POLL, last_poll_at: POLL, next_poll_at: null, publications: null, clustered: true,
        nodes: [node("n1", "ns-a", { status: "degraded", zones: [zone({})] }), node("n2", "ns-b", { status: "empty" })],
      },
    });
    render(<DNSPage />);

    await screen.findByText("ns-a", { selector: "td" });
    expect(screen.getByText("Clustered")).toHaveAttribute("data-variant", "warning");
    expect(within(row("ns-b")).getByText("No zones")).toHaveAttribute("data-variant", "outline");
  });

  it("shows no cluster badge after the fleet left the cluster, though a node still reports applied", async () => {
    const withdrawn = {
      desired_generation: 5, applied_generation: 5, applied_at: POLL, state: "applied", reason: "",
      conflict_count: 0, failed_zones: 0, conflicts: null, incompatible: false, attempts: 0,
      problem_since: null, last_result_at: POLL,
    };
    api.health.mockResolvedValue({
      data: {
        checked_at: POLL, last_poll_at: POLL, next_poll_at: null, publications: null, clustered: false,
        nodes: [node("n1", "ns-a", { apply: withdrawn, zones: [zone({ type: "master" })] })],
      },
    });
    render(<DNSPage />);

    await screen.findByText("ns-a", { selector: "td" });
    expect(screen.queryByText("Clustered")).not.toBeInTheDocument();
  });

  it("shows no cluster badge while no node has cluster state", async () => {
    render(<DNSPage />);

    await screen.findByText("ns-a", { selector: "td" });
    expect(screen.queryByText("Clustered")).not.toBeInTheDocument();
    expect(screen.queryByText(/At least 3 DNS nodes/)).not.toBeInTheDocument();
  });

  it("shows a failed health load with a retry instead of an empty fleet", async () => {
    const user = userEvent.setup();
    api.health.mockRejectedValueOnce(new Error("Could not read DNS health"));
    render(<DNSPage />);

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Could not load DNS health: Could not read DNS health");
    expect(screen.queryByText("No DNS nodes")).not.toBeInTheDocument();

    await user.click(within(alert).getByRole("button", { name: "Retry" }));
    expect(await screen.findByText("ns-a", { selector: "td" })).toBeInTheDocument();
    expect(screen.queryByText(/Could not load DNS health/)).not.toBeInTheDocument();
  });

  it("does not call retained healthy rows healthy when the latest poll failed", async () => {
    api.health.mockResolvedValue({ data: { ...health(), nodes: [node("n1", "ns-a", { zones: [zone({})] })] } });
    render(<DNSPage />);
    await screen.findByText("ns-a", { selector: "td" });
    expect(screen.getByText(/Cluster health/)).toHaveTextContent("Degraded");
    expect(screen.getByRole("alert")).toHaveTextContent("DNS zone ownership changed");
  });

  it("shows report failures and pending publications even with no DNS nodes", async () => {
    api.health.mockResolvedValue({ data: { ...health(), nodes: [], cluster_error: "Could not read transfer state" } });
    render(<DNSPage />);
    expect(await screen.findByText("Could not read transfer state")).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: "No DNS nodes" })).toBeInTheDocument();
    expect(screen.getByText("Enable DNS on a node to see it here.")).toBeInTheDocument();
    expect(screen.getByText(/DNS zone ownership changed/)).toBeInTheDocument();
    expect(screen.getByText("wait.example.test").closest("li")).toHaveTextContent("waiting for ns-b to apply");
  });

  it("counts a zone once however many nodes hold it, with singular and plural words", async () => {
    api.health.mockResolvedValue({
      data: {
        ...health(),
        nodes: [
          node("n1", "ns-a", { zones: [zone({ zone: "example.test", type: "master" })] }),
          node("n2", "ns-b", { zones: [zone({ node_id: "n2", zone: "example.test" })] }),
        ],
      },
    });
    render(<DNSPage />);

    await screen.findByText("ns-a", { selector: "td" });
    expect(screen.getByText("2 nodes · 1 zone · 0 errors")).toBeInTheDocument();
  });

  it("names zone roles in plain words and shows a long node error in full", async () => {
    const user = userEvent.setup();
    api.health.mockResolvedValue({
      data: {
        ...health(),
        nodes: [node("n1", "ns-a", {
          status: "degraded", error: "csm service not active",
          zones: [zone({ zone: "copy.example.test" }), zone({ zone: "own.example.test", type: "master" })],
        })],
      },
    });
    render(<DNSPage />);

    await user.click(within(await screen.findByText("ns-a", { selector: "td" }).then((c) => c.closest("tr")!))
      .getByRole("button", { name: "Show zones of ns-a" }));
    expect(within(row("own.example.test")).getByText("Primary")).toBeInTheDocument();
    expect(within(row("copy.example.test")).getByText("Copy")).toBeInTheDocument();
    expect(row("copy.example.test")).not.toHaveTextContent("slave");
    expect(screen.getByText("csm service not active")).not.toHaveClass("truncate");
  });

  describe("DNSSEC dialog", () => {
    it("shows a failed status load with a retry instead of a Disabled zone", async () => {
      const user = userEvent.setup();
      api.dnssecStatus.mockRejectedValueOnce(apiError("dnssec_status_failed: rpc error: code = Unavailable"));
      api.dnssecStatus.mockResolvedValue({ data: dnssec("own.example.test") });
      await openZones(user, ["own.example.test"]);
      const dialog = await openDNSSEC(user, "own.example.test");

      const alert = await within(dialog).findByRole("alert");
      expect(alert).toHaveTextContent("Could not load DNSSEC status: rpc error: code = Unavailable");
      expect(within(dialog).queryByText("Disabled")).not.toBeInTheDocument();
      expect(within(dialog).queryByRole("button", { name: "Enable signing" })).not.toBeInTheDocument();
      expect(within(dialog).queryByRole("button", { name: "Disable signing" })).not.toBeInTheDocument();

      await user.click(within(alert).getByRole("button", { name: "Retry" }));
      expect(await within(dialog).findByText("Enabled")).toBeInTheDocument();
      expect(within(dialog).getByText(/own\.example\.test\. 3600 IN DS/)).toBeInTheDocument();
    });

    it("shows the loader inside the dialog while the status loads", async () => {
      const user = userEvent.setup();
      api.dnssecStatus.mockReturnValue(new Promise(() => {}));
      await openZones(user, ["own.example.test"]);
      const dialog = await openDNSSEC(user, "own.example.test");

      expect(within(dialog).getByRole("status")).toHaveTextContent("Loading...");
      expect(within(dialog).queryByRole("alert")).not.toBeInTheDocument();
    });

    it("keeps the open zone's DS records when an earlier zone answers late", async () => {
      const user = userEvent.setup();
      let answerA: (v: unknown) => void = () => {};
      api.dnssecStatus.mockImplementation((_node: string, zoneName: string) =>
        zoneName === "a.example.test"
          ? new Promise((resolve) => { answerA = resolve; })
          : Promise.resolve({ data: dnssec(zoneName) }));
      await openZones(user, ["a.example.test", "b.example.test"]);

      const first = await openDNSSEC(user, "a.example.test");
      await user.click(within(first).getAllByRole("button", { name: "Close" })[0]);
      await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());

      const second = await openDNSSEC(user, "b.example.test");
      expect(await within(second).findByText(/b\.example\.test\. 3600 IN DS/)).toBeInTheDocument();

      await act(async () => { answerA({ data: dnssec("a.example.test") }); });
      expect(within(second).getByText(/b\.example\.test\. 3600 IN DS/)).toBeInTheDocument();
      expect(within(second).queryByText(/a\.example\.test\. 3600 IN DS/)).not.toBeInTheDocument();
    });

    it("asks before disabling signing, naming the zone and the DS record", async () => {
      const user = userEvent.setup();
      api.dnssecStatus.mockResolvedValue({ data: dnssec("own.example.test") });
      api.setDnssec.mockResolvedValue({ data: dnssec("own.example.test", { enabled: false, ds_records: [] }) });
      await openZones(user, ["own.example.test"]);
      const dialog = await openDNSSEC(user, "own.example.test");

      await user.click(await within(dialog).findByRole("button", { name: "Disable signing" }));
      expect(api.setDnssec).not.toHaveBeenCalled();
      const confirm = await screen.findByRole("alertdialog");
      expect(confirm).toHaveTextContent("own.example.test");
      expect(confirm).toHaveTextContent("ns-a");
      expect(confirm).toHaveTextContent("Remove the DS record at the registrar first");

      await user.click(within(confirm).getByRole("button", { name: "Disable signing" }));
      await waitFor(() => expect(api.setDnssec).toHaveBeenCalledWith(
        { node_id: "n1", zone: "own.example.test", enabled: false, policy: undefined },
      ));
      await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
      expect(toast.success).toHaveBeenCalledWith("DNSSEC signing disabled");
    });

    it("keeps the confirmation open and explains a failed disable", async () => {
      const user = userEvent.setup();
      api.dnssecStatus.mockResolvedValue({ data: dnssec("own.example.test") });
      api.setDnssec.mockRejectedValue(apiError("dnssec_update_rejected: zone is not served here"));
      await openZones(user, ["own.example.test"]);
      const dialog = await openDNSSEC(user, "own.example.test");

      await user.click(await within(dialog).findByRole("button", { name: "Disable signing" }));
      const confirm = await screen.findByRole("alertdialog");
      await user.click(within(confirm).getByRole("button", { name: "Disable signing" }));

      await waitFor(() => expect(toast.error).toHaveBeenCalledWith(
        "Could not update DNSSEC", { description: "zone is not served here" },
      ));
      expect(screen.getByRole("alertdialog")).toBeInTheDocument();
      expect(within(screen.getByRole("alertdialog")).getByRole("button", { name: "Disable signing" })).toBeEnabled();
    });

    it("explains a failed enable with the translated reason, or with none when only a code came back", async () => {
      const user = userEvent.setup();
      vi.mocked(toast.error).mockClear();
      api.dnssecStatus.mockResolvedValue({ data: dnssec("own.example.test", { enabled: false, ds_records: [] }) });
      api.setDnssec.mockRejectedValueOnce(
        Object.assign(new Error("The DNSSEC policy name is not valid."), { code: "invalid_dnssec_policy" }),
      );
      api.setDnssec.mockRejectedValueOnce(
        Object.assign(new Error("agent_pusher_unavailable"), { code: "agent_pusher_unavailable" }),
      );
      await openZones(user, ["own.example.test"]);
      const dialog = await openDNSSEC(user, "own.example.test");

      await user.type(await within(dialog).findByLabelText("DNSSEC policy"), "bad policy");
      await user.click(within(dialog).getByRole("button", { name: "Enable signing" }));
      await waitFor(() => expect(toast.error).toHaveBeenLastCalledWith(
        "Could not update DNSSEC", { description: "The DNSSEC policy name is not valid." },
      ));
      // The dialog and the typed policy stay, so the operator can correct it.
      expect(within(dialog).getByLabelText("DNSSEC policy")).toHaveValue("bad policy");

      await user.click(within(dialog).getByRole("button", { name: "Enable signing" }));
      await waitFor(() => expect(toast.error).toHaveBeenLastCalledWith(
        "Could not update DNSSEC", { description: undefined },
      ));
      expect(within(dialog).getByRole("button", { name: "Enable signing" })).toBeEnabled();
      expect(toast.success).not.toHaveBeenCalledWith("DNSSEC signing enabled");
    });

    it("colours the signing state like every other status", async () => {
      const user = userEvent.setup();
      api.dnssecStatus.mockResolvedValueOnce({ data: dnssec("own.example.test") });
      api.dnssecStatus.mockResolvedValue({ data: dnssec("off.example.test", { enabled: false }) });
      await openZones(user, ["own.example.test", "off.example.test"]);

      let dialog = await openDNSSEC(user, "own.example.test");
      expect(await within(dialog).findByText("Enabled")).toHaveAttribute("data-variant", "default");
      await user.click(within(dialog).getAllByRole("button", { name: "Close" })[0]);

      dialog = await openDNSSEC(user, "off.example.test");
      expect(await within(dialog).findByText("Disabled")).toHaveAttribute("data-variant", "outline");
    });

    it("does not offer Disable signing on a zone that is not signed", async () => {
      const user = userEvent.setup();
      api.dnssecStatus.mockResolvedValue({ data: dnssec("own.example.test", { enabled: false, ds_records: [] }) });
      await openZones(user, ["own.example.test"]);
      const dialog = await openDNSSEC(user, "own.example.test");

      expect(await within(dialog).findByRole("button", { name: "Disable signing" })).toBeDisabled();
      expect(within(dialog).getByRole("button", { name: "Enable signing" })).toBeEnabled();
    });

    it("asks before rolling the KSK and says the registrar step follows", async () => {
      const user = userEvent.setup();
      api.dnssecStatus.mockResolvedValue({ data: dnssec("own.example.test") });
      api.rotateDnssecKey.mockResolvedValue({ data: { node_id: "n1", zone: "own.example.test", success: true, message: "" } });
      await openZones(user, ["own.example.test"]);
      const dialog = await openDNSSEC(user, "own.example.test");

      await user.click(await within(dialog).findByRole("button", { name: "Roll KSK" }));
      expect(api.rotateDnssecKey).not.toHaveBeenCalled();
      const confirm = await screen.findByRole("alertdialog");
      expect(confirm).toHaveTextContent("own.example.test");
      expect(confirm).toHaveTextContent("registrar");

      await user.click(within(confirm).getByRole("button", { name: "Roll KSK" }));
      await waitFor(() => expect(api.rotateDnssecKey).toHaveBeenCalledWith(
        { node_id: "n1", zone: "own.example.test", key_type: "ksk" },
      ));
      await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    });

    it("says the parent DS TTL is in seconds and explains the policy and confirm fields", async () => {
      const user = userEvent.setup();
      api.dnssecStatus.mockResolvedValue({ data: dnssec("own.example.test") });
      await openZones(user, ["own.example.test"]);
      const dialog = await openDNSSEC(user, "own.example.test");

      expect(await within(dialog).findByLabelText("Parent DS TTL (seconds)")).toHaveValue(86400);
      expect(within(dialog).getByLabelText("DNSSEC policy")).toHaveAccessibleDescription(/Leave it empty/);
      expect(within(dialog).getByText(/then click Confirm DS submitted/)).toBeInTheDocument();
    });
  });

  it("shows the page loader until the health report arrives", async () => {
    api.health.mockReturnValue(new Promise(() => {}));
    render(<DNSPage />);

    expect(await screen.findByRole("status")).toHaveTextContent("Loading...");
    expect(screen.getByRole("heading", { name: "DNS cluster" })).toBeInTheDocument();
  });

  it("heads the zone count column like the other columns", async () => {
    render(<DNSPage />);

    await screen.findByText("ns-a", { selector: "td" });
    expect(screen.getByRole("columnheader", { name: "Zones" })).toBeInTheDocument();
  });

  it("shows a zone role or state this build does not know as the node sent it", async () => {
    const user = userEvent.setup();
    api.health.mockResolvedValue({
      data: { ...health(), nodes: [node("n1", "ns-a", { zones: [zone({ zone: "odd.example.test", type: "stub", state: "frozen" })] })] },
    });
    render(<DNSPage />);

    await user.click(within(await screen.findByText("ns-a", { selector: "td" }).then((c) => c.closest("tr")!))
      .getByRole("button", { name: "Show zones of ns-a" }));
    expect(row("odd.example.test")).toHaveTextContent("stub");
    expect(row("odd.example.test")).toHaveTextContent("frozen");
  });

  describe("in Romanian", () => {
    afterEach(async () => {
      await i18n.changeLanguage("en");
    });

    it("uses diacritics and the polite form, with no raw keys", async () => {
      await i18n.changeLanguage("ro");
      render(<DNSPage />);

      await screen.findByText("ns-a", { selector: "td" });
      expect(screen.getByRole("button", { name: "Reîncărcați" })).toBeInTheDocument();
      expect(row("ns-c")).toHaveTextContent("Sănătos");
      expect(screen.getByText(/Starea clusterului/)).toHaveTextContent("Degradat");
      expect(screen.getByText(formatDateTime(POLL), { exact: false })).toHaveTextContent("nov.");
      expect(screen.getByRole("columnheader", { name: "Zone" })).toBeInTheDocument();
      expect(rawKeys(["wait.example.test"])).toEqual([]);
    });
  });

  it("has Romanian text for every English string of this page", () => {
    const ro = i18n.getResourceBundle("ro", "translation");
    const missing = Object.keys(i18n.getResourceBundle("en", "translation"))
      .filter((key) => key.startsWith("dns.") && !(key in ro));
    expect(missing).toEqual([]);
  });
});
