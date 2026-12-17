/**
 * ReviewStep tests.
 *
 * The review exists so an operator sees what the archive actually contained
 * before an account is created from it. A step that quietly dropped a resource
 * class, or hid the parser's warnings, would send them into a migration they
 * believe they approved.
 */

import { describe, expect, it, vi, beforeEach } from "vitest";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { ReviewStep } from "@phpanel/core-shared/components/cpanel/ReviewStep";
import type { CpanelMigrationPlan } from "@phpanel/core-shared/lib/api/cpanel-migrations";

const onApply = vi.fn();

const plan: CpanelMigrationPlan = {
  username: "bob",
  main_domain: "example.com",
  domains: [
    { name: "example.com", type: "main", document_root: "public_html" },
    { name: "shop.example.com", type: "addon", document_root: "public_html/shop" },
  ],
  databases: [
    { name: "bob_wp", engine: "mysql" },
    { name: "bob_stats", engine: "postgresql" },
  ],
  email_accounts: [{ address: "info@example.com", quota_mb: 250 }],
  forwarders: [{ source: "sales@example.com", destination: "info@example.com" }],
  dns_zones: ["example.com"],
  warnings: ["subdomain blog.example.com has no document root and was skipped"],
};

beforeEach(() => onApply.mockReset());

describe("ReviewStep", () => {
  it("lists every resource class the plan found", () => {
    render(<ReviewStep plan={plan} onApply={onApply} />);

    // example.com is both the main domain and a DNS zone, so it legitimately
    // appears twice; asserting a single match would be asserting a bug.
    expect(screen.getAllByText("example.com")).toHaveLength(2);
    expect(screen.getByText("shop.example.com")).toBeInTheDocument();
    expect(screen.getByText("bob_wp")).toBeInTheDocument();
    expect(screen.getByText("bob_stats")).toBeInTheDocument();
    expect(screen.getByText("info@example.com")).toBeInTheDocument();
    expect(screen.getByText(/sales@example\.com/)).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: /dns zones/i })).toBeInTheDocument();
  });

  it("surfaces parser warnings rather than hiding them", () => {
    render(<ReviewStep plan={plan} onApply={onApply} />);
    expect(
      screen.getByText(/blog\.example\.com has no document root and was skipped/i),
    ).toBeInTheDocument();
  });

  it("requires an explicit apply", async () => {
    // Rendering the plan must not provision anything on its own: the phase
    // exists to collect a decision, not to announce one already taken.
    const user = userEvent.setup();
    render(<ReviewStep plan={plan} onApply={onApply} />);

    expect(onApply).not.toHaveBeenCalled();
    await user.click(screen.getByRole("button", { name: /create the account/i }));
    expect(onApply).toHaveBeenCalledTimes(1);
  });

  it("says plainly that passwords will not carry over", () => {
    render(<ReviewStep plan={plan} onApply={onApply} />);
    expect(screen.getByText(/passwords are not carried over/i)).toBeInTheDocument();
  });

  it("renders an empty class without inventing rows", () => {
    render(
      <ReviewStep
        plan={{ username: "bob", main_domain: "example.com", domains: [], databases: [] }}
        onApply={onApply}
      />,
    );
    expect(screen.getAllByText(/none found/i).length).toBeGreaterThan(0);
  });

  it("reports each site's .htaccess rules with what the panel does about them", () => {
    render(
      <ReviewStep
        plan={{
          ...plan,
          htaccess: [
            {
              domain: "shop.example.com",
              file: "public_html/shop/.htaccess",
              line: 3,
              directive: "Redirect",
              text: "Redirect 301 /old https://shop.example.com/new",
              status: "equivalent",
              feature: "redirect",
            },
            {
              domain: "shop.example.com",
              file: "public_html/shop/big/.htaccess",
              line: 0,
              directive: "",
              text: "",
              status: "unsupported",
              feature: "not_checked",
            },
          ],
        }}
        onApply={onApply}
      />,
    );
    expect(screen.getByRole("heading", { name: /\.htaccess rules/i })).toBeInTheDocument();
    expect(screen.getByText("public_html/shop/.htaccess:3")).toBeInTheDocument();
    expect(screen.getByText("Redirect 301 /old https://shop.example.com/new")).toBeInTheDocument();
    expect(screen.getByText(/exact equivalent/i)).toBeInTheDocument();
    expect(screen.getByText(/redirect on the domain page/i)).toBeInTheDocument();
    expect(screen.getByText(/the file was not checked/i)).toBeInTheDocument();
  });
});
