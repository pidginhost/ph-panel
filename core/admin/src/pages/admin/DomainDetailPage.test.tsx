import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, Route, Routes } from "react-router";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { toast } from "sonner";
import i18n from "@phpanel/core-shared/i18n";
import { ApiError, translateError } from "@phpanel/core-shared/lib/api/client";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";

const api = vi.hoisted(() => ({ getDnsZone: vi.fn(), getDnsRecords: vi.fn(), enableDns: vi.fn() }));

vi.mock("../../lib/api/admin", () => ({ domains: api }));
vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }));

import { DomainDetailPage } from "./DomainDetailPage";

function renderPage() {
  return render(
    <MemoryRouter initialEntries={["/domains/d1"]}>
      <Routes>
        <Route path="/domains/:id" element={<DomainDetailPage />} />
      </Routes>
    </MemoryRouter>,
  );
}

describe("DomainDetailPage load failure", () => {
  it("shows the error with a retry instead of claiming there is no zone", async () => {
    api.getDnsZone.mockReset().mockRejectedValueOnce(new Error("Could not look up DNS zone"));
    api.getDnsRecords.mockReset().mockResolvedValue({ data: [] });
    const user = userEvent.setup();
    renderPage();

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Could not look up DNS zone");
    expect(screen.queryByText(/No DNS zone has been created/)).not.toBeInTheDocument();
    expect(screen.queryByText(/No DNS records found/)).not.toBeInTheDocument();
    expect(screen.queryByText("d1")).not.toBeInTheDocument();

    api.getDnsZone.mockResolvedValue({ data: { id: "d1", domain_name: "site.example.test", zone: null, record_count: 0 } });
    await user.click(within(alert).getByRole("button", { name: "Retry" }));

    expect(await screen.findByRole("heading", { name: "site.example.test" })).toBeInTheDocument();
    expect(screen.getByText(/No DNS zone has been created/)).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });
});

describe("DomainDetailPage records", () => {
  it("wraps long record content instead of cutting it off", async () => {
    const dkim = "v=DKIM1; k=rsa; p=" + "MIIBIjANBgkqhkiG9w0BAQEFAAOCAQ8A".repeat(12);
    api.getDnsZone.mockResolvedValue({ data: null });
    api.getDnsRecords.mockResolvedValue({
      data: [{ id: "r1", type: "TXT", name: "default._domainkey", content: dkim, ttl: 3600, priority: 0, comment: "" }],
    });
    renderPage();

    const cell = await screen.findByText(dkim);
    // Table cells do not wrap by default, so both classes are needed.
    expect(cell).toHaveClass("whitespace-normal", "break-all");
    expect(cell).not.toHaveClass("truncate", "whitespace-nowrap");
  });

  it("names the back link", async () => {
    api.getDnsZone.mockResolvedValue({ data: null });
    api.getDnsRecords.mockResolvedValue({ data: [] });
    renderPage();

    expect(await screen.findByRole("link", { name: "Back to domains" })).toHaveAttribute("href", "/domains");
  });
});

describe("DomainDetailPage zone", () => {
  const zone = {
    id: "z1", status: "active", nameservers: ["ns1.example.test"], admin_email: "hostmaster@example.test", serial: 2026010101,
    refresh: 3600, retry: 600, expire: 604800, minimum_ttl: 300, created_at: "2026-01-01T10:00:00Z", updated_at: "2026-01-01T10:00:00Z",
  };

  it("shows the page loader while the zone loads", () => {
    api.getDnsZone.mockReturnValue(new Promise(() => {}));
    api.getDnsRecords.mockResolvedValue({ data: [] });
    renderPage();

    expect(within(screen.getByRole("status")).getByText("Loading...")).toHaveClass("sr-only");
  });

  it("writes its headings in sentence case", async () => {
    api.getDnsZone.mockResolvedValue({ data: { id: "d1", domain_name: "site.example.test", zone, record_count: 0 } });
    api.getDnsRecords.mockResolvedValue({ data: [] });
    renderPage();

    expect(await screen.findByText("DNS zone and records")).toBeInTheDocument();
    for (const label of ["Zone information", "Admin email", "SOA settings", "DNS records"]) {
      expect(screen.getByText(label)).toBeInTheDocument();
    }
  });

  it("shows the zone status in words with the shared colour", async () => {
    api.getDnsZone.mockResolvedValue({ data: { id: "d1", domain_name: "site.example.test", zone, record_count: 0 } });
    api.getDnsRecords.mockResolvedValue({ data: [] });
    renderPage();

    expect(await screen.findByText("Active")).toHaveAttribute("data-variant", "default");
    expect(screen.queryByText("active")).not.toBeInTheDocument();
  });

  it("is fully translated into Romanian", async () => {
    api.getDnsZone.mockResolvedValue({ data: { id: "d1", domain_name: "site.example.test", zone, record_count: 1 } });
    api.getDnsRecords.mockResolvedValue({
      data: [{ id: "r1", type: "A", name: "www", content: "192.0.2.1", ttl: 3600, priority: 0, comment: "" }],
    });
    await i18n.changeLanguage("ro");
    try {
      renderPage();

      expect(await screen.findByText("Reîmprospătare")).toBeInTheDocument();
      expect(screen.getByText("TTL minim")).toBeInTheDocument();
      expect(screen.getByText("Zonă DNS și înregistrări")).toBeInTheDocument();
      expect(screen.getByText("Informații despre zonă")).toBeInTheDocument();
      expect(screen.getByRole("columnheader", { name: "Conținut" })).toBeInTheDocument();
      expect(screen.getByRole("link", { name: "Înapoi la domenii" })).toBeInTheDocument();
      expect(screen.queryByText("Refresh")).not.toBeInTheDocument();
      expect(screen.queryByText("Expire")).not.toBeInTheDocument();
      expect(rawKeys(["site.example.test", "ns1.example.test", "192.0.2.1"])).toEqual([]);
    } finally {
      await i18n.changeLanguage("en");
    }
  });
});

