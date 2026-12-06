import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router";

const apiMocks = vi.hoisted(() => ({
  domainsList: vi.fn(),
  domainsAdd: vi.fn(),
  nameserversList: vi.fn(),
  nameserversGet: vi.fn(),
  nameserversCheckNow: vi.fn(),
}));

vi.mock("../../lib/api/account", () => ({
  domains: {
    list: apiMocks.domainsList,
    add: apiMocks.domainsAdd,
  },
  nameservers: {
    list: apiMocks.nameserversList,
    get: apiMocks.nameserversGet,
    checkNow: apiMocks.nameserversCheckNow,
  },
}));

const quota = vi.hoisted(() => ({ error: null as string | null }));

vi.mock("../../hooks/useQuota", () => ({
  useQuota: () => ({
    atLimit: () => false,
    remainingLabel: () => "",
    refresh: vi.fn(),
    error: quota.error,
  }),
}));

vi.mock("sonner", () => ({
  toast: {
    success: vi.fn(),
    error: vi.fn(),
  },
}));

import i18n from "@phpanel/core-shared/i18n";
import { TooltipProvider } from "@phpanel/ui/components/tooltip";
import { DomainFormPage } from "./DomainFormPage";

const fleet = ["ns1.fleet.example.net", "ns2.fleet.example.net"];

beforeEach(() => {
  quota.error = null;
  Object.values(apiMocks).forEach((mock) => mock.mockReset());
  apiMocks.domainsList.mockResolvedValue({ data: [] });
  apiMocks.domainsAdd.mockResolvedValue({ data: { id: "new-domain" } });
  apiMocks.nameserversList.mockResolvedValue({
    data: {
      configured: true,
      nameservers: fleet,
      domains: [
        { domain_id: "old", name: "old.test", status: "not_pointed", observed_ns: [], sole_parent: false, checked_at: null, stale: true, error: "" },
      ],
    },
  });
});

function renderForm() {
  return render(
    <TooltipProvider>
      <MemoryRouter>
        <DomainFormPage />
      </MemoryRouter>
    </TooltipProvider>,
  );
}

describe("DomainFormPage background reads", () => {
  it("reads the nameservers once, since the form shows no per-domain check status", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      renderForm();
      await screen.findByText(fleet[0]);
      await act(async () => { await vi.advanceTimersByTimeAsync(20_000); });
      expect(apiMocks.nameserversList).toHaveBeenCalledTimes(1);
    } finally {
      vi.useRealTimers();
    }
  });

  it("says when the plan limits could not be read", async () => {
    quota.error = "Could not check your plan limits. Reload the page to try again.";
    renderForm();

    expect(await screen.findByText("Could not check your plan limits. Reload the page to try again.")).toBeInTheDocument();
  });
});

describe("DomainFormPage nameserver guidance", () => {
  it("shows the registrar instructions before submit and looks up nothing for the new name", async () => {
    const user = userEvent.setup();
    renderForm();

    expect(await screen.findByText("Set these nameservers at your domain registrar.")).toBeInTheDocument();
    for (const name of fleet) {
      expect(screen.getByRole("button", { name: `Copy ${name}` })).toBeInTheDocument();
    }
    // The account's other domains are not this form's business.
    expect(screen.queryByText(/domains? points? here/)).not.toBeInTheDocument();
    expect(screen.queryByText("old.test")).not.toBeInTheDocument();

    await user.type(screen.getByLabelText("Domain name"), "new.test");
    await user.click(screen.getByRole("button", { name: "Add domain" }));

    await waitFor(() => expect(apiMocks.domainsAdd).toHaveBeenCalled());
    expect(apiMocks.nameserversGet).not.toHaveBeenCalled();
    expect(apiMocks.nameserversCheckNow).not.toHaveBeenCalled();
  });

  it("shows no nameserver guidance when nameservers are not configured", async () => {
    apiMocks.nameserversList.mockResolvedValue({ data: { configured: false, nameservers: [], domains: [] } });
    renderForm();

    await waitFor(() => expect(apiMocks.nameserversList).toHaveBeenCalled());
    await act(() => Promise.resolve());
    expect(screen.getByLabelText("Domain name")).toBeInTheDocument();
    expect(screen.queryByText("Your nameservers")).not.toBeInTheDocument();
  });
});

