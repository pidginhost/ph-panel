import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import i18n from "@phpanel/core-shared/i18n";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";
import { formatDateTime } from "@phpanel/core-shared/lib/format";

const api = vi.hoisted(() => ({
  dnsCluster: vi.fn(),
  approveDnsPin: vi.fn(),
  health: vi.fn(),
}));

vi.mock("../lib/api/admin", () => ({
  nodes: { dnsCluster: api.dnsCluster, approveDnsPin: api.approveDnsPin },
  dns: { health: api.health },
}));
vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }));

import { NodeDNSClusterCard } from "./NodeDNSClusterCard";

const OLD_PIN = "b2xkLWtleS1vbGQta2V5LW9sZC1rZXktb2xkLWtleTA=";
const NEW_PIN = "bmV3LWtleS1uZXcta2V5LW5ldy1rZXktbmV3LWtleTA=";

function identity(over: Record<string, unknown> = {}) {
  return {
    node_id: "n1", reported_pin: OLD_PIN, approved_pin: OLD_PIN, pending_pin: null,
    knot_version: "3.4.6", knot_tls: true, csm_tcp_in_allow: true, csm_firewall_active: true,
    csm_ipv6_filtering: true, state: "blocked",
    reason: "port 853 open to everyone: set firewall.tcp_in (and tcp6_in if used) explicitly without 853",
    desired_generation: 5, applied_generation: 4, tls_listen_addresses: ["192.0.2.10"],
    csm_warnings: ["infra_ips entry 198.51.100.7/32 admits port 853"],
    reported_at: "2026-11-15T10:00:00Z", pin_approved_at: "2026-11-01T10:00:00Z", pin_approved_by: null,
    ...over,
  };
}

function status(over: Record<string, unknown> = {}) {
  return {
    identity: identity(),
    prerequisites: { met: false, reasons: ["CSM firewall is not enabled", "Knot 3.4 or newer with TLS is required"] },
    pending_deletions: 2,
    ...over,
  };
}

const LAST_POLL = "2026-11-15T09:58:00Z";
const LAST_OK = "2026-11-15T09:30:00Z";
const LAST_RESULT = "2026-11-15T09:55:00Z";

function health() {
  return {
    checked_at: "2026-11-15T10:00:00Z",
    last_poll_at: LAST_POLL,
    next_poll_at: "2026-11-15T10:03:00Z",
    publications: [],
    nodes: [
      {
        node: { id: "n2", name: "ns-b" }, status: "healthy", apply: null,
        transfers_interrupted_by: [], pending_deletions: [], zones: [],
      },
      {
        node: { id: "n1", name: "ns-a" },
        status: "degraded",
        apply: {
          desired_generation: 5, applied_generation: 4, applied_at: LAST_RESULT, state: "conflicts",
          reason: "zone example.test exists outside the cluster", conflict_count: 3, failed_zones: 0,
          conflicts: [], incompatible: false, attempts: 1, problem_since: null, last_result_at: LAST_RESULT,
        },
        transfers_interrupted_by: ["n2"],
        pending_deletions: [
          { zone: "gone.example.test", primary_delete: "deleted", attempts: 4, last_error: "zone still served", created_at: LAST_OK },
        ],
        zones: [
          {
            node_id: "n1", zone: "shop.example.test", type: "slave", state: "behind", serial: 7, primary_serial: 9,
            expires_in: 600000, last_ok_serial: 7, last_ok_expires_in: 604800, last_ok_at: LAST_OK,
            last_apply_generation: 4, last_apply_state: "applied", reason: "serial 7 is behind the primary's 9",
            first_lag_at: LAST_OK, checked_at: LAST_POLL,
          },
        ],
      },
    ],
  };
}