describe("DomainDetailPage missing values", () => {
  it("shows the shared placeholder for a record without a priority or a comment", async () => {
    api.getDnsZone.mockReset().mockResolvedValue({ data: null });
    api.getDnsRecords.mockReset().mockResolvedValue({
      data: [{ id: "r1", type: "A", name: "www", content: "192.0.2.1", ttl: 3600, priority: 0, comment: "" }],
    });
    renderPage();

    const row = (await screen.findByText("192.0.2.1")).closest("tr")!;
    expect(within(row).getAllByText("-")).toHaveLength(2);
    expect(row).not.toHaveTextContent("\u2014");
  });

  it("prints priority 0 of a mail record as 0, not as a missing value", async () => {
    api.getDnsZone.mockReset().mockResolvedValue({ data: null });
    api.getDnsRecords.mockReset().mockResolvedValue({
      data: [{ id: "r1", type: "MX", name: "@", content: "mail.example.test", ttl: 3600, priority: 0, comment: "primary" }],
    });
    renderPage();

    const row = (await screen.findByText("mail.example.test")).closest("tr")!;
    expect(within(row).getByText("0")).toBeInTheDocument();
    expect(within(row).queryByText("-")).not.toBeInTheDocument();
  });
});

describe("DomainDetailPage DNS of a static site", () => {
  const zone = {
    id: "z1", status: "active", nameservers: ["ns1.example.test"], admin_email: "hostmaster@example.test", serial: 2026010101,
    refresh: 3600, retry: 600, expire: 604800, minimum_ttl: 300, created_at: "2026-01-01T10:00:00Z", updated_at: "2026-01-01T10:00:00Z",
  };
  const site = { id: "d1", domain_name: "site.example.test", domain_type: "addon", account_kind: "static", zone: null, record_count: 0 };
  const record = { id: "r1", type: "A", name: "@", content: "192.0.2.1", ttl: 3600, priority: 0, comment: "" };

  beforeEach(() => {
    vi.mocked(toast.success).mockReset();
    api.enableDns.mockReset();
    api.getDnsZone.mockReset().mockResolvedValue({ data: site });
    api.getDnsRecords.mockReset().mockResolvedValue({ data: [] });
  });

  it("turns DNS on once after a confirmation and shows the zone", async () => {
    let answer!: (value: unknown) => void;
    api.enableDns.mockImplementation(() => new Promise((resolve) => { answer = resolve; }));
    const user = userEvent.setup();
    renderPage();

    await user.click(await screen.findByRole("button", { name: "Turn on DNS" }));
    const dialog = screen.getByRole("alertdialog");
    expect(dialog).toHaveTextContent("site.example.test");
    expect(dialog).toHaveTextContent("cannot move to another server while it has the zone");
    expect(api.enableDns).not.toHaveBeenCalled();

    await user.dblClick(within(dialog).getByRole("button", { name: "Turn on DNS" }));
    expect(api.enableDns).toHaveBeenCalledTimes(1);
    expect(api.enableDns).toHaveBeenCalledWith("d1");
    expect(within(dialog).getByRole("button", { name: "Turn on DNS" })).toBeDisabled();

    api.getDnsZone.mockResolvedValue({ data: { ...site, zone, record_count: 1 } });
    api.getDnsRecords.mockResolvedValue({ data: [record] });
    await act(async () => answer({ data: { ...site, zone, record_count: 1 } }));

    expect(await screen.findByText("ns1.example.test")).toBeInTheDocument();
    expect(screen.getByText("192.0.2.1")).toBeInTheDocument();
    expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Turn on DNS" })).not.toBeInTheDocument();
    expect(toast.success).toHaveBeenCalledWith("DNS turned on for site.example.test");
  });

  it("sends nothing when the confirmation is cancelled", async () => {
    const user = userEvent.setup();
    renderPage();
    await user.click(await screen.findByRole("button", { name: "Turn on DNS" }));
    await user.click(within(screen.getByRole("alertdialog")).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(api.enableDns).not.toHaveBeenCalled();
  });

  it("shows why DNS was refused, with the host the server names", async () => {
    // The API client puts the server's detail after the translated code.
    const refusal = `${translateError("dns_setup_required")}: no node address for a name in the zone: ns1.example.test`;
    api.enableDns.mockRejectedValueOnce(new ApiError(refusal, "dns_setup_required", 503));
    const user = userEvent.setup();
    renderPage();
    await user.click(await screen.findByRole("button", { name: "Turn on DNS" }));
    await user.click(within(screen.getByRole("alertdialog")).getByRole("button", { name: "Turn on DNS" }));

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("DNS is not set up on this server yet");
    expect(alert).toHaveTextContent("ns1.example.test");
    expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument();
    expect(toast.success).not.toHaveBeenCalled();

    // A second try starts without the old reason.
    api.enableDns.mockResolvedValueOnce({ data: { ...site, zone } });
    await user.click(screen.getByRole("button", { name: "Turn on DNS" }));
    await user.click(within(screen.getByRole("alertdialog")).getByRole("button", { name: "Turn on DNS" }));
    await waitFor(() => expect(toast.success).toHaveBeenCalled());
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("completes the zone a static site already has", async () => {
    api.getDnsZone.mockResolvedValue({ data: { ...site, zone, record_count: 1 } });
    api.getDnsRecords.mockResolvedValue({ data: [record] });
    const conflict = `${translateError("nameserver_record_conflict")}: ns2.example.test`;
    api.enableDns.mockRejectedValueOnce(new ApiError(conflict, "nameserver_record_conflict", 409))
      .mockResolvedValue({ data: { ...site, zone, record_count: 2 } });
    const user = userEvent.setup();
    renderPage();

    const button = await screen.findByRole("button", { name: "Complete the zone" });
    expect(button).toHaveAccessibleDescription(/Adds the missing addresses of the panel's nameservers/);
    await user.click(button);
    const alert = await screen.findByRole("alert");
    expect(button).toHaveAccessibleDescription(/except those the customer deleted/);
    expect(alert).toHaveTextContent("Delete the CNAME in the DNS tab of the account, then select 'Complete the zone'.");
    expect(alert).toHaveTextContent("ns2.example.test");
    expect(screen.getByText("192.0.2.1")).toBeInTheDocument();

    api.getDnsRecords.mockResolvedValue({ data: [record, { ...record, id: "r2", name: "ns2", content: "192.0.2.2" }] });
    await user.dblClick(screen.getByRole("button", { name: "Complete the zone" }));
    expect(await screen.findByText("192.0.2.2")).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(toast.success).toHaveBeenCalledWith("The zone of site.example.test was checked and is being sent to the server");
  });

  it("names the button in the Romanian text of a refused completion", async () => {
    api.getDnsZone.mockResolvedValue({ data: { ...site, zone, record_count: 1 } });
    await i18n.changeLanguage("ro");
    try {
      renderPage();
      const button = await screen.findByRole("button", { name: "Completați zona" });
      expect(translateError("nameserver_record_conflict")).toContain(`apăsați „${button.textContent}”`);
    } finally {
      await i18n.changeLanguage("en");
    }
  });

  it.each([
    ["a hosting domain", { account_kind: "hosting", domain_type: "main" }],
    ["an alias of a static site", { domain_type: "parked" }],
  ])("offers nothing for %s", async (_, fields) => {
    for (const current of [null, zone]) {
      api.getDnsZone.mockResolvedValue({ data: { ...site, ...fields, zone: current } });
      const page = renderPage();
      expect(await screen.findByRole("heading", { name: "site.example.test" })).toBeInTheDocument();
      expect(screen.queryByRole("button")).not.toBeInTheDocument();
      page.unmount();
    }
  });

  it("asks in Romanian", async () => {
    await i18n.changeLanguage("ro");
    try {
      const user = userEvent.setup();
      renderPage();
      await user.click(await screen.findByRole("button", { name: "Porniți DNS-ul" }));
      expect(screen.getByRole("alertdialog")).toHaveTextContent(
        "Se creează zona DNS a domeniului pe serverele noastre. Contul nu mai poate fi mutat pe alt server cât timp are zona.",
      );
      expect(rawKeys(["site.example.test"])).toEqual([]);
    } finally {
      await i18n.changeLanguage("en");
    }
  });
});