describe("DomainFormPage back button", () => {
  it("has an accessible name", async () => {
    renderForm();

    expect(await screen.findByRole("button", { name: "Back" })).toBeInTheDocument();
  });
});

describe("DomainFormPage website folder", () => {
  it("gives a new domain its own folder when the field is left alone", async () => {
    const user = userEvent.setup();
    renderForm();

    await user.type(await screen.findByLabelText("Domain name"), "Shop.com");

    expect(screen.getByLabelText("Website folder")).toHaveValue("public_html/shop.com");
    expect(screen.getByText(/leave it empty to use public_html/i)).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "Add domain" }));

    await waitFor(() => expect(apiMocks.domainsAdd).toHaveBeenCalledWith(expect.objectContaining({
      name: "Shop.com",
      type: "addon",
      document_root: "public_html/shop.com",
    })));
  });

  it("keeps the folder the customer typed", async () => {
    const user = userEvent.setup();
    renderForm();

    await user.type(await screen.findByLabelText("Website folder"), "sites/shop");
    await user.type(screen.getByLabelText("Domain name"), "shop.com");

    expect(screen.getByLabelText("Website folder")).toHaveValue("sites/shop");

    await user.click(screen.getByRole("button", { name: "Add domain" }));

    await waitFor(() => expect(apiMocks.domainsAdd).toHaveBeenCalledWith(expect.objectContaining({ document_root: "sites/shop" })));
  });

  it("suggests no folder for a name the server would reject as a path", async () => {
    const user = userEvent.setup();
    renderForm();

    await user.type(await screen.findByLabelText("Domain name"), "münchen.de");

    expect(screen.getByLabelText("Website folder")).toHaveValue("");

    await user.click(screen.getByRole("button", { name: "Add domain" }));

    await waitFor(() => expect(apiMocks.domainsAdd).toHaveBeenCalledWith(expect.objectContaining({ document_root: undefined })));
  });

  it("names the folder the way the server stores the domain", async () => {
    const user = userEvent.setup();
    renderForm();

    await user.type(await screen.findByLabelText("Domain name"), "shop.com.");

    expect(screen.getByLabelText("Website folder")).toHaveValue("public_html/shop.com");
  });

  it("sends no folder for an alias of an existing site", async () => {
    apiMocks.domainsList.mockResolvedValue({
      data: [{ id: "main-1", name: "main.test", type: "main", status: "active", document_root: "public_html" }],
    });
    const user = userEvent.setup();
    renderForm();

    await user.type(await screen.findByLabelText("Domain name"), "alias.test");
    await user.click(screen.getByRole("switch", { name: "Show the same website as another domain (alias)" }));

    expect(await screen.findByText("Website to show")).toBeInTheDocument();
    expect(screen.queryByLabelText("Website folder")).not.toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "Add domain" }));

    await waitFor(() => expect(apiMocks.domainsAdd).toHaveBeenCalledWith(expect.objectContaining({
      type: "parked",
      document_root: undefined,
      alias_target_domain_id: "main-1",
    })));
  });
});

describe("DomainFormPage HTTPS help", () => {
  it("explains the certificate without internal terms", async () => {
    renderForm();

    expect(await screen.findByLabelText("Turn on HTTPS (free Let's Encrypt certificate)")).toBeInTheDocument();
    expect(screen.getByText(/once the domain points to this server/i)).toBeInTheDocument();
    expect(screen.queryByText(/hosting node/i)).not.toBeInTheDocument();
  });
});

