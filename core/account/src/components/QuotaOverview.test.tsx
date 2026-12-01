import { afterEach, describe, expect, it } from "vitest";
import { render, screen } from "@testing-library/react";
import i18n from "@phpanel/core-shared/i18n";
import type { AccountUsageResponse, QuotaUsage } from "../lib/api/account";
import { QuotaOverview } from "./QuotaOverview";
import { QuotaWarnings } from "./QuotaWarnings";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";

const none: QuotaUsage = { used: 0, limit: 0, unlimited: true, percent: 0 };

function usage(over: Partial<AccountUsageResponse["quota_summary"]> = {}): AccountUsageResponse {
  return {
    quota_summary: {
      disk: { used: 1536, limit: 2048, unlimited: false, percent: 75 },
      bandwidth: { used: 512, limit: 0, unlimited: true, percent: 0 },
      redis: none,
      domains: { used: 3, limit: 10, unlimited: false, percent: 30 },
      parked_domains: none, subdomains: none, email_accounts: none,
      email_forwarders: none, databases: none, database_users: none,
      ...over,
    },
    quota_warnings: [
      { resource: "disk", used_mb: 1946, limit_mb: 2048, percent: 95, level: "critical" },
    ],
  } as AccountUsageResponse;
}

function tile(label: string) {
  return screen.getByText(label).closest(".rounded-lg, .rounded-md") as HTMLElement;
}

afterEach(async () => {
  await i18n.changeLanguage("en");
});

describe("QuotaOverview", () => {
  it("shows sizes in the largest fitting unit and counts as plain numbers", () => {
    render(<QuotaOverview data={usage()} />);

    expect(tile("Disk")).toHaveTextContent("1.5 GB");
    expect(tile("Disk")).toHaveTextContent("/ 2 GB");
    expect(tile("Disk")).toHaveTextContent("75%");
    expect(tile("Disk")).not.toHaveTextContent("1,536");
    expect(tile("Bandwidth")).toHaveTextContent("512 MB/ \u221e");
    expect(tile("Bandwidth")).toHaveTextContent("Unlimited");
    expect(tile("Domains")).toHaveTextContent("3 / 10");
  });

  it("follows the panel language for the decimal mark", async () => {
    await i18n.changeLanguage("ro");
    render(<QuotaOverview data={usage()} />);

    expect(tile("Disc")).toHaveTextContent("1,5 GB");
  });

  it("is translated to Romanian", async () => {
    await i18n.changeLanguage("ro");
    render(<QuotaOverview data={usage()} />);

    expect(screen.getByText("Utilizarea resurselor")).toBeInTheDocument();
    expect(tile("Trafic")).toHaveTextContent("Nelimitat");
    for (const label of [
      "Domenii", "Domenii alias", "Subdomenii", "Cutii poștale", "Redirecționări de email",
      "Baze de date", "Utilizatori de baze de date",
    ]) expect(screen.getByRole("progressbar", { name: label })).toBeInTheDocument();
    expect(rawKeys()).toEqual([]);
  });
});

describe("QuotaWarnings", () => {
  it("names the resource and shows both sizes with their units", () => {
    render(<QuotaWarnings data={usage()} />);

    expect(screen.getByText("Disk: 1.9 GB of 2 GB (95%)")).toBeInTheDocument();
  });

  it("is translated", async () => {
    await i18n.changeLanguage("ro");
    render(<QuotaWarnings data={usage()} />);

    expect(screen.getByText("Disc: 1,9 GB din 2 GB (95%)")).toBeInTheDocument();
    expect(screen.getByText("Utilizarea resurselor a atins limita planului")).toBeInTheDocument();
    expect(rawKeys()).toEqual([]);
  });
});
