import { beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

const api = vi.hoisted(() => ({
  list: vi.fn(),
  create: vi.fn(),
  delete: vi.fn(),
  setSettings: vi.fn(),
}));

vi.mock("../../lib/api/account", () => ({ siteRules: api }));
vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }));

import { TooltipProvider } from "@phpanel/ui/components/tooltip";
import { SiteRulesTab } from "./SiteRulesTab";

function renderTab(canonicalAllowed = true) {
  return render(
    <TooltipProvider>
      <SiteRulesTab domainId="d1" domainName="example.com" canonicalAllowed={canonicalAllowed} />
    </TooltipProvider>,
  );
}

describe("SiteRulesTab", () => {
  beforeAll(() => {
    Element.prototype.hasPointerCapture ??= () => false;
    Element.prototype.setPointerCapture ??= () => {};
    Element.prototype.releasePointerCapture ??= () => {};
    Element.prototype.scrollIntoView ??= () => {};
  });

  beforeEach(() => {
    vi.clearAllMocks();
    api.list.mockResolvedValue({
      data: {
        rules: [
          { id: "r1", domain_id: "d1", kind: "header", path: "/*", name: "X-Frame-Options", value: "DENY" },
          { id: "r2", domain_id: "d1", kind: "front_controller", path: "/blog", value: "/blog/index.php" },
        ],
        asset_cache: true,
        canonical_name: "www",
      },
    });
  });

  it("does not offer to save defaults while the settings are loading", () => {
    api.list.mockReturnValueOnce(new Promise(() => {}));
    renderTab();
    expect(screen.queryByRole("button", { name: "Save" })).not.toBeInTheDocument();
  });

  it("lists the rules and the current settings", async () => {
    renderTab();
    expect(await screen.findByText("X-Frame-Options: DENY")).toBeInTheDocument();
    expect(screen.getByText("/blog/index.php")).toBeInTheDocument();
    expect(screen.getByRole("checkbox", { name: /cache images/i })).toBeChecked();
    expect(screen.getByRole("combobox", { name: "Preferred name" })).toHaveTextContent("www.example.com");
  });

  it("adds a blocked path", async () => {
    api.create.mockResolvedValue({ data: { id: "r3", domain_id: "d1", kind: "deny", path: "/private/*" } });
    renderTab();
    await screen.findByText("X-Frame-Options: DENY");
    await userEvent.click(screen.getByRole("combobox", { name: "Rule" }));
    await userEvent.click(await screen.findByRole("option", { name: "Blocked path" }));
    await userEvent.type(screen.getByLabelText("Path"), "/private/*");
    await userEvent.click(screen.getByRole("button", { name: /create/i }));
    await waitFor(() => expect(api.create).toHaveBeenCalledWith("d1", { kind: "deny", path: "/private/*" }));
    expect(await screen.findByText("/private/*")).toBeInTheDocument();
  });

  it("saves the settings", async () => {
    api.setSettings.mockResolvedValue({ data: {} });
    renderTab();
    await screen.findByText("X-Frame-Options: DENY");
    await userEvent.click(screen.getByRole("checkbox", { name: /cache images/i }));
    await userEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(api.setSettings).toHaveBeenCalledWith("d1", { asset_cache: false, canonical_name: "www" }));
  });

  it("locks the preferred name where it is not available", async () => {
    renderTab(false);
    await screen.findByText("X-Frame-Options: DENY");
    expect(screen.getByRole("combobox", { name: "Preferred name" })).toBeDisabled();
  });
});
