import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import i18n from "@phpanel/core-shared/i18n";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";

const { mockList, mockGet } = vi.hoisted(() => ({
  mockList: vi.fn(),
  mockGet: vi.fn(),
}));

vi.mock("../../lib/api/admin", () => ({
  dbClusters: {
    list: mockList,
    get: mockGet,
  },
}));

import { DbClustersPage } from "./DbClustersPage";

describe("DbClustersPage", () => {
  beforeEach(() => {
    mockList.mockReset();
    mockGet.mockReset();
    mockList.mockResolvedValue({ data: [] });
  });

  afterEach(async () => {
    cleanup();
    await i18n.changeLanguage("en");
  });

  it.each([
    {
      language: "en",
      expected:
        "No database clusters configured. Clusters are optional and only used for PostgreSQL high availability. Without a cluster, each account's databases run on the node the account is assigned to.",
    },
    {
      language: "ro",
      expected:
        "Niciun cluster de baze de date configurat. Clusterele sunt opționale și se folosesc doar pentru PostgreSQL cu înaltă disponibilitate. Fără cluster, bazele de date ale fiecărui cont rulează pe nodul atribuit contului.",
    },
  ])("describes node-local fallback in $language", async ({ language, expected }) => {
    await i18n.changeLanguage(language);

    render(<DbClustersPage />);

    expect(await screen.findByText(expected)).toBeInTheDocument();
    expect(mockList).toHaveBeenCalledOnce();
    expect(mockGet).not.toHaveBeenCalled();
  });

  it("shows a failed load with a retry, not the empty state", async () => {
    const user = userEvent.setup();
    mockList.mockRejectedValueOnce(new Error("Request failed (HTTP 502)"));
    render(<DbClustersPage />);

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Request failed (HTTP 502)");
    expect(screen.queryByText(/No database clusters configured/)).not.toBeInTheDocument();

    await user.click(within(alert).getByRole("button", { name: "Retry" }));
    expect(await screen.findByText(/No database clusters configured/)).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("does not claim there are no clusters when one cluster fails to load", async () => {
    mockList.mockResolvedValue({ data: [{ id: "c1", name: "pg-main" }] });
    mockGet.mockRejectedValue(new Error("Request failed (HTTP 500)"));
    render(<DbClustersPage />);

    expect(await screen.findByRole("alert")).toHaveTextContent("Request failed (HTTP 500)");
    expect(screen.queryByText(/No database clusters configured/)).not.toBeInTheDocument();
  });

  function oneCluster(status: string, member: Record<string, unknown>, syncMode = "on") {
    const cluster = { id: "c1", name: "pg-main", engine: "postgresql", endpoint_host: "10.0.0.5", write_port: 5000, sync_mode: syncMode, status };
    mockList.mockResolvedValue({ data: [cluster] });
    mockGet.mockResolvedValue({
      data: { cluster, members: [{ cluster_id: "c1", node_id: "n1", patroni_name: "pg-a", role: "replica", ...member }] },
    });
  }

  it("shows lag and last seen with the shared formats, in the panel language", async () => {
    oneCluster("active", { lag_bytes: 1536, last_seen_at: new Date(Date.now() - 5 * 60_000 - 500).toISOString() });
    const { unmount } = render(<DbClustersPage />);

    const row = (await screen.findByText("pg-a")).closest("tr")!;
    expect(row).toHaveTextContent("1.5 KB");
    expect(row).toHaveTextContent("5 minutes ago");
    unmount();

    await i18n.changeLanguage("ro");
    render(<DbClustersPage />);
    const roRow = (await screen.findByText("pg-a")).closest("tr")!;
    expect(roRow).toHaveTextContent("1,5 KB");
    expect(roRow).toHaveTextContent("acum 5 minute");
    expect(roRow).toHaveTextContent("Replică");
    expect(roRow).toHaveTextContent("Necunoscut");
    expect(screen.getByRole("columnheader", { name: "Decalaj" })).toBeInTheDocument();
    expect(screen.getByText(/· Replicare sincronă$/)).toBeInTheDocument();
    expect(rawKeys()).toEqual([]);
  });

  it.each([
    ["off", "Asynchronous replication"],
    ["on", "Synchronous replication"],
    ["strict", "Strict synchronous replication"],
    ["quorum", "quorum"],
  ])("names the %s replication mode", async (mode, text) => {
    oneCluster("active", {}, mode);
    render(<DbClustersPage />);

    expect(await screen.findByText(new RegExp(`10\\.0\\.0\\.5:5000 · ${text}$`))).toBeInTheDocument();
    expect(screen.queryByText(/sync=/)).not.toBeInTheDocument();
  });

  it("names a cluster status it has no wording for instead of calling it disabled", async () => {
    oneCluster("provisioning", {});
    render(<DbClustersPage />);

    expect(await screen.findByText("Provisioning")).toBeInTheDocument();
    expect(screen.queryByText("Disabled")).not.toBeInTheDocument();
  });

  it("explains a failure that carries no message", async () => {
    mockList.mockRejectedValue("boom");
    render(<DbClustersPage />);

    expect(await screen.findByRole("alert")).toHaveTextContent("Could not load the data. Try again.");
    expect(screen.queryByText(/No database clusters configured/)).not.toBeInTheDocument();
  });
});
