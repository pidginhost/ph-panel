import { beforeEach, describe, expect, it, vi } from "vitest";
import { act, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

const apiMocks = vi.hoisted(() => ({
  get: vi.fn(),
}));

vi.mock("../lib/api/account", () => ({
  deliverability: { get: apiMocks.get },
}));

import i18n from "@phpanel/core-shared/i18n";
import type { DomainDeliverability } from "../lib/api/account";
import { DeliverabilityPanel } from "./DeliverabilityPanel";

function response(data: DomainDeliverability) {
  return { data };
}

beforeEach(() => {
  apiMocks.get.mockReset();
});

describe("DeliverabilityPanel", () => {
  it("shows expected and published values for actionable failures", async () => {
    apiMocks.get.mockResolvedValue(response({
      domain: "example.com",
      zone_managed: true,
      checks: [
        {
          record: "MX",
          status: "mismatch",
          expected: "10 mail.example.com",
          found: "20 stale.example.net",
        },
        {
          record: "SPF",
          status: "missing",
          expected: "v=spf1 a mx ~all",
        },
      ],
    }));

    render(<DeliverabilityPanel domainId="domain-1" />);

    expect(await screen.findByText("Expected: 10 mail.example.com")).toBeInTheDocument();
    expect(screen.getByText("Published: 20 stale.example.net")).toBeInTheDocument();
    expect(screen.getByText("Expected: v=spf1 a mx ~all")).toBeInTheDocument();
    expect(screen.getByText("Not found in public DNS")).toBeInTheDocument();
  });

  it("ignores a stale response after the route domain changes", async () => {
    let resolveFirst: ((value: ReturnType<typeof response>) => void) | undefined;
    apiMocks.get.mockImplementation((domainId: string) => {
      if (domainId === "domain-1") {
        return new Promise<ReturnType<typeof response>>((resolve) => {
          resolveFirst = resolve;
        });
      }
      return Promise.resolve(response({
        domain: "second.test",
        zone_managed: true,
        checks: [{
          record: "MX",
          status: "mismatch",
          expected: "10 mail.second.test",
          found: "20 current.second.test",
        }],
      }));
    });

    const view = render(<DeliverabilityPanel domainId="domain-1" />);
    view.rerender(<DeliverabilityPanel domainId="domain-2" />);

    expect(await screen.findByText("Published: 20 current.second.test")).toBeInTheDocument();

    expect(resolveFirst).toBeTypeOf("function");
    await act(async () => {
      resolveFirst?.(response({
        domain: "example.com",
        zone_managed: true,
        checks: [{
          record: "MX",
          status: "mismatch",
          expected: "10 mail.example.com",
          found: "20 stale.example.com",
        }],
      }));
      await Promise.resolve();
    });

    expect(screen.queryByText("Published: 20 stale.example.com")).not.toBeInTheDocument();
    expect(screen.getByText("Published: 20 current.second.test")).toBeInTheDocument();
  });

  it("does not show a failed lookup for a different route domain", async () => {
    let rejectFirst: ((reason: Error) => void) | undefined;
    apiMocks.get.mockImplementation((domainId: string) => {
      if (domainId === "domain-1") {
        return new Promise<ReturnType<typeof response>>((_resolve, reject) => {
          rejectFirst = reject;
        });
      }
      return Promise.resolve(response({
        domain: "second.test",
        zone_managed: true,
        checks: [{ record: "MX", status: "ok" }],
      }));
    });

    const view = render(<DeliverabilityPanel domainId="domain-1" />);
    view.rerender(<DeliverabilityPanel domainId="domain-2" />);

    expect(await screen.findByText("Published and matching")).toBeInTheDocument();
    expect(rejectFirst).toBeTypeOf("function");
    await act(async () => {
      rejectFirst?.(new Error("stale failure"));
      await Promise.resolve();
    });

    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("retries a failed lookup on demand", async () => {
    const user = userEvent.setup();
    apiMocks.get
      .mockRejectedValueOnce(new Error("lookup failed"))
      .mockResolvedValueOnce(response({
        domain: "example.com",
        zone_managed: true,
        checks: [],
      }));

    render(<DeliverabilityPanel domainId="domain-1" />);

    expect(await screen.findByRole("alert")).toHaveTextContent("Could not run the deliverability check");
    await user.click(screen.getByRole("button", { name: "Check again" }));

    expect(await screen.findByText("No mail records configured for this domain yet.")).toBeInTheDocument();
    expect(apiMocks.get).toHaveBeenCalledTimes(2);
  });

  it("does not leave stale results visible after a failed re-check", async () => {
    const user = userEvent.setup();
    apiMocks.get
      .mockResolvedValueOnce(response({
        domain: "example.com",
        zone_managed: true,
        checks: [{
          record: "MX",
          status: "mismatch",
          expected: "10 mail.example.com",
          found: "20 stale.example.net",
        }],
      }))
      .mockRejectedValueOnce(new Error("lookup failed"));

    render(<DeliverabilityPanel domainId="domain-1" />);

    expect(await screen.findByText("Published: 20 stale.example.net")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Check again" }));

    expect(await screen.findByRole("alert")).toBeInTheDocument();
    expect(screen.queryByText("Published: 20 stale.example.net")).not.toBeInTheDocument();
  });
});

describe("DeliverabilityPanel loading, failure and language", () => {
  it("announces the first check and offers a retry in the failure banner", async () => {
    let fail!: (reason: Error) => void;
    const user = userEvent.setup();
    apiMocks.get
      .mockImplementationOnce(() => new Promise((_resolve, reject) => { fail = reject; }))
      .mockResolvedValueOnce(response({ domain: "example.com", zone_managed: true, checks: [{ record: "MX", status: "ok" }] }));

    render(<DeliverabilityPanel domainId="domain-1" />);

    expect(screen.getByRole("status")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Checking..." })).toBeDisabled();

    await act(async () => { fail(new Error("lookup failed")); });
    const alert = await screen.findByRole("alert");
    expect(screen.queryByRole("status")).not.toBeInTheDocument();

    await user.click(within(alert).getByRole("button", { name: "Retry" }));

    expect(await screen.findByText("Published and matching")).toBeInTheDocument();
    expect(screen.getByText("OK")).toHaveAttribute("data-variant", "default");
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("is fully translated in Romanian", async () => {
    apiMocks.get.mockResolvedValue(response({
      domain: "example.com",
      zone_managed: true,
      checks: [
        { record: "MX", status: "mismatch", expected: "10 mail.example.com", found: "20 stale.example.net" },
        { record: "SPF", status: "missing", expected: "v=spf1 a mx ~all" },
        { record: "DKIM", status: "ok" },
        { record: "DMARC", status: "error", detail: "timeout" },
      ],
    }));
    await i18n.changeLanguage("ro");
    try {
      render(<DeliverabilityPanel domainId="domain-1" />);

      expect(await screen.findByText("Așteptat: 10 mail.example.com")).toBeInTheDocument();
      expect(screen.getByText("Publicat: 20 stale.example.net")).toBeInTheDocument();
      expect(screen.getByText("Așteptat: v=spf1 a mx ~all")).toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Verificați din nou" })).toBeInTheDocument();
      expect(screen.getByText("Nu corespunde")).toHaveAttribute("data-variant", "destructive");
      expect(screen.getByText("Lipsește")).toHaveAttribute("data-variant", "destructive");
      expect(screen.getByText("Eroare")).toHaveAttribute("data-variant", "outline");
      for (const english of ["Record", "Details", "Mismatch", "Missing", "Error", "Check again", "Published and matching", "Not found in public DNS"]) {
        expect(screen.queryByText(english)).not.toBeInTheDocument();
      }
      expect(document.body.textContent).not.toMatch(/Verifies that|deliverability\./);
    } finally {
      await i18n.changeLanguage("en");
    }
  });

  it("says in the panel language why a record could not be checked", async () => {
    apiMocks.get.mockResolvedValue(response({
      domain: "example.com",
      zone_managed: true,
      checks: [
        { record: "MX", status: "error", detail: "DNS lookup timed out." },
        { record: "SPF", status: "error", detail: "DNS lookup failed." },
        { record: "DKIM", status: "error", detail: "resolver said no" },
      ],
    }));
    render(<DeliverabilityPanel domainId="domain-1" />);

    expect(await screen.findByText("The DNS lookup took too long. Check again later.")).toBeInTheDocument();
    expect(screen.getByText("The DNS lookup did not work. Check again later.")).toBeInTheDocument();
    // A reason this build does not know is shown as the server sent it.
    expect(screen.getByText("resolver said no")).toBeInTheDocument();

    await act(() => i18n.changeLanguage("ro"));
    try {
      expect(screen.getByText("Interogarea DNS a durat prea mult. Verificați din nou mai târziu.")).toBeInTheDocument();
      expect(screen.getByText("Interogarea DNS nu a reușit. Verificați din nou mai târziu.")).toBeInTheDocument();
      expect(screen.queryByText(/DNS lookup/)).not.toBeInTheDocument();
    } finally {
      await act(() => i18n.changeLanguage("en"));
    }
  });

  it("says where to set the records when the DNS is managed elsewhere", async () => {
    apiMocks.get.mockResolvedValue(response({ domain: "example.com", zone_managed: false, checks: [] }));

    render(<DeliverabilityPanel domainId="domain-1" />);

    expect(await screen.findByText(/Set up the records at your DNS provider\./)).toBeInTheDocument();
    expect(screen.queryByText(/panel-managed/)).not.toBeInTheDocument();
  });
});