describe("NodeDNSClusterCard", () => {
  beforeEach(() => {
    for (const fn of Object.values(api)) fn.mockReset();
    api.dnsCluster.mockResolvedValue({ data: status() });
    api.health.mockResolvedValue({ data: health() });
  });

  afterEach(async () => {
    await i18n.changeLanguage("en");
  });

  it("shows readiness, prerequisites, warnings, generations and zone copy health", async () => {
    render(<NodeDNSClusterCard nodeId="n1" />);

    expect(await screen.findByText("Blocked")).toHaveAttribute("data-variant", "destructive");
    expect(screen.getByText(/port 853 open to everyone/)).toBeInTheDocument();
    expect(screen.getByText("3.4.6")).toBeInTheDocument();

    const missing = screen.getByRole("list", { name: "Missing prerequisites" });
    expect(within(missing).getByText("CSM firewall is not enabled")).toBeInTheDocument();
    expect(within(missing).getByText("Knot 3.4 or newer with TLS is required")).toBeInTheDocument();
    const warnings = screen.getByRole("list", { name: "CSM warnings" });
    expect(within(warnings).getByText("infra_ips entry 198.51.100.7/32 admits port 853")).toBeInTheDocument();

    expect(screen.getByText("Applied generation").nextElementSibling).toHaveTextContent("4 of 5");
    expect(screen.getByText("Conflicts").nextElementSibling).toHaveTextContent("3");
    expect(screen.getByText("Pending deletions").nextElementSibling).toHaveTextContent("2");

    expect(await screen.findByText(formatDateTime(LAST_POLL), { exact: false })).toBeInTheDocument();
    const lastApply = screen.getByText("Last apply").nextElementSibling;
    expect(lastApply).toHaveTextContent("Applied with conflicts");
    expect(lastApply).toHaveTextContent("zone example.test exists outside the cluster");
    expect(lastApply).toHaveTextContent(formatDateTime(LAST_RESULT));

    const zones = screen.getByRole("table", { name: "Zone copies" });
    expect(within(zones).getByRole("columnheader", { name: "Last complete reading" })).toBeInTheDocument();
    const row = within(zones).getByText("shop.example.test").closest("tr")!;
    expect(within(row).getByText("Behind")).toHaveAttribute("data-variant", "warning");
    expect(row).toHaveTextContent("serial 7 is behind the primary's 9");
    expect(row).toHaveTextContent(formatDateTime(LAST_OK));
    expect(row).toHaveTextContent("6d 22h");

    expect(screen.getByText(/gone\.example\.test/)).toBeInTheDocument();
    expect(screen.getByText(/zone still served/)).toBeInTheDocument();
    expect(screen.getByText(/ns-b/)).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Approve new key" })).not.toBeInTheDocument();
  });

  it("shows the sample times in the panel language", async () => {
    await i18n.changeLanguage("ro");
    render(<NodeDNSClusterCard nodeId="n1" />);

    const lastSample = (await screen.findByText("Ultima verificare a stării")).nextElementSibling;
    expect(lastSample).toHaveTextContent(formatDateTime(LAST_POLL));
    expect(lastSample).toHaveTextContent("15 nov. 2026");
    expect(screen.getByText("Blocat")).toBeInTheDocument();
    expect(screen.getByRole("list", { name: "Cerințe lipsă" })).toBeInTheDocument();
    expect(screen.getByText("Generație aplicată").nextElementSibling).toHaveTextContent("4 din 5");
    expect(screen.getByRole("columnheader", { name: "Ultima citire completă" })).toBeInTheDocument();
    expect(rawKeys(["shop.example.test"])).toEqual([]);
  });

  it("names a state this build has no wording for, in words", async () => {
    api.dnsCluster.mockResolvedValue({ data: status({ identity: identity({ state: "key_rotation" }) }) });
    const report = health();
    report.nodes[1].apply!.state = "partly_applied";
    report.nodes[1].zones[0].state = "being_signed";
    api.health.mockResolvedValue({ data: report });
    render(<NodeDNSClusterCard nodeId="n1" />);

    // A state still in progress is neither healthy nor broken.
    expect(await screen.findByText("Key rotation")).toHaveAttribute("data-variant", "secondary");
    expect(await screen.findByText("Being signed")).toBeInTheDocument();
    expect(screen.getByText("Last apply").nextElementSibling).toHaveTextContent("Partly applied");
  });

  it("says when every prerequisite is met and the node has not reported yet", async () => {
    api.dnsCluster.mockResolvedValue({ data: { identity: null, prerequisites: { met: true, reasons: [] }, pending_deletions: 0 } });
    render(<NodeDNSClusterCard nodeId="n1" />);

    expect(await screen.findByText("This node has not reported a DNS cluster identity yet.")).toBeInTheDocument();
    expect(screen.getByText("All prerequisites are met.")).toBeInTheDocument();
  });

  it("shows the old and new key and approves the new one only after confirmation", async () => {
    const user = userEvent.setup();
    api.dnsCluster.mockResolvedValue({ data: status({ identity: identity({ pending_pin: NEW_PIN, reported_pin: NEW_PIN }) }) });
    const beforeApproval = health();
    beforeApproval.nodes[1].transfers_interrupted_by = [];
    api.health.mockResolvedValueOnce({ data: beforeApproval });
    render(<NodeDNSClusterCard nodeId="n1" />);

    expect((await screen.findByText("Current key")).nextElementSibling).toHaveTextContent(OLD_PIN);
    expect(screen.getByText("New key").nextElementSibling).toHaveTextContent(NEW_PIN);

    await user.click(screen.getByRole("button", { name: "Approve new key" }));
    const dialog = await screen.findByRole("alertdialog");
    expect(within(dialog).getByText(NEW_PIN)).toBeInTheDocument();
    expect(api.approveDnsPin).not.toHaveBeenCalled();

    api.approveDnsPin.mockResolvedValue({ data: status({ identity: identity({ approved_pin: NEW_PIN, reported_pin: NEW_PIN }) }) });
    await user.click(within(dialog).getByRole("button", { name: "Approve" }));

    await waitFor(() => expect(api.approveDnsPin).toHaveBeenCalledWith("n1", NEW_PIN));
    await waitFor(() => expect(screen.queryByText("New key")).not.toBeInTheDocument());
    expect(screen.getByText("Current key").nextElementSibling).toHaveTextContent(NEW_PIN);
    expect(await screen.findByText(/Transfers are interrupted until these nodes apply the new key: ns-b/)).toBeInTheDocument();

    const converged = health();
    converged.nodes[1].transfers_interrupted_by = [];
    api.health.mockResolvedValue({ data: converged });
    api.dnsCluster.mockResolvedValue({ data: status({ identity: identity({ state: "ready", approved_pin: NEW_PIN }) }) });
    await user.click(screen.getByRole("button", { name: "Refresh" }));
    expect(await screen.findByText("Ready")).toBeInTheDocument();
    await waitFor(() => expect(screen.queryByText(/Transfers are interrupted/)).not.toBeInTheDocument());
  });

  it("shows a refused approval and reloads the status", async () => {
    const user = userEvent.setup();
    api.dnsCluster.mockResolvedValue({ data: status({ identity: identity({ pending_pin: NEW_PIN }) }) });
    render(<NodeDNSClusterCard nodeId="n1" />);

    await user.click(await screen.findByRole("button", { name: "Approve new key" }));
    api.approveDnsPin.mockRejectedValue(
      Object.assign(new Error("The node reported another key since this page loaded"), { code: "dns_pin_not_pending", status: 409 }),
    );
    await user.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: "Approve" }));

    const dialog = screen.getByRole("alertdialog");
    expect(await within(dialog).findByRole("alert")).toHaveTextContent("The node reported another key since this page loaded");
    await waitFor(() => expect(api.dnsCluster).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(within(dialog).getByRole("button", { name: "Approve" })).toBeEnabled());

    await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(screen.queryByText("The node reported another key since this page loaded")).not.toBeInTheDocument();

    // A dialog opened again starts without the old refusal.
    await user.click(screen.getByRole("button", { name: "Approve new key" }));
    expect(within(await screen.findByRole("alertdialog")).queryByRole("alert")).not.toBeInTheDocument();
  });

  it("keeps the approval dialog open until the key is approved", async () => {
    const user = userEvent.setup();
    api.dnsCluster.mockResolvedValue({ data: status({ identity: identity({ pending_pin: NEW_PIN }) }) });
    let finish!: (value: unknown) => void;
    api.approveDnsPin.mockReturnValue(new Promise((resolve) => { finish = resolve; }));
    render(<NodeDNSClusterCard nodeId="n1" />);

    await user.click(await screen.findByRole("button", { name: "Approve new key" }));
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Approve" }));

    expect(await within(dialog).findByRole("button", { name: "Approving..." })).toBeDisabled();
    expect(within(dialog).getByRole("button", { name: "Cancel" })).toBeDisabled();
    expect(screen.getByRole("alertdialog")).toBe(dialog);

    await act(async () => { finish({ data: status({ identity: identity({ approved_pin: NEW_PIN }) }) }); });
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(api.approveDnsPin).toHaveBeenCalledExactlyOnceWith("n1", NEW_PIN);
  });

  it("keeps the identity visible when the health report fails", async () => {
    api.health.mockRejectedValue(new Error("Request failed (HTTP 502)"));
    render(<NodeDNSClusterCard nodeId="n1" />);

    expect(await screen.findByText("3.4.6")).toBeInTheDocument();
    expect(await screen.findByText(/Could not load zone copy health: Request failed \(HTTP 502\)/)).toBeInTheDocument();
  });

  it("shows failed polling and incomplete transfer reports alongside retained samples", async () => {
    api.health.mockResolvedValue({ data: { ...health(), poll_error: "The health poll failed", cluster_error: "Could not read transfer state" } });
    render(<NodeDNSClusterCard nodeId="n1" />);
    expect(await screen.findByText("The health poll failed")).toBeInTheDocument();
    expect(screen.getByText("Could not read transfer state")).toBeInTheDocument();
    expect(screen.getByText("shop.example.test")).toBeInTheDocument();
  });

  it("does not let a pre-approval health read replace the new transfer report", async () => {
    const user = userEvent.setup();
    let finish!: (value: unknown) => void;
    api.health.mockImplementationOnce(() => new Promise((resolve) => { finish = resolve; }));
    api.dnsCluster.mockResolvedValue({ data: status({ identity: identity({ pending_pin: NEW_PIN }) }) });
    api.approveDnsPin.mockResolvedValue({ data: status({ identity: identity({ approved_pin: NEW_PIN }) }) });
    render(<NodeDNSClusterCard nodeId="n1" />);
    await user.click(await screen.findByRole("button", { name: "Approve new key" }));
    await user.click(within(screen.getByRole("alertdialog")).getByRole("button", { name: "Approve" }));
    expect(await screen.findByText(/Transfers are interrupted/)).toBeInTheDocument();

    const oldReport = health();
    oldReport.nodes[1].transfers_interrupted_by = [];
    await act(async () => { finish({ data: oldReport }); });
    expect(screen.getByText(/Transfers are interrupted/)).toBeInTheDocument();
  });

  it("shows a loader until the status arrives and keeps Refresh busy while it reads", async () => {
    const user = userEvent.setup();
    let finish!: (value: unknown) => void;
    api.dnsCluster.mockImplementationOnce(() => new Promise((resolve) => { finish = resolve; }));
    render(<NodeDNSClusterCard nodeId="n1" />);

    expect(await screen.findByText("Loading...")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Refreshing..." })).toBeDisabled();

    await act(async () => { finish({ data: status() }); });
    expect(await screen.findByText("Blocked")).toBeInTheDocument();
    expect(screen.queryByText("Loading...")).not.toBeInTheDocument();
    const refresh = screen.getByRole("button", { name: "Refresh" });
    expect(refresh).toBeEnabled();

    api.health.mockImplementationOnce(() => new Promise((resolve) => { finish = resolve; }));
    await user.click(refresh);
    expect(screen.getByRole("button", { name: "Refreshing..." })).toBeDisabled();
    await act(async () => { finish({ data: health() }); });
    expect(screen.getByRole("button", { name: "Refresh" })).toBeEnabled();
  });
});
