import { beforeEach, describe, expect, it } from "vitest";
import { render, screen } from "@testing-library/react";
import i18n from "@phpanel/core-shared/i18n";
import type { AccountUsageResponse } from "../lib/api/account";
import { ResourceUsageCard } from "./ResourceUsageCard";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";

function usageData(memoryLimitMB: number): AccountUsageResponse {
  return {
    account: {
      cpu_pct_5min: 42.5,
      concurrent_procs: 8,
      memory_used_mb: 256,
      memory_limit_mb: memoryLimitMB,
    },
  } as AccountUsageResponse;
}

describe("ResourceUsageCard", () => {
  beforeEach(async () => {
    await i18n.changeLanguage("en");
  });

  it("renders the sampled runtime values and memory percentage", () => {
    render(<ResourceUsageCard data={usageData(512)} />);

    expect(screen.getByText("Live usage")).toBeInTheDocument();
    expect(screen.getByText("42.5%")).toBeInTheDocument();
    expect(screen.getByText("8")).toBeInTheDocument();
    expect(screen.getByText("256 MB / 512 MB")).toBeInTheDocument();
    expect(screen.getByText("50%")).toBeInTheDocument();
  });

  it("shows each memory figure in its own largest fitting unit", () => {
    render(<ResourceUsageCard data={usageData(2048)} />);

    expect(screen.getByText("256 MB / 2 GB")).toBeInTheDocument();
  });

  it("labels an unlimited memory cgroup without rendering a false percentage", () => {
    render(<ResourceUsageCard data={usageData(0)} />);

    expect(screen.getByText("256 MB")).toBeInTheDocument();
    expect(screen.getByText("No limit")).toBeInTheDocument();
    expect(screen.queryByText("50%")).not.toBeInTheDocument();
  });

  it("uses the selected language for every new label", async () => {
    await i18n.changeLanguage("ro");

    render(<ResourceUsageCard data={usageData(0)} />);

    expect(screen.getByText("Utilizare în timp real")).toBeInTheDocument();
    expect(screen.getByText("CPU (medie pe 5 minute)")).toBeInTheDocument();
    expect(screen.getByText("100% înseamnă un nucleu CPU întreg")).toBeInTheDocument();
    expect(screen.getByText("Procese")).toBeInTheDocument();
    expect(screen.getByText("Memorie")).toBeInTheDocument();
    expect(screen.getByText("Fără limită")).toBeInTheDocument();
    expect(screen.getByText("42,5%")).toBeInTheDocument();
    expect(rawKeys()).toEqual([]);
  });
});
