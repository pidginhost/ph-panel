import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { expect, it, vi } from "vitest";
import "@phpanel/core-shared/i18n";
import { ServiceClientsPage } from "./ServiceClientsPage";

const post = vi.hoisted(() => vi.fn());
vi.mock("../../lib/api/admin", () => ({
  plans: { list: "plans" }, resellers: { list: "resellers" },
}));
vi.mock("@phpanel/core-shared/lib/api/client", () => ({
  apiGet: async () => ({ data: [{
    id: "c", name: "Portal", reseller_id: "r", plan_id: "p", paused: false,
    removals_per_hour: 20, site_removals_per_hour: 100, credentials: [],
  }] }),
  apiPost: post, apiPatch: vi.fn(), apiDelete: vi.fn(),
  fetchAllPages: async (key: string) => key === "resellers" ? [
    { id: "r", username: "active reseller", status: "active" },
    { id: "d", username: "disabled reseller", status: "suspended" },
  ] : [
    { id: "p", created_by: "r", kind: "static", name: "Static" },
    { id: "p2", created_by: "d", kind: "static", name: "Other" },
    { id: "p3", created_by: "r", kind: "hosting", name: "Hosting" },
  ],
}));

it("restricts plans to the chosen active reseller and hides a newly issued credential on request", async () => {
  const user = userEvent.setup();
  render(<ServiceClientsPage />);
  await screen.findByText("Portal");
  const [reseller, plan] = screen.getAllByRole("combobox");
  expect(within(reseller).queryByText("disabled reseller")).toBeNull();
  await user.selectOptions(reseller, "r");
  expect(plan).not.toBeInTheDocument();
  const options = within(screen.getAllByRole("combobox")[1]).getAllByRole("option");
  expect(options.map(o => o.textContent)).toEqual(["—", "Static"]);
  post.mockResolvedValue({ data: { secret: "test-secret" } });
  await user.type(screen.getByPlaceholderText("192.0.2.1/32"), "192.0.2.1, 2001:db8::1");
  await user.click(screen.getByRole("button", { name: "Issue key" }));
  expect(post).toHaveBeenCalledWith("/api/admin/service-clients/c/credentials", {
    allowed_cidrs: ["192.0.2.1", "2001:db8::1"], expires_at: null,
  });
  expect(await screen.findByText("test-secret")).toBeVisible();
  await user.click(screen.getByRole("button", { name: "Hide key" }));
  expect(screen.queryByText("test-secret")).toBeNull();
});
