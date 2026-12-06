import { beforeEach, describe, expect, it, vi } from "vitest";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router";
import i18n from "@phpanel/core-shared/i18n";
import type { DelegationStatus, DelegationView, NameserversResponse } from "../lib/api/account";

const toastMocks = vi.hoisted(() => ({ success: vi.fn(), error: vi.fn() }));
vi.mock("sonner", () => ({ toast: toastMocks }));

import { NameserversCard } from "./NameserversCard";

const fleet = ["ns1.fleet.example.net", "ns2.fleet.example.net"];

function view(name: string, status: DelegationStatus): DelegationView {
  return {
    domain_id: `id-${name}`,
    name,
    status,
    observed_ns: [],
    sole_parent: false,
    checked_at: "2026-11-14T10:00:00Z",
    stale: false,
    error: "",
  };
}

function renderCard(data: NameserversResponse | null) {
  return render(
    <MemoryRouter>
      <NameserversCard data={data} />
    </MemoryRouter>,
  );
}

beforeEach(async () => {
  await i18n.changeLanguage("en");
  toastMocks.success.mockReset();
  toastMocks.error.mockReset();
});

describe("NameserversCard", () => {
  it("lists every fleet name with a copy button and the pointed count", async () => {
    const user = userEvent.setup();
    renderCard({
      configured: true,
      nameservers: fleet,
      domains: [
        view("a.test", "pointed"),
        view("b.test", "pointed"),
        view("c.test", "pointed"),
        view("d.test", "not_pointed"),
      ],
    });

    expect(screen.getByText("Your nameservers")).toBeInTheDocument();
    expect(screen.getByText("Set these nameservers at your domain registrar.")).toBeInTheDocument();
    for (const name of fleet) {
      expect(screen.getByText(name)).toBeInTheDocument();
      expect(screen.getByRole("button", { name: `Copy ${name}` })).toBeInTheDocument();
    }
    expect(screen.getByText("3 of 4 domains point here")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "d.test" })).toHaveAttribute("href", "/domains/id-d.test");

    await user.click(screen.getByRole("button", { name: `Copy ${fleet[1]}` }));
    expect(await navigator.clipboard.readText()).toBe(fleet[1]);
    expect(toastMocks.success).toHaveBeenCalledWith(`${fleet[1]} copied`);
  });

  it("does not count unknown or pending domains as not pointed", () => {
    renderCard({
      configured: true,
      nameservers: fleet,
      domains: [
        view("a.test", "pointed"),
        view("b.test", "unknown"),
        { ...view("c.test", "unknown"), checked_at: null, stale: true },
        view("d.test", "partial"),
        view("e.test", "not_delegated"),
      ],
    });

    expect(screen.getByText("1 of 5 domains point here")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "d.test" })).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "e.test" })).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "b.test" })).not.toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "c.test" })).not.toBeInTheDocument();
  });

  it("shows only the guidance when the account has no domains", () => {
    renderCard({ configured: true, nameservers: fleet, domains: [] });

    expect(screen.getByText("Set these nameservers at your domain registrar.")).toBeInTheDocument();
    expect(screen.queryByText(/ of \d+ domains? points? here/)).not.toBeInTheDocument();
    expect(screen.queryByText("Not pointed here yet:")).not.toBeInTheDocument();
  });

  it("renders nothing when nameservers are not configured", () => {
    const { container } = renderCard({ configured: false, nameservers: [], domains: [] });
    expect(container).toBeEmptyDOMElement();
  });

  it("renders nothing before the data loads", () => {
    const { container } = renderCard(null);
    expect(container).toBeEmptyDOMElement();
  });
});

describe("NameserversCard in Romanian", () => {
  it("shows the instructions and the counts with Romanian plural forms", async () => {
    await i18n.changeLanguage("ro");
    const card = renderCard({
      configured: true,
      nameservers: fleet,
      domains: [view("a.test", "pointed"), view("b.test", "pointed"), view("c.test", "partial")],
    });

    expect(screen.getByText("Serverele dumneavoastră de nume")).toBeInTheDocument();
    expect(screen.getByText("Setați aceste servere de nume la registrarul domeniului.")).toBeInTheDocument();
    expect(screen.getByText("2 din 3 domenii indică aici")).toBeInTheDocument();
    expect(screen.getByText("Nu indică încă aici:")).toBeInTheDocument();

    card.rerender(
      <MemoryRouter>
        <NameserversCard data={{ configured: true, nameservers: fleet, domains: [view("a.test", "pointed")] }} />
      </MemoryRouter>,
    );
    expect(screen.getByText("1 din 1 domeniu indică aici")).toBeInTheDocument();

    card.rerender(
      <MemoryRouter>
        <NameserversCard data={{ configured: true, nameservers: fleet, domains: Array.from({ length: 20 }, (_, n) => view(`d${n}.test`, "pointed")) }} />
      </MemoryRouter>,
    );
    expect(screen.getByText("20 din 20 de domenii indică aici")).toBeInTheDocument();
    expect(document.body.textContent).not.toMatch(/nameservers\.|points? here|Not pointed/);
  });
});
