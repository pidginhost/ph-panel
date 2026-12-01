/**
 * SecurityPage tests.
 *
 * The page is the operator's view of CSM across the fleet: findings, the
 * attackers behind them, each node's blocks and the verdict callbacks. The
 * unban flow is the one that changes a node, so it must show every block an
 * unban lifts, and say plainly when one of them is a whole subnet.
 */

import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router";
import { ApiError } from "@phpanel/core-shared/lib/api/client";
import i18n from "@phpanel/core-shared/i18n";
import { formatDateTime } from "@phpanel/core-shared/lib/format";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";

const {
  mockFindings,
  mockAttackers,
  mockVerdicts,
  mockBlocks,
  mockCheck,
  mockUnban,
  mockNodes,
  mockToastError,
} = vi.hoisted(() => ({
  mockFindings: vi.fn(),
  mockAttackers: vi.fn(),
  mockVerdicts: vi.fn(),
  mockBlocks: vi.fn(),
  mockCheck: vi.fn(),
  mockUnban: vi.fn(),
  mockNodes: vi.fn(),
  mockToastError: vi.fn(),
}));

vi.mock("../../lib/api/admin", () => ({
  security: {
    findings: mockFindings,
    attackers: mockAttackers,
    verdicts: mockVerdicts,
    blocks: mockBlocks,
    checkBlock: mockCheck,
    unban: mockUnban,
  },
  nodes: { list: mockNodes },
}));

vi.mock("sonner", () => ({
  toast: { success: vi.fn(), error: mockToastError, info: vi.fn() },
}));

import { SecurityPage } from "./SecurityPage";

// Radix Select drives its listbox with pointer capture and scrollIntoView,
// which jsdom does not implement.
beforeAll(() => {
  Element.prototype.hasPointerCapture ??= () => false;
  Element.prototype.setPointerCapture ??= () => {};
  Element.prototype.releasePointerCapture ??= () => {};
  Element.prototype.scrollIntoView ??= () => {};
});

const NODE_A = { id: "58ec2a36-7b15-4142-8f9c-494c858abf75", name: "node-a", hostname: "a.example.com" };
const NODE_B = { id: "6a1f0c2e-3b4d-4e5f-8a9b-0c1d2e3f4a5b", name: "node-b", hostname: "b.example.com" };

const FINDING = {
  id: "e812dec6-471a-409e-9fe1-3da1c68e21af",
  node_id: NODE_A.id,
  node_hostname: "a.example.com",
  remote_finding_id: "5b0c3f7e9a1d4c2b8e6f0a1b2c3d4e5f",
  hostname: "a.example.com",
  check: "wp_login_bruteforce",
  severity: 2,
  message: "WordPress brute force from 203.0.113.7",
  details: "42 failed logins in 60s",
  source_ip: "203.0.113.7",
  attacker: "203.0.113.7",
  tenant_id: "alice",
  account_id: "41078d7c-7a78-407a-9bba-dc13c2adbfc1",
  account_username: "alice",
  domain: "shop.example.com",
  payload: { check: "wp_login_bruteforce", count: 42 },
  occurred_at: "2026-10-14T18:14:36Z",
  first_seen_at: "2026-10-14T18:14:36Z",
  last_seen_at: "2026-10-14T18:14:36Z",
  occurrences: 3,
};

const ATTACKER = {
  attacker: "198.51.100.4",
  node_count: 2,
  findings: 4,
  occurrences: 17,
  max_severity: 1,
  first_seen: "2026-10-14T09:02:11Z",
  last_seen: "2026-10-14T18:14:36Z",
  checks: ["mail_bruteforce", "ssh_bruteforce"],
};

const VERDICT = {
  id: "45960908-d9d4-4d1f-b288-6db37f3aab7b",
  node_id: NODE_A.id,
  node_hostname: "a.example.com",
  ip: "192.0.2.10",
  reason: "ssh_bruteforce",
  source: "auto_response",
  verdict: "block",
  note: "not a fleet node",
  payload: { ip: "192.0.2.10" },
  created_at: "2026-10-14T18:14:36Z",
};

const ADDRESS_BLOCK = {
  address: "203.0.113.7",
  subnet: false,
  reason: "ssh_bruteforce",
  source: "auto_response",
  blocked_at: "2026-10-14T09:00:00Z",
  expires_at: "2026-10-15T09:00:00Z",
};

const SUBNET_BLOCK = {
  address: "203.0.113.0/24",
  subnet: true,
  reason: "mail_subnet_spray",
  source: "",
  blocked_at: "2026-10-14T09:00:00Z",
  expires_at: null,
};

function list<T>(items: T[], total = items.length) {
  return { data: { items, total, limit: 50, offset: 0 } };
}

function lastCall(mock: ReturnType<typeof vi.fn>) {
  return mock.mock.calls[mock.mock.calls.length - 1];
}

function renderPage() {
  return render(
    <MemoryRouter>
      <SecurityPage />
    </MemoryRouter>,
  );
}