describe("DomainFormPage failed reads", () => {
  afterEach(() => vi.useRealTimers());

  it("says when the websites for an alias could not be read and offers a retry", async () => {
    apiMocks.domainsList
      .mockRejectedValueOnce(new Error("Service unavailable"))
      .mockResolvedValue({ data: [{ id: "main-1", name: "main.test", type: "main", status: "active", document_root: "public_html" }] });
    const user = userEvent.setup();
    renderForm();

    await user.type(await screen.findByLabelText("Domain name"), "alias.test");
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    await user.click(screen.getByRole("switch", { name: /alias/i }));

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Could not load your websites. Try again.");
    expect(screen.getByRole("button", { name: "Add domain" })).toBeDisabled();

    await user.click(within(alert).getByRole("button", { name: "Retry" }));

    expect(await screen.findByLabelText("Website to show")).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    await waitFor(() => expect(screen.getByRole("button", { name: "Add domain" })).toBeEnabled());
  });

  it("announces why a domain could not be added and keeps what was typed", async () => {
    apiMocks.domainsAdd.mockRejectedValue(new Error("This domain is already in use"));
    const user = userEvent.setup();
    renderForm();

    await user.type(await screen.findByLabelText("Domain name"), "taken.test");
    await user.click(screen.getByRole("button", { name: "Add domain" }));

    expect(await screen.findByRole("alert")).toHaveTextContent("This domain is already in use");
    expect(screen.getByLabelText("Domain name")).toHaveValue("taken.test");
    expect(screen.getByRole("button", { name: "Add domain" })).toBeEnabled();
  });

  it("shows the nameserver guidance once a failed read is retried", async () => {
    vi.useFakeTimers();
    apiMocks.nameserversList
      .mockRejectedValueOnce(new Error("Service unavailable"))
      .mockResolvedValue({ data: { configured: true, nameservers: fleet, domains: [] } });
    renderForm();
    await act(() => Promise.resolve());
    expect(screen.queryByText("Your nameservers")).not.toBeInTheDocument();

    await act(() => vi.advanceTimersByTimeAsync(10000));

    expect(screen.getByText("Your nameservers")).toBeInTheDocument();
    fireEvent.change(screen.getByLabelText("Domain name"), { target: { value: "new.test" } });
    expect(screen.getByText("Your nameservers")).toBeInTheDocument();
  });
});

describe("DomainFormPage in Romanian", () => {
  // i18next prints the key itself when a translation is missing. Host names have the same shape, so they are skipped.
  function rawKeys(hosts: string[]): string[] {
    const found: string[] = [];
    const walker = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
    for (let node = walker.nextNode(); node; node = walker.nextNode()) found.push(node.textContent ?? "");
    for (const el of document.body.querySelectorAll("[aria-label],[placeholder],[title]")) {
      for (const attr of ["aria-label", "placeholder", "title"]) found.push(el.getAttribute(attr) ?? "");
    }
    return found.map((text) => text.trim()).filter((text) => /^[a-z]+[A-Za-z]*\.[A-Za-z0-9_.]+$/.test(text) && !hosts.includes(text));
  }

  const hosts = [...fleet, "example.com"];

  beforeEach(async () => {
    await i18n.changeLanguage("ro");
    return async () => { await i18n.changeLanguage("en"); };
  });

  it("shows the form, the hints and the nameserver guidance in Romanian", async () => {
    renderForm();

    expect(await screen.findByText("Setați aceste servere de nume la registrarul domeniului.")).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: "Adăugați un domeniu" })).toBeInTheDocument();
    expect(screen.getByText("Detaliile domeniului")).toBeInTheDocument();
    expect(screen.getByLabelText("Numele domeniului")).toBeInTheDocument();
    expect(screen.getByLabelText("Afișați același site ca alt domeniu (alias)")).toBeInTheDocument();
    expect(screen.getByLabelText("Folderul site-ului")).toBeInTheDocument();
    expect(screen.getByText(/Lăsați gol pentru a folosi public_html/)).toBeInTheDocument();
    expect(screen.getByLabelText("Activați HTTPS (certificat gratuit Let's Encrypt)")).toBeInTheDocument();
    expect(screen.getByText("Serverele dumneavoastră de nume")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Adăugați un domeniu" })).toBeDisabled();
    expect(rawKeys(hosts)).toEqual([]);
  });

  it("says in Romanian that the domain could not be added or the websites could not be read", async () => {
    apiMocks.domainsList.mockRejectedValue({});
    apiMocks.domainsAdd.mockRejectedValue({});
    const user = userEvent.setup();
    renderForm();

    await user.type(await screen.findByLabelText("Numele domeniului"), "nou.test");
    await user.click(screen.getByRole("button", { name: "Adăugați un domeniu" }));

    expect(await screen.findByRole("alert")).toHaveTextContent("Domeniul nu a putut fi adăugat. Încercați din nou.");

    await user.click(screen.getByLabelText("Afișați același site ca alt domeniu (alias)"));

    expect(await screen.findByText("Site-urile dumneavoastră nu au putut fi încărcate. Încercați din nou.")).toBeInTheDocument();
    expect(rawKeys(hosts)).toEqual([]);
  });
});
