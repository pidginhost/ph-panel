import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { render, screen } from "@testing-library/react";
import i18n from "@phpanel/core-shared/i18n";
import { DelegationStatusBadge } from "./DelegationStatusBadge";

beforeEach(async () => {
  await i18n.changeLanguage("en");
  vi.useFakeTimers({ toFake: ["Date"] });
  vi.setSystemTime(new Date("2026-11-14T10:05:00Z"));
});

afterEach(() => {
  vi.useRealTimers();
});

describe("DelegationStatusBadge", () => {
  it.each([
    ["pointed", "Pointed here"],
    ["partial", "Partly pointed"],
    ["not_pointed", "Not pointed here"],
    ["not_delegated", "No nameservers set"],
    ["unknown", "Unknown"],
  ] as const)("labels %s as text", (status, label) => {
    render(<DelegationStatusBadge status={status} checkedAt="2026-11-14T10:00:00Z" stale={false} />);

    expect(screen.getByText(label)).toBeInTheDocument();
    expect(screen.getByText("Checked 5 minutes ago")).toBeInTheDocument();
    expect(screen.queryByText("Checking...")).not.toBeInTheDocument();
  });

  it("notes a stale result is being checked again", () => {
    render(<DelegationStatusBadge status="pointed" checkedAt="2026-11-14T08:05:00Z" stale />);

    expect(screen.getByText("Pointed here")).toBeInTheDocument();
    expect(screen.getByText("Checked 2 hours ago")).toBeInTheDocument();
    expect(screen.getByText("Checking...")).toBeInTheDocument();
  });

  it.each([
    ["pointed", "Pointed here", "default"],
    ["partial", "Partly pointed", "secondary"],
    ["not_pointed", "Not pointed here", "destructive"],
    ["not_delegated", "No nameservers set", "destructive"],
    ["unknown", "Unknown", "outline"],
  ] as const)("colours %s with the panel's status colours", (status, label, variant) => {
    render(<DelegationStatusBadge status={status} checkedAt={null} stale={false} />);

    expect(screen.getByText(label)).toHaveAttribute("data-variant", variant);
  });

  it("counts whole minutes like the rest of the panel", () => {
    vi.setSystemTime(new Date("2026-11-14T10:05:50Z"));
    render(<DelegationStatusBadge status="pointed" checkedAt="2026-11-14T10:00:00Z" stale={false} />);

    expect(screen.getByText("Checked 5 minutes ago")).toBeInTheDocument();
  });

  it("shows a pending domain that was never checked", () => {
    render(<DelegationStatusBadge status="unknown" checkedAt={null} stale />);

    expect(screen.getByText("Unknown")).toBeInTheDocument();
    expect(screen.getByText("Checking...")).toBeInTheDocument();
    expect(screen.queryByText(/^Checked/)).not.toBeInTheDocument();
  });
});
