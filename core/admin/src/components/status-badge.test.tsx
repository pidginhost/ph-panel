// core/shared has no test runner, so the admin suite covers the shared StatusBadge.

import { render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it } from "vitest";
import i18n from "@phpanel/core-shared/i18n";
import { ShieldOff } from "lucide-react";
import { StatusBadge, statusLabel } from "@phpanel/core-shared/components/ui/status-badge";

afterEach(async () => {
  await i18n.changeLanguage("en");
});

describe("StatusBadge", () => {
  it.each([
    ["active", "Active", "default"],
    ["success", "Completed", "default"],
    ["completed", "Completed", "default"],
    ["sent", "Sent", "default"],
    ["healthy", "Healthy", "default"],
    ["running", "Running", "secondary"],
    ["provisioning", "Provisioning", "secondary"],
    ["started", "Started", "secondary"],
    ["resolved", "Resolved", "secondary"],
    ["configuring", "Configuring", "secondary"],
    ["warning", "Warning", "warning"],
    ["degraded", "Degraded", "warning"],
    ["pending", "Pending", "outline"],
    ["pending_dns", "Waiting for DNS", "outline"],
    ["queued", "Queued", "outline"],
    ["canceled", "Canceled", "outline"],
    ["disabled", "Disabled", "outline"],
    ["inactive", "Inactive", "outline"],
    ["deleted", "Deleted", "outline"],
    ["suspended", "Suspended", "destructive"],
    ["failed", "Failed", "destructive"],
    ["error", "Error", "destructive"],
    ["dead", "Gave up", "destructive"],
    ["firing", "Firing", "destructive"],
  ])("shows %s as %s in the %s colour", (status, label, variant) => {
    render(<StatusBadge status={status} />);
    expect(screen.getByText(label)).toHaveAttribute("data-variant", variant);
  });

  it("shows a status it does not know in readable words", () => {
    render(<StatusBadge status="needs_manual_review" />);
    expect(screen.getByText("Needs manual review")).toHaveAttribute("data-variant", "outline");
  });

  it("shows the placeholder when there is no status", () => {
    render(<StatusBadge status="" />);
    expect(screen.getByText("-")).toHaveAttribute("data-variant", "outline");
  });

  it("keeps the colour when the page supplies its own wording", () => {
    render(<StatusBadge status="failed" label="Import failed" className="text-xs" />);
    const badge = screen.getByText("Import failed");
    expect(badge).toHaveAttribute("data-variant", "destructive");
    expect(badge).toHaveClass("text-xs");
  });

  it("puts a decorative icon before the wording", () => {
    render(<StatusBadge status="error" label="Revoked" icon={ShieldOff} />);
    const badge = screen.getByText("Revoked");
    expect(badge).toHaveAttribute("data-variant", "destructive");
    expect(badge.querySelector("svg")).toHaveAttribute("aria-hidden", "true");
  });

  it("follows the panel language", async () => {
    await i18n.changeLanguage("ro");
    render(<StatusBadge status="suspended" />);
    expect(screen.getByText("Suspendat")).toBeInTheDocument();
    expect(statusLabel("pending")).toBe("În așteptare");
    expect(statusLabel("degraded")).toBe("Degradat");
    expect(statusLabel("needs_review")).toBe("Needs review");
  });

  it("has a translation for every status in both languages", () => {
    const statuses = Object.keys(i18n.getResourceBundle("en", "translation"))
      .filter((key) => key.startsWith("status."));
    expect(statuses.length).toBeGreaterThanOrEqual(24);
    for (const key of statuses) expect(i18n.exists(key, { lng: "ro", fallbackLng: [] })).toBe(true);
  });
});