async function pickOption(user: ReturnType<typeof userEvent.setup>, combobox: string, option: string) {
  await user.click(screen.getByRole("combobox", { name: combobox }));
  await user.click(await screen.findByRole("option", { name: option }));
}

beforeEach(() => {
  mockFindings.mockReset().mockResolvedValue(list([FINDING]));
  mockAttackers.mockReset().mockResolvedValue(list([ATTACKER]));
  mockVerdicts.mockReset().mockResolvedValue(list([VERDICT]));
  mockBlocks.mockReset().mockResolvedValue({
    data: { firewall_enabled: false, blocks: [ADDRESS_BLOCK, SUBNET_BLOCK] },
  });
  mockCheck.mockReset();
  mockUnban.mockReset();
  mockNodes.mockReset().mockResolvedValue({ data: [NODE_A, NODE_B] });
  mockToastError.mockReset();
});

describe("SecurityPage", () => {
  it("does not request more node pages after leaving the screen", async () => {
    let complete!: () => void;
    mockNodes.mockImplementationOnce(() => new Promise((resolve) => {
      complete = () => resolve({ data: [NODE_A], meta: { page: 1, per_page: 1, total: 2 } });
    }));
    const view = renderPage();
    await waitFor(() => expect(complete).toBeDefined());
    view.unmount();
    await act(async () => { complete(); });

    expect(mockNodes.mock.calls).toEqual([[1]]);
  });

  it("loads every node page before offering nodes for block management", async () => {
    mockNodes.mockResolvedValueOnce({ data: [NODE_A], meta: { page: 1, per_page: 1, total: 2 } })
      .mockResolvedValueOnce({ data: [NODE_B], meta: { page: 2, per_page: 1, total: 2 } });
    const user = userEvent.setup();
    renderPage();
    await user.click(screen.getByRole("tab", { name: "Blocked IPs" }));
    await pickOption(user, "Node", "node-b");

    expect(mockNodes.mock.calls).toEqual([[1], [2]]);
    await waitFor(() => expect(mockBlocks).toHaveBeenCalledWith(NODE_B.id));
    await screen.findByText("203.0.113.7");
  });

  it("retries a failed later node page without publishing a partial list", async () => {
    mockNodes.mockResolvedValueOnce({ data: [NODE_A], meta: { page: 1, per_page: 1, total: 2 } })
      .mockRejectedValueOnce(new Error("Could not load remaining nodes"));
    const user = userEvent.setup();
    renderPage();

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Could not load remaining nodes");
    await user.click(screen.getByRole("combobox", { name: "Node" }));
    expect(screen.queryByRole("option", { name: "node-a" })).not.toBeInTheDocument();
    await user.keyboard("{Escape}");
    await user.click(within(alert).getByRole("button", { name: "Retry" }));
    await pickOption(user, "Node", "node-b");
    expect(mockNodes.mock.calls).toEqual([[1], [2], [1]]);
  });

  it("reports a node-list failure and lets the operator retry", async () => {
    mockNodes.mockRejectedValueOnce(new Error("Could not load nodes"));
    const user = userEvent.setup();
    renderPage();

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Could not load nodes");
    await user.click(within(alert).getByRole("button", { name: "Retry" }));
    await pickOption(user, "Node", "node-a");
    expect(mockNodes).toHaveBeenCalledTimes(2);
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it.each([
    ["Findings", mockFindings, FINDING, "No findings", "No findings match these filters."],
    ["Attackers", mockAttackers, ATTACKER, "No attackers", "No attackers in this window."],
    ["Verdicts", mockVerdicts, VERDICT, "No verdicts", "No verdicts recorded yet."],
  ] as const)("keeps Previous available on an empty later %s page", async (tab, mock, item, title, empty) => {
    mock.mockResolvedValueOnce(list([item], 51)).mockResolvedValueOnce(list([], 50));
    const user = userEvent.setup();
    renderPage();
    await user.click(screen.getByRole("tab", { name: tab }));
    await screen.findByText("Page 1 of 2, 51 total");
    await user.click(screen.getByRole("button", { name: "Next" }));
    await screen.findByText(empty);
    expect(screen.getByRole("heading", { name: title })).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "Previous" }));
    await waitFor(() => expect(lastCall(mock)[0]).toMatchObject({ offset: 0 }));
    await screen.findByText("Page 1 of 1, 1 total");
  });

  it("offers findings, attackers, blocked IPs and verdicts as tabs", async () => {
    renderPage();
    for (const name of ["Findings", "Attackers", "Blocked IPs", "Verdicts"]) {
      expect(screen.getByRole("tab", { name })).toBeInTheDocument();
    }
    expect(screen.getByRole("tab", { name: "Findings" })).toHaveAttribute("aria-selected", "true");
    expect(await screen.findByRole("button", { name: FINDING.message })).toBeInTheDocument();
  });

  describe("Findings", () => {
    it("lists findings with node, check, severity, attacker, account and count", async () => {
      renderPage();
      const message = await screen.findByRole("button", { name: FINDING.message });
      const row = message.closest("tr")!;
      expect(within(row).getByText("a.example.com")).toBeInTheDocument();
      expect(within(row).getByText("wp_login_bruteforce")).toBeInTheDocument();
      expect(within(row).getByText("Critical")).toHaveAttribute("data-variant", "destructive");
      expect(within(row).getByText("203.0.113.7")).toBeInTheDocument();
      expect(within(row).getByText("alice")).toBeInTheDocument();
      expect(within(row).getByText("3")).toBeInTheDocument();
      expect(mockFindings.mock.calls[0][0]).toEqual({ limit: 50, offset: 0 });
    });

    it("keeps the lowest severity neutral so it is not read as High", async () => {
      mockFindings.mockResolvedValue(list([{ ...FINDING, severity: 0 }]));
      renderPage();

      const row = (await screen.findByRole("button", { name: FINDING.message })).closest("tr")!;
      expect(within(row).getByText("Warning")).toHaveAttribute("data-variant", "outline");
    });

    it("sends the node, severity, check, attacker and since filters", async () => {
      const user = userEvent.setup();
      renderPage();
      await screen.findByRole("button", { name: FINDING.message });

      await pickOption(user, "Node", "node-b");
      await pickOption(user, "Minimum severity", "Critical only");
      await user.type(screen.getByLabelText("Check"), "ssh_bruteforce");
      await user.type(screen.getByLabelText("Attacker"), "192.0.2.0/24");
      fireEvent.change(screen.getByLabelText("Seen since"), { target: { value: "2026-10-14T10:00" } });
      await user.click(screen.getByRole("button", { name: "Apply" }));

      await waitFor(() =>
        expect(lastCall(mockFindings)[0]).toEqual({
          node_id: NODE_B.id,
          min_severity: 2,
          check: "ssh_bruteforce",
          attacker: "192.0.2.0/24",
          since: new Date("2026-10-14T10:00").toISOString(),
          limit: 50,
          offset: 0,
        }),
      );
      expect(await screen.findByRole("button", { name: FINDING.message })).toBeInTheDocument();
    });

    it("applies the filters when Enter is pressed in a field", async () => {
      const user = userEvent.setup();
      renderPage();
      await screen.findByRole("button", { name: FINDING.message });

      await user.type(screen.getByLabelText("Attacker"), "192.0.2.9{Enter}");

      await waitFor(() => expect(lastCall(mockFindings)[0]).toMatchObject({ attacker: "192.0.2.9" }));
    });

    it("clears typed filters without applying them", async () => {
      const user = userEvent.setup();
      renderPage();
      await screen.findByRole("button", { name: FINDING.message });

      await user.type(screen.getByLabelText("Attacker"), "192.0.2.9");
      await user.click(screen.getByRole("button", { name: "Clear" }));

      await waitFor(() => expect(screen.getByLabelText("Attacker")).toHaveValue(""));
      expect(mockFindings.mock.calls.every(([params]) => params.attacker === undefined)).toBe(true);
    });

    it("filters by an attacker when it is clicked", async () => {
      const user = userEvent.setup();
      renderPage();
      await user.click(await screen.findByRole("button", { name: "Show findings from 203.0.113.7" }));

      await waitFor(() => expect(lastCall(mockFindings)[0]).toMatchObject({ attacker: "203.0.113.7" }));
      expect(screen.getByLabelText("Attacker")).toHaveValue("203.0.113.7");
      expect(await screen.findByRole("button", { name: FINDING.message })).toBeInTheDocument();
    });

    it("filters by an account when it is clicked and clears it again", async () => {
      const user = userEvent.setup();
      renderPage();
      await user.click(await screen.findByRole("button", { name: "Show findings for account alice" }));

      await waitFor(() => expect(lastCall(mockFindings)[0]).toMatchObject({ account_id: FINDING.account_id }));

      await user.type(screen.getByLabelText("Check"), "ssh");
      await user.click(await screen.findByRole("button", { name: "Clear account filter" }));
      await waitFor(() => expect(lastCall(mockFindings)[0].account_id).toBeUndefined());
      expect(lastCall(mockFindings)[0].check).toBeUndefined();
      expect(await screen.findByRole("button", { name: FINDING.message })).toBeInTheDocument();
    });

    it("opens a finding's details with the payload pretty-printed", async () => {
      const user = userEvent.setup();
      renderPage();
      await user.click(await screen.findByRole("button", { name: FINDING.message }));

      const dialog = await screen.findByRole("dialog");
      expect(within(dialog).getByText("42 failed logins in 60s")).toBeInTheDocument();
      expect(within(dialog).getByText("shop.example.com")).toBeInTheDocument();
      expect(dialog.querySelector("pre[data-payload]")?.textContent).toBe(
        JSON.stringify(FINDING.payload, null, 2),
      );
      expect(within(dialog).getAllByText(formatDateTime(FINDING.occurred_at, true))).toHaveLength(3);
    });

    it("shows the page loader until the findings arrive", async () => {
      mockFindings.mockReturnValue(new Promise(() => {}));
      renderPage();

      expect(await screen.findByRole("status")).toHaveTextContent("Loading...");
      expect(screen.queryByText("No findings match these filters.")).not.toBeInTheDocument();
    });

    it("pages through findings", async () => {
      mockFindings.mockResolvedValue(list([FINDING], 120));
      const user = userEvent.setup();
      renderPage();
      expect(await screen.findByText("Page 1 of 3, 120 total")).toBeInTheDocument();

      await user.click(screen.getByRole("button", { name: "Next" }));
      await waitFor(() => expect(lastCall(mockFindings)[0]).toMatchObject({ offset: 50 }));
      expect(await screen.findByText("Page 2 of 3, 120 total")).toBeInTheDocument();
    });

    it.each(["Clear", "Apply"])("restarts findings at page one on %s even if filters are unchanged", async (button) => {
      mockFindings.mockResolvedValue(list([FINDING], 120));
      const user = userEvent.setup();
      renderPage();
      await screen.findByText("Page 1 of 3, 120 total");
      await user.click(screen.getByRole("button", { name: "Next" }));
      await screen.findByText("Page 2 of 3, 120 total");

      await user.click(screen.getByRole("button", { name: button }));
      expect(lastCall(mockFindings)[0]).toMatchObject({ offset: 0 });
      expect(await screen.findByText("Page 1 of 3, 120 total")).toBeInTheDocument();
    });

    it("does not show the previous page or allow skipping pages while loading", async () => {
      let answer!: (value: ReturnType<typeof list<typeof FINDING>>) => void;
      mockFindings.mockResolvedValueOnce(list([FINDING], 120)).mockReturnValueOnce(
        new Promise((resolve) => { answer = resolve; }),
      );
      const user = userEvent.setup();
      renderPage();
      await screen.findByText("Page 1 of 3, 120 total");
      await user.click(screen.getByRole("button", { name: "Next" }));

      expect(screen.queryByRole("button", { name: FINDING.message })).not.toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Next" })).toBeDisabled();
      await act(async () => answer(list([FINDING], 120)));
      expect(await screen.findByText("Page 2 of 3, 120 total")).toBeInTheDocument();
    });

    it("says when no finding matches", async () => {
      mockFindings.mockResolvedValue(list([]));
      renderPage();
      expect(await screen.findByText("No findings match these filters.")).toBeInTheDocument();
    });

    it("shows a load error and retries", async () => {
      mockFindings.mockRejectedValueOnce(new Error("Could not load security findings"));
      const user = userEvent.setup();
      renderPage();

      expect(await screen.findByRole("alert")).toHaveTextContent("Could not load security findings");
      expect(screen.queryByText("Page 1 of 1, 0 total")).not.toBeInTheDocument();
      await user.click(screen.getByRole("button", { name: "Retry" }));
      expect(await screen.findByRole("button", { name: FINDING.message })).toBeInTheDocument();
    });
  });

  describe("Relative times", () => {
    afterEach(async () => {
      await i18n.changeLanguage("en");
    });

    it.each([
      { language: "en", expected: "5 minutes ago" },
      { language: "ro", expected: "acum 5 minute" },
    ])("reads in $language", async ({ language, expected }) => {
      await i18n.changeLanguage(language);
      const seen = new Date(Date.now() - 5 * 60_000 - 2_000).toISOString();
      mockFindings.mockResolvedValue(list([{ ...FINDING, last_seen_at: seen }]));
      renderPage();

      expect(await screen.findByText(expected)).toHaveAttribute("title", formatDateTime(seen, true));
    });

    it("translates the page into Romanian", async () => {
      await i18n.changeLanguage("ro");
      renderPage();

      await screen.findByRole("button", { name: FINDING.message });
      expect(screen.getByRole("tab", { name: "Constatări" })).toBeInTheDocument();
      expect(screen.getByRole("columnheader", { name: "Văzut ultima dată" })).toBeInTheDocument();
      expect(screen.getByText("Critică")).toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Aplicați" })).toBeInTheDocument();
      expect(rawKeys(["a.example.com"])).toEqual([]);
    });
  });

  describe("Attackers", () => {
    it("lists the last 24 hours by default", async () => {
      const user = userEvent.setup();
      renderPage();
      await user.click(screen.getByRole("tab", { name: "Attackers" }));

      const cell = await screen.findByRole("button", { name: "Show findings from 198.51.100.4" });
      const row = cell.closest("tr")!;
      expect(within(row).getByText("High")).toHaveAttribute("data-variant", "warning");
      expect(within(row).getByText("17")).toBeInTheDocument();
      expect(within(row).getByText("mail_bruteforce, ssh_bruteforce")).toBeInTheDocument();

      const since = Date.parse(mockAttackers.mock.calls[0][0].since);
      expect(Math.abs(Date.now() - 24 * 3600_000 - since)).toBeLessThan(60_000);
    });

    it("shows the exact first and last time an attacker was seen on hover", async () => {
      const user = userEvent.setup();
      renderPage();
      await user.click(screen.getByRole("tab", { name: "Attackers" }));

      const row = (await screen.findByRole("button", { name: "Show findings from 198.51.100.4" })).closest("tr")!;
      expect(within(row).getByTitle(formatDateTime(ATTACKER.first_seen, true))).toBeInTheDocument();
      expect(within(row).getByTitle(formatDateTime(ATTACKER.last_seen, true))).toBeInTheDocument();
    });

    it("changes the window", async () => {
      const user = userEvent.setup();
      renderPage();
      await user.click(screen.getByRole("tab", { name: "Attackers" }));
      await screen.findByRole("button", { name: "Show findings from 198.51.100.4" });

      await pickOption(user, "Window", "Last 7 days");
      await waitFor(() => {
        const since = Date.parse(lastCall(mockAttackers)[0].since);
        expect(Math.abs(Date.now() - 7 * 24 * 3600_000 - since)).toBeLessThan(60_000);
      });
    });

    it("opens the findings of an attacker", async () => {
      const user = userEvent.setup();
      renderPage();
      await user.click(screen.getByRole("tab", { name: "Attackers" }));
      await user.click(await screen.findByRole("button", { name: "Show findings from 198.51.100.4" }));

      await waitFor(() =>
        expect(screen.getByRole("tab", { name: "Findings" })).toHaveAttribute("aria-selected", "true"),
      );
      await waitFor(() => expect(lastCall(mockFindings)[0]).toMatchObject({ attacker: "198.51.100.4" }));
      expect(await screen.findByRole("button", { name: FINDING.message })).toBeInTheDocument();
    });

    it("says when the window has no attackers", async () => {
      mockAttackers.mockResolvedValue(list([]));
      const user = userEvent.setup();
      renderPage();
      await user.click(screen.getByRole("tab", { name: "Attackers" }));
      expect(await screen.findByText("No attackers in this window.")).toBeInTheDocument();
    });
  });

  describe("Blocked IPs", () => {
    async function openNode(user: ReturnType<typeof userEvent.setup>) {
      renderPage();
      await user.click(screen.getByRole("tab", { name: "Blocked IPs" }));
      await pickOption(user, "Node", "node-a");
    }

    it("waits for a node before calling one", async () => {
      const user = userEvent.setup();
      renderPage();
      await user.click(screen.getByRole("tab", { name: "Blocked IPs" }));
      expect(await screen.findByText("Choose a node to see its CSM blocks.")).toBeInTheDocument();
      expect(screen.getByRole("heading", { name: "No node chosen" })).toBeInTheDocument();
      expect(mockBlocks).not.toHaveBeenCalled();
    });

    it("shows the page loader until the blocks arrive", async () => {
      mockBlocks.mockReturnValue(new Promise(() => {}));
      const user = userEvent.setup();
      await openNode(user);

      expect(await screen.findByRole("status")).toHaveTextContent("Loading...");
      expect(screen.queryByText("No active blocks on this node.")).not.toBeInTheDocument();
    });

    it("shows the shared empty state for a node without blocks", async () => {
      mockBlocks.mockResolvedValue({ data: { firewall_enabled: true, blocks: [] } });
      const user = userEvent.setup();
      await openNode(user);

      expect(await screen.findByRole("heading", { name: "No blocks" })).toBeInTheDocument();
      expect(screen.getByText("No active blocks on this node.")).toBeInTheDocument();
    });

    it("lists a node's blocks and warns when its firewall is off", async () => {
      const user = userEvent.setup();
      await openNode(user);

      expect(
        await screen.findByText("CSM firewall is off on this node. Blocks are recorded but not enforced."),
      ).toBeInTheDocument();
      expect(mockBlocks).toHaveBeenCalledWith(NODE_A.id);

      const subnetRow = screen.getByText("203.0.113.0/24").closest("tr")!;
      expect(within(subnetRow).getByText("Subnet")).toBeInTheDocument();
      expect(within(subnetRow).getByText("Permanent")).toBeInTheDocument();
      const addressRow = screen.getByText("203.0.113.7").closest("tr")!;
      expect(within(addressRow).getByText("Address")).toBeInTheDocument();
      expect(within(addressRow).getByText(formatDateTime(ADDRESS_BLOCK.blocked_at))).toBeInTheDocument();
      expect(within(addressRow).getByText(formatDateTime(ADDRESS_BLOCK.expires_at))).toBeInTheDocument();
    });

    it("does not warn when the firewall is on", async () => {
      mockBlocks.mockResolvedValue({ data: { firewall_enabled: true, blocks: [ADDRESS_BLOCK] } });
      const user = userEvent.setup();
      await openNode(user);

      expect(await screen.findByText("CSM firewall is on. Blocks are enforced.")).toBeInTheDocument();
      expect(screen.queryByText(/Blocks are recorded but not enforced/)).not.toBeInTheDocument();
    });

    it("filters blocks by text", async () => {
      const user = userEvent.setup();
      await openNode(user);
      await screen.findByText("203.0.113.0/24");

      await user.type(screen.getByLabelText("Filter blocks"), "subnet_spray");
      expect(screen.getByText("203.0.113.0/24")).toBeInTheDocument();
      expect(screen.queryByText("203.0.113.7")).not.toBeInTheDocument();
    });

    it("lists every covering block before an unban and warns about the subnet", async () => {
      mockCheck.mockResolvedValue({ data: { ip: "203.0.113.7", covering: [ADDRESS_BLOCK, SUBNET_BLOCK] } });
      mockUnban.mockResolvedValue({ data: { ip: "203.0.113.7", removed: [ADDRESS_BLOCK, SUBNET_BLOCK] } });
      const user = userEvent.setup();
      await openNode(user);

      await user.click(await screen.findByRole("button", { name: "Unban 203.0.113.7" }));
      expect(mockCheck).toHaveBeenCalledWith(NODE_A.id, "203.0.113.7");

      const dialog = await screen.findByRole("alertdialog");
      expect(dialog).toHaveTextContent("These blocks on node-a cover 203.0.113.7. All of them will be lifted.");
      expect(within(dialog).getByText("203.0.113.0/24")).toBeInTheDocument();
      expect(within(dialog).getByText("203.0.113.7")).toBeInTheDocument();
      expect(dialog).toHaveTextContent(
        "203.0.113.0/24 is a subnet block. Lifting 203.0.113.7 also lifts that whole subnet for every address in it.",
      );
      expect(mockUnban).not.toHaveBeenCalled();

      await user.click(within(dialog).getByRole("button", { name: "Unban" }));
      expect(mockUnban).toHaveBeenCalledWith(NODE_A.id, "203.0.113.7");
      expect(await screen.findByRole("status")).toHaveTextContent(
        "Lifted for 203.0.113.7: 203.0.113.7, 203.0.113.0/24",
      );
      await waitFor(() => expect(mockBlocks).toHaveBeenCalledTimes(2));
      expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument();
    });

    it("holds the node picker while a check runs, so the unban goes to the node checked", async () => {
      let answer: (v: unknown) => void = () => {};
      mockCheck.mockReturnValue(new Promise((resolve) => { answer = resolve; }));
      const user = userEvent.setup();
      await openNode(user);

      await user.click(await screen.findByRole("button", { name: "Unban 203.0.113.7" }));
      expect(screen.getByRole("combobox", { name: "Node" })).toBeDisabled();

      answer({ data: { ip: "203.0.113.7", covering: [] } });
      await waitFor(() => expect(screen.getByRole("combobox", { name: "Node" })).toBeEnabled());
    });

    it("unbans a subnet row through its network address", async () => {
      mockCheck.mockResolvedValue({ data: { ip: "203.0.113.0", covering: [SUBNET_BLOCK] } });
      const user = userEvent.setup();
      await openNode(user);

      await user.click(await screen.findByRole("button", { name: "Unban 203.0.113.0/24" }));
      expect(mockCheck).toHaveBeenCalledWith(NODE_A.id, "203.0.113.0");
      expect(await screen.findByRole("alertdialog")).toHaveTextContent("is a subnet block");
    });

    it("unbans a typed address and leaves out the subnet warning when none applies", async () => {
      const block = { ...ADDRESS_BLOCK, address: "198.51.100.9" };
      mockCheck.mockResolvedValue({ data: { ip: "198.51.100.9", covering: [block] } });
      const user = userEvent.setup();
      await openNode(user);
      await screen.findByText("203.0.113.0/24");

      await user.type(screen.getByLabelText("Unban an address"), " 198.51.100.9 ");
      await user.click(screen.getByRole("button", { name: "Unban" }));
      expect(mockCheck).toHaveBeenCalledWith(NODE_A.id, "198.51.100.9");

      const dialog = await screen.findByRole("alertdialog");
      expect(dialog).not.toHaveTextContent("subnet block");
      await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
      expect(mockUnban).not.toHaveBeenCalled();
    });

    it("says when no block covers the address", async () => {
      mockCheck.mockResolvedValue({ data: { ip: "198.51.100.9", covering: [] } });
      const user = userEvent.setup();
      await openNode(user);
      await screen.findByText("203.0.113.0/24");

      await user.type(screen.getByLabelText("Unban an address"), "198.51.100.9");
      await user.click(screen.getByRole("button", { name: "Unban" }));

      expect(await screen.findByRole("status")).toHaveTextContent("No block on this node covers 198.51.100.9.");
      expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument();
    });

    it("keeps the dialog open and reports a failed unban", async () => {
      mockCheck.mockResolvedValue({ data: { ip: "203.0.113.7", covering: [ADDRESS_BLOCK] } });
      mockUnban.mockRejectedValue(new ApiError("CSM call failed: deadline exceeded", "csm_rpc_failed", 502));
      const user = userEvent.setup();
      await openNode(user);

      await user.click(await screen.findByRole("button", { name: "Unban 203.0.113.7" }));
      const dialog = await screen.findByRole("alertdialog");
      await user.click(within(dialog).getByRole("button", { name: "Unban" }));

      await waitFor(() => expect(mockToastError).toHaveBeenCalledWith("CSM call failed: deadline exceeded"));
      expect(screen.getByRole("alertdialog")).toBeInTheDocument();
    });

    it("requires confirmation of a new covering subnet before retrying an unban", async () => {
      mockCheck.mockResolvedValue({ data: { ip: "203.0.113.7", covering: [ADDRESS_BLOCK] } });
      mockUnban.mockRejectedValueOnce(new Error("Request timed out"))
        .mockResolvedValue({ data: { ip: "203.0.113.7", removed: [ADDRESS_BLOCK, SUBNET_BLOCK] } });
      const user = userEvent.setup();
      await openNode(user);
      await user.click(await screen.findByRole("button", { name: "Unban 203.0.113.7" }));
      const dialog = await screen.findByRole("alertdialog");
      await user.click(within(dialog).getByRole("button", { name: "Unban" }));
      await waitFor(() => expect(mockToastError).toHaveBeenCalledWith("Request timed out"));

      mockCheck.mockResolvedValue({ data: { ip: "203.0.113.7", covering: [ADDRESS_BLOCK, SUBNET_BLOCK] } });
      await user.click(within(dialog).getByRole("button", { name: "Unban" }));
      await waitFor(() => expect(dialog).toHaveTextContent("203.0.113.0/24 is a subnet block"));
      expect(mockUnban).toHaveBeenCalledTimes(1);

      await user.click(within(dialog).getByRole("button", { name: "Unban" }));
      await waitFor(() => expect(mockUnban).toHaveBeenCalledTimes(2));
      expect(mockCheck).toHaveBeenCalledTimes(4);
      expect(await screen.findByRole("status")).toHaveTextContent("Lifted for 203.0.113.7");
    });

    it("does not unban if the confirmation check fails", async () => {
      mockCheck.mockResolvedValueOnce({ data: { ip: "203.0.113.7", covering: [ADDRESS_BLOCK] } })
        .mockRejectedValueOnce(new Error("Check failed"));
      const user = userEvent.setup();
      await openNode(user);
      await user.click(await screen.findByRole("button", { name: "Unban 203.0.113.7" }));
      const dialog = await screen.findByRole("alertdialog");
      await user.click(within(dialog).getByRole("button", { name: "Unban" }));

      await waitFor(() => expect(mockToastError).toHaveBeenCalledWith("Check failed"));
      expect(mockUnban).not.toHaveBeenCalled();
      expect(dialog).toBeInTheDocument();
    });

    it("closes the confirmation without unbanning when the blocks have expired", async () => {
      mockCheck.mockResolvedValueOnce({ data: { ip: "203.0.113.7", covering: [ADDRESS_BLOCK] } })
        .mockResolvedValueOnce({ data: { ip: "203.0.113.7", covering: [] } });
      const user = userEvent.setup();
      await openNode(user);
      await user.click(await screen.findByRole("button", { name: "Unban 203.0.113.7" }));
      const dialog = await screen.findByRole("alertdialog");
      await user.click(within(dialog).getByRole("button", { name: "Unban" }));

      expect(await screen.findByRole("status")).toHaveTextContent("No block on this node covers 203.0.113.7.");
      expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument();
      expect(mockUnban).not.toHaveBeenCalled();
      await waitFor(() => expect(mockBlocks).toHaveBeenCalledTimes(2));
    });

    it("says when CSM is not enabled on the node", async () => {
      mockBlocks.mockRejectedValue(new ApiError("CSM is not enabled on this node", "csm_not_enabled", 409));
      const user = userEvent.setup();
      await openNode(user);

      expect(await screen.findByRole("alert")).toHaveTextContent("CSM is not enabled on this node.");
      expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
    });

    it("offers a retry when CSM is unavailable", async () => {
      mockBlocks.mockRejectedValueOnce(new ApiError("CSM on this node is unavailable", "csm_unavailable", 503));
      const user = userEvent.setup();
      await openNode(user);

      expect(await screen.findByRole("alert")).toHaveTextContent("CSM on this node did not answer.");
      await user.click(screen.getByRole("button", { name: "Retry" }));
      expect(await screen.findByText("203.0.113.0/24")).toBeInTheDocument();
    });

    it("shows other errors as the panel reports them", async () => {
      mockBlocks.mockRejectedValue(new ApiError("CSM call failed: boom", "csm_rpc_failed", 502));
      const user = userEvent.setup();
      await openNode(user);

      expect(await screen.findByRole("alert")).toHaveTextContent("CSM call failed: boom");
    });
  });

  describe("Verdicts", () => {
    it("waits for a fresh response when returning to a previous node filter", async () => {
      let answerB!: (value: ReturnType<typeof list<typeof VERDICT>>) => void;
      let answerAny!: (value: ReturnType<typeof list<typeof VERDICT>>) => void;
      mockVerdicts.mockResolvedValueOnce(list([VERDICT]))
        .mockReturnValueOnce(new Promise((resolve) => { answerB = resolve; }))
        .mockReturnValueOnce(new Promise((resolve) => { answerAny = resolve; }));
      const user = userEvent.setup();
      renderPage();
      await user.click(screen.getByRole("tab", { name: "Verdicts" }));
      await screen.findByText("192.0.2.10");
      await pickOption(user, "Node", "node-b");
      await pickOption(user, "Node", "Any node");

      expect(screen.queryByText("192.0.2.10")).not.toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Next" })).toBeDisabled();
      const fresh = { ...VERDICT, ip: "192.0.2.11" };
      await act(async () => answerAny(list([fresh])));
      await screen.findByText(fresh.ip);
      await act(async () => answerB(list([{ ...VERDICT, ip: "192.0.2.12" }])));
      expect(screen.getByText(fresh.ip)).toBeInTheDocument();
      expect(screen.queryByText("192.0.2.12")).not.toBeInTheDocument();
    });

    it("does not keep the previous node's verdicts after a filter request fails", async () => {
      mockVerdicts.mockResolvedValueOnce(list([VERDICT]))
        .mockRejectedValueOnce(new Error("Could not load verdicts"));
      const user = userEvent.setup();
      renderPage();
      await user.click(screen.getByRole("tab", { name: "Verdicts" }));
      await screen.findByText("192.0.2.10");
      await pickOption(user, "Node", "node-b");

      expect(await screen.findByRole("alert")).toHaveTextContent("Could not load verdicts");
      expect(screen.queryByText("192.0.2.10")).not.toBeInTheDocument();
      expect(screen.queryByText("a.example.com")).not.toBeInTheDocument();
    });

    it("lists verdicts with the node, address, verdict, reason, note and source", async () => {
      const user = userEvent.setup();
      renderPage();
      await user.click(screen.getByRole("tab", { name: "Verdicts" }));

      const row = (await screen.findByText("192.0.2.10")).closest("tr")!;
      expect(within(row).getByText("a.example.com")).toBeInTheDocument();
      expect(within(row).getByText("Block")).toHaveAttribute("data-variant", "destructive");
      expect(within(row).getByText("ssh_bruteforce")).toBeInTheDocument();
      expect(within(row).getByText("not a fleet node")).toBeInTheDocument();
      expect(within(row).getByText("auto_response")).toBeInTheDocument();
      expect(within(row).getByTitle(formatDateTime(VERDICT.created_at, true))).toBeInTheDocument();
      expect(mockVerdicts.mock.calls[0][0]).toEqual({ limit: 50, offset: 0 });
    });

    it("shows an allow verdict in the colour of a good state", async () => {
      mockVerdicts.mockResolvedValue(list([{ ...VERDICT, verdict: "allow" }]));
      const user = userEvent.setup();
      renderPage();
      await user.click(screen.getByRole("tab", { name: "Verdicts" }));

      const row = (await screen.findByText("192.0.2.10")).closest("tr")!;
      expect(within(row).getByText("Allow")).toHaveAttribute("data-variant", "default");
    });

    it("filters by node and pages", async () => {
      mockVerdicts.mockResolvedValue(list([VERDICT], 75));
      const user = userEvent.setup();
      renderPage();
      await user.click(screen.getByRole("tab", { name: "Verdicts" }));
      await screen.findByText("192.0.2.10");

      await pickOption(user, "Node", "node-a");
      await waitFor(() => expect(lastCall(mockVerdicts)[0]).toEqual({ node_id: NODE_A.id, limit: 50, offset: 0 }));

      await user.click(await screen.findByRole("button", { name: "Next" }));
      await waitFor(() => expect(lastCall(mockVerdicts)[0]).toEqual({ node_id: NODE_A.id, limit: 50, offset: 50 }));
    });

    it("says when there are no verdicts", async () => {
      mockVerdicts.mockResolvedValue(list([]));
      const user = userEvent.setup();
      renderPage();
      await user.click(screen.getByRole("tab", { name: "Verdicts" }));
      expect(await screen.findByText("No verdicts recorded yet.")).toBeInTheDocument();
    });
  });

  it("has Romanian text for every English string of this page", () => {
    const ro = i18n.getResourceBundle("ro", "translation");
    const missing = Object.keys(i18n.getResourceBundle("en", "translation"))
      .filter((key) => key.startsWith("security.") && !(key in ro));
    expect(missing).toEqual([]);
  });
});
