import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router";
import { beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import i18n from "@phpanel/core-shared/i18n";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";

const api = vi.hoisted(() => ({ list: vi.fn(), verifyOwnership: vi.fn() }));
const toast = vi.hoisted(() => ({ success: vi.fn(), error: vi.fn() }));

vi.mock("../../lib/api/admin", () => ({ domains: api }));
vi.mock("sonner", () => ({ toast }));

import { DomainsPage } from "./DomainsPage";

// Radix Select needs browser methods that jsdom does not implement.
beforeAll(() => {
  Element.prototype.hasPointerCapture ??= () => false;
  Element.prototype.setPointerCapture ??= () => {};
  Element.prototype.releasePointerCapture ??= () => {};
  Element.prototype.scrollIntoView ??= () => {};
});

const day = 24 * 60 * 60 * 1000;
const inDays = (n: number) => new Date(Date.now() + n * day + day / 2).toISOString();

beforeEach(() => {
  api.list.mockReset();
  api.verifyOwnership.mockReset();
  toast.success.mockReset();
  toast.error.mockReset();
});

function renderPage() {
  return render(<MemoryRouter><DomainsPage /></MemoryRouter>);
}

describe("DomainsPage SSL column", () => {
  it("shows the days left on each certificate in words", async () => {
    api.list.mockResolvedValue({
      data: [
        { id: "d1", name: "ten.example.test", type: "main", status: "active", ssl_enabled: true, ssl_expires_at: inDays(10) },
        { id: "d2", name: "one.example.test", type: "main", status: "active", ssl_enabled: true, ssl_expires_at: inDays(1) },
        { id: "d3", name: "old.example.test", type: "main", status: "active", ssl_enabled: true, ssl_expires_at: inDays(-3) },
        { id: "d4", name: "new.example.test", type: "main", status: "active", ssl_enabled: true },
      ],
    });
    renderPage();

    expect(await screen.findByText("10 days left")).toBeInTheDocument();
    expect(screen.getByText("1 day left")).toBeInTheDocument();
    expect(screen.getByText("Expired")).toBeInTheDocument();
    expect(screen.getByText("Pending")).toBeInTheDocument();
    expect(screen.queryByText(/domains\.ssl/)).not.toBeInTheDocument();
  });
});

describe("DomainsPage SSL column in Romanian", () => {
  it("counts the days left with the right plural form", async () => {
    api.list.mockResolvedValue({
      data: [
        { id: "d1", name: "one.example.test", type: "main", status: "active", ssl_enabled: true, ssl_expires_at: inDays(1) },
        { id: "d2", name: "ten.example.test", type: "main", status: "active", ssl_enabled: true, ssl_expires_at: inDays(10) },
        { id: "d3", name: "far.example.test", type: "main", status: "active", ssl_enabled: true, ssl_expires_at: inDays(25) },
        { id: "d4", name: "new.example.test", type: "main", status: "active", ssl_enabled: true },
      ],
    });
    await i18n.changeLanguage("ro");
    try {
      renderPage();

      expect(await screen.findByText("1 zi rămasă")).toBeInTheDocument();
      expect(screen.getByText("10 zile rămase")).toBeInTheDocument();
      expect(screen.getByText("25 de zile rămase")).toBeInTheDocument();
      expect(screen.getByText("În așteptare")).toBeInTheDocument();
    } finally {
      await i18n.changeLanguage("en");
    }
  });
});

describe("DomainsPage filters", () => {
  it("lists only main domains when Type is main, not subdomains", async () => {
    api.list.mockResolvedValue({
      data: [
        { id: "d1", name: "site.example.test", type: "main", status: "active", ssl_enabled: false },
        { id: "d2", name: "blog.site.example.test", type: "subdomain", status: "active", ssl_enabled: false },
      ],
    });
    const user = userEvent.setup();
    renderPage();
    await screen.findByText("blog.site.example.test");
    expect(screen.getByRole("combobox")).toHaveTextContent("All types");

    await user.click(screen.getByRole("combobox"));
    await user.click(await screen.findByRole("option", { name: "Primary" }));

    await waitFor(() => expect(screen.queryByText("blog.site.example.test")).not.toBeInTheDocument());
    expect(screen.getByText("site.example.test")).toBeInTheDocument();
  });

  it("marks a domain that is not active the way the client area does", async () => {
    api.list.mockResolvedValue({
      data: [{ id: "d1", name: "site.example.test", type: "main", status: "suspended", ssl_enabled: false }],
    });
    renderPage();

    expect(await screen.findByText("Suspended")).toHaveAttribute("data-variant", "destructive");
  });

  it("names the status choices in words", async () => {
    api.list.mockResolvedValue({
      data: [
        { id: "d1", name: "site.example.test", type: "main", status: "active", ssl_enabled: false },
        { id: "d2", name: "new.example.test", type: "main", status: "pending_dns", ssl_enabled: false },
      ],
    });
    const user = userEvent.setup();
    renderPage();
    await screen.findByText("new.example.test");

    await user.click(screen.getByRole("combobox"));
    await user.click(await screen.findByRole("option", { name: "Waiting for DNS" }));

    await waitFor(() => expect(screen.queryByText("site.example.test")).not.toBeInTheDocument());
    expect(screen.getByText("new.example.test")).toBeInTheDocument();
  });
});

describe("DomainsPage wording", () => {
  const rows = [
    { id: "d1", name: "site.example.test", type: "main", status: "active", ssl_enabled: false, username: "alice" },
    { id: "d2", name: "blog.site.example.test", type: "subdomain", status: "active", ssl_enabled: false, username: "alice" },
    { id: "d3", name: "odd.example.test", type: "mirror", status: "active", ssl_enabled: false },
  ];

  it("names each domain type in words and shows an unknown one as sent", async () => {
    api.list.mockResolvedValue({ data: rows });
    renderPage();

    expect(await screen.findByText("Primary")).toBeInTheDocument();
    expect(screen.getByText("Subdomain")).toBeInTheDocument();
    expect(screen.getByText("mirror")).toBeInTheDocument();
    expect(screen.queryByText("main")).not.toBeInTheDocument();
  });

  it("is fully translated into Romanian", async () => {
    api.list.mockResolvedValue({ data: rows.slice(0, 2) });
    await i18n.changeLanguage("ro");
    try {
      renderPage();

      expect(await screen.findByText("Subdomeniu")).toBeInTheDocument();
      expect(screen.getByRole("columnheader", { name: "Cont" })).toBeInTheDocument();
      expect(screen.queryByText("Account")).not.toBeInTheDocument();
      expect(rawKeys(rows.map((r) => r.name))).toEqual([]);
    } finally {
      await i18n.changeLanguage("en");
    }
  });
});

describe("DomainsPage missing values", () => {
  it("shows the shared placeholder for a domain without SSL or an owner", async () => {
    api.list.mockResolvedValue({ data: [{ id: "d1", name: "bare.example.test", type: "main", status: "active", ssl_enabled: false }] });
    renderPage();

    const row = (await screen.findByText("bare.example.test")).closest("tr")!;
    expect(row).toHaveTextContent("-");
    expect(row).not.toHaveTextContent("\u2014");
  });
});

describe("DomainsPage ownership", () => {
  it("says how each domain was verified and lets the owner verify the rest", async () => {
    api.list.mockResolvedValue({
      data: [
        { id: "d1", name: "old.example.test", type: "main", status: "active", ssl_enabled: false,
          ownership_verified_at: "2026-06-05T00:00:00Z", ownership_verified_via: "legacy" },
        { id: "d2", name: "new.example.test", type: "addon", status: "active", ssl_enabled: false },
      ],
    });
    api.verifyOwnership.mockResolvedValue({ data: {
      id: "d2", name: "new.example.test", type: "addon", status: "active", ssl_enabled: false,
      ownership_verified_at: "2026-12-17T10:00:00Z", ownership_verified_via: "owner",
    } });
    const user = userEvent.setup();
    renderPage();

    expect(await screen.findByText("Verified (existing)")).toBeInTheDocument();
    const row = screen.getByText("new.example.test").closest("tr")!;
    expect(row).toHaveTextContent("Unverified");
    expect(screen.getAllByRole("button", { name: /^Mark .* as owned by its account$/ })).toHaveLength(1);

    await user.click(screen.getByRole("button", { name: "Mark new.example.test as owned by its account" }));

    expect(api.verifyOwnership).toHaveBeenCalledWith("d2");
    expect(await screen.findByText("Verified (manually)")).toBeInTheDocument();
    expect(toast.success).toHaveBeenCalledWith("new.example.test is verified. Its mail turns on in a moment.");
    expect(screen.queryByText("Unverified")).not.toBeInTheDocument();
  });

  it("is translated into Romanian", async () => {
    api.list.mockResolvedValue({
      data: [{ id: "d2", name: "new.example.test", type: "addon", status: "active", ssl_enabled: false }],
    });
    await i18n.changeLanguage("ro");
    try {
      renderPage();
      expect(await screen.findByText("Neverificat")).toBeInTheDocument();
      expect(screen.getByRole("columnheader", { name: "Proprietate" })).toBeInTheDocument();
    } finally {
      await i18n.changeLanguage("en");
    }
  });
});
