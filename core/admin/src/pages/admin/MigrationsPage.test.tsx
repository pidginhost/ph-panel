/**
 * MigrationsPage tests.
 *
 * Two kinds of migration used to sit next to each other in the sidebar under
 * names a word apart, which is exactly where an operator stops to work out
 * which one they want. They are one page now, so what matters is that each
 * still has its own deep link and that arriving by either one selects the
 * matching tab rather than always opening the first.
 */

import { describe, expect, it, vi, beforeEach } from "vitest";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, Route, Routes, useLocation } from "react-router";
import i18n from "@phpanel/core-shared/i18n";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";

const { mockCpanelList, mockCpanelGet, mockAccountList, mockNodes, mockPlans, mockResellers } = vi.hoisted(() => ({
  mockCpanelList: vi.fn(),
  mockCpanelGet: vi.fn(),
  mockAccountList: vi.fn(),
  mockNodes: vi.fn(),
  mockPlans: vi.fn(),
  mockResellers: vi.fn(),
}));

vi.mock("../../lib/api/admin", () => ({
  cpanelMigrations: {
    list: mockCpanelList,
    get: mockCpanelGet,
    plan: vi.fn(),
    probe: vi.fn(),
    create: vi.fn(),
    apply: vi.fn(),
    cancel: vi.fn(),
    credentials: vi.fn(),
    remove: vi.fn(),
    archiveOffset: vi.fn(),
    uploadArchiveRange: vi.fn(),
  },
  accountMigrations: { list: mockAccountList },
  nodes: { list: mockNodes },
  plans: { list: mockPlans },
  resellers: { list: mockResellers },
}));

import { MigrationsPage } from "./MigrationsPage";

beforeEach(() => {
  mockCpanelList.mockReset().mockResolvedValue([]);
  mockCpanelGet.mockReset().mockReturnValue(new Promise(() => {}));
  mockAccountList.mockReset().mockResolvedValue({ data: [] });
  mockNodes.mockReset().mockResolvedValue({ data: [] });
  mockPlans.mockReset().mockResolvedValue({ data: [] });
  mockResellers.mockReset().mockResolvedValue({ data: [] });
});

function Address() {
  const { pathname, search } = useLocation();
  return <output data-testid="address">{pathname + search}</output>;
}

function renderAt(path: string) {
  return render(
    <MemoryRouter initialEntries={[path]}>
      <Address />
      <Routes>
        <Route path="/migrations" element={<MigrationsPage />} />
        <Route path="/account-migrations" element={<MigrationsPage />} />
        <Route path="/cpanel-migrations" element={<MigrationsPage />} />
      </Routes>
    </MemoryRouter>,
  );
}

describe("MigrationsPage", () => {
  it("offers both kinds of migration from one place", async () => {
    renderAt("/migrations");
    expect(screen.getByRole("tab", { name: /between nodes/i })).toBeInTheDocument();
    expect(screen.getByRole("tab", { name: /from cpanel/i })).toBeInTheDocument();
  });

  it("opens on node-to-node migrations by default", async () => {
    renderAt("/migrations");
    await waitFor(() => {
      expect(screen.getByRole("tab", { name: /between nodes/i })).toHaveAttribute(
        "aria-selected",
        "true",
      );
    });
  });

  it("does not load the node-to-node list while the cPanel tab is open", async () => {
    renderAt("/cpanel-migrations");
    await waitFor(() => expect(mockCpanelList).toHaveBeenCalled());
    expect(mockAccountList).not.toHaveBeenCalled();
  });

  it("selects the cPanel tab when arriving on its own link", async () => {
    // The two used to be separate routes. A bookmark or a link in the docs
    // must land on the thing it named, not on whichever tab happens to be
    // first.
    renderAt("/cpanel-migrations");
    await waitFor(() => {
      expect(screen.getByRole("tab", { name: /from cpanel/i })).toHaveAttribute(
        "aria-selected",
        "true",
      );
    });
  });

  it("selects the node tab when arriving on the old account-migrations link", async () => {
    renderAt("/account-migrations");
    await waitFor(() => {
      expect(screen.getByRole("tab", { name: /between nodes/i })).toHaveAttribute(
        "aria-selected",
        "true",
      );
    });
  });

  it("does not load the other tab's data until it is opened", async () => {
    // Both tabs poll their own listing. Mounting the pair on every visit would
    // double the request count for a page most operators open to look at one.
    renderAt("/migrations");
    await waitFor(() => expect(mockAccountList).toHaveBeenCalled());
    expect(mockCpanelList).not.toHaveBeenCalled();

    await userEvent.setup().click(screen.getByRole("tab", { name: /from cpanel/i }));
    await waitFor(() => expect(mockCpanelList).toHaveBeenCalled());
  });

  it("puts the chosen tab in the address, so it can be linked and Back returns", async () => {
    const user = userEvent.setup();
    renderAt("/migrations");

    await user.click(screen.getByRole("tab", { name: /from cpanel/i }));
    expect(screen.getByTestId("address")).toHaveTextContent(/^\/cpanel-migrations$/);
    expect(screen.getByRole("tab", { name: /from cpanel/i })).toHaveAttribute("aria-selected", "true");

    await user.click(screen.getByRole("tab", { name: /between nodes/i }));
    expect(screen.getByTestId("address")).toHaveTextContent(/^\/migrations$/);
    expect(screen.getByRole("tab", { name: /between nodes/i })).toHaveAttribute("aria-selected", "true");
  });

  it("opens the cPanel tab for a link to one of its jobs", async () => {
    renderAt("/migrations?job=j1");

    expect(screen.getByRole("tab", { name: /from cpanel/i })).toHaveAttribute("aria-selected", "true");
    expect(mockAccountList).not.toHaveBeenCalled();
  });

  it("names the tabs in Romanian", async () => {
    await i18n.changeLanguage("ro");
    try {
      renderAt("/migrations");
      expect(screen.getByRole("tab", { name: "Între noduri" })).toBeInTheDocument();
      expect(screen.getByRole("tab", { name: "Din cPanel" })).toBeInTheDocument();
      expect(await screen.findByRole("heading", { name: "Nicio migrare de cont" })).toBeInTheDocument();
      expect(screen.getByText(/folosiți Mutați pe alt nod din pagina Conturi/)).toBeInTheDocument();
      expect(rawKeys()).toEqual([]);
    } finally {
      await i18n.changeLanguage("en");
    }
  });
});
