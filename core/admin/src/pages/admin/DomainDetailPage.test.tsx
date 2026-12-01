import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, Route, Routes } from "react-router";
import { describe, expect, it, vi } from "vitest";
import i18n from "@phpanel/core-shared/i18n";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";

const api = vi.hoisted(() => ({ getDnsZone: vi.fn(), getDnsRecords: vi.fn() }));

vi.mock("../../lib/api/admin", () => ({ domains: api }));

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
