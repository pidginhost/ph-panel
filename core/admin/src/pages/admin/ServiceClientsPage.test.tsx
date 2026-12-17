import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { expect, it, vi } from "vitest";
import "@phpanel/core-shared/i18n";
import { ServiceClientsPage } from "./ServiceClientsPage";

vi.mock("@phpanel/core-shared/stores/auth.store", () => ({
  useAuthStore: () => ({ id: "owner" }),
}));

const patch = vi.hoisted(() => vi.fn());
const post = vi.hoisted(() => vi.fn());
vi.mock("../../lib/api/admin", () => ({
  nodes: { list: "nodes" }, plans: { list: "plans" }, resellers: { list: "resellers" },
}));
vi.mock("@phpanel/core-shared/lib/api/client", () => ({
  apiGet: async () => ({ data: [{
    id: "c", name: "Portal", reseller_id: "r", plan_id: "p", paused: false,
    removals_per_hour: 20, site_removals_per_hour: 100, credentials: [],
  }, {
    id: "d", name: "Direct portal", owner_id: "owner", node_id: "n1", plan_id: "own", additional_plan_ids: [],
    paused: false, credentials: [],
  }] }),
  apiPost: post, apiPatch: patch, apiDelete: vi.fn(),
  fetchAllPages: async (key: string) => key === "nodes" ? [
    { id: "n1", name: "Static one", node_type: "static", status: "active" },
    { id: "n4", name: "Revoked", node_type: "static", status: "active", revoked_at: "2026-01-01T10:00:00Z" },
    { id: "n2", name: "Unavailable", node_type: "static", status: "disabled" },
    { id: "n3", name: "Hosting", node_type: "hosting", status: "active" },
  ] : key === "resellers" ? [
    { id: "r", username: "active reseller", status: "active" },
    { id: "d", username: "disabled reseller", status: "suspended" },
  ] : [
    { id: "big", created_by: "owner", kind: "static", name: "Big" },
    { id: "own", created_by: "owner", kind: "static", name: "Owner plan" },
    { id: "p", created_by: "r", kind: "static", name: "Static" },
    { id: "p2", created_by: "d", kind: "static", name: "Other" },
    { id: "p3", created_by: "r", kind: "hosting", name: "Hosting" },
  ],
}));

it("restricts plans to the chosen active reseller and hides a newly issued credential on request", async () => {
  const user = userEvent.setup();
  render(<ServiceClientsPage />);
  await screen.findByText("Portal");
  await user.selectOptions(screen.getByLabelText("Provider"), "reseller");
  const [, reseller, plan] = screen.getAllByRole("combobox");
  expect(within(reseller).queryByText("disabled reseller")).toBeNull();
  await user.selectOptions(reseller, "r");
  expect(plan).not.toBeInTheDocument();
  const options = within(screen.getAllByRole("combobox")[2]).getAllByRole("option");
  expect(options.map(o => o.textContent)).toEqual(["—", "Static"]);
  post.mockResolvedValue({ data: { secret: "test-secret" } });
  await user.type(screen.getAllByPlaceholderText("192.0.2.1/32")[0], "192.0.2.1, 2001:db8::1");
  await user.click(screen.getAllByRole("button", { name: "Issue key" })[0]);
  expect(post).toHaveBeenCalledWith("/api/admin/service-clients/c/credentials", {
    allowed_cidrs: ["192.0.2.1", "2001:db8::1"], expires_at: null,
  });
  expect(await screen.findByText("test-secret")).toBeVisible();
  await user.click(screen.getByRole("button", { name: "Hide key" }));
  expect(screen.queryByText("test-secret")).toBeNull();
});

it("submits only an active static node and an owner plan for direct billing", async () => {
  const user = userEvent.setup();
  render(<ServiceClientsPage />);
  await screen.findByText("Portal");
  const node = screen.getByLabelText("Static node");
  expect(within(node).getAllByRole("option").map(o => o.textContent)).toEqual(["—", "Static one"]);
  const plan = screen.getByLabelText("Your static plan");
  expect(within(plan).getAllByRole("option").map(o => o.textContent)).toEqual(["—", "Big", "Owner plan"]);
  await user.selectOptions(node, "n1");
  await user.selectOptions(plan, "own");
  await user.type(screen.getByLabelText("Name"), "Direct");
  await user.click(screen.getByRole("button", { name: "Create integration" }));
  expect(post).toHaveBeenCalledWith("/api/admin/service-clients", {
    name: "Direct", node_id: "n1", plan_id: "own",
  });
});

it("grants one additional owner plan without exposing the reseller plans", async () => {
  const user = userEvent.setup();
  render(<ServiceClientsPage />);
  const section = within(await screen.findByRole("group", { name: "Additional static plans" }));
  expect(section.getAllByRole("checkbox")).toHaveLength(1);
  await user.click(section.getByLabelText("Big"));
  await user.click(section.getByRole("button", { name: "Save plans" }));
  expect(patch).toHaveBeenCalledWith("/api/admin/service-clients/d", { additional_plan_ids: ["big"] });
});
