import { AccountKindContext } from "@phpanel/core-shared/lib/account-kind";
import { beforeEach, expect, it, vi } from "vitest";
import { fireEvent, render, screen, within } from "@testing-library/react";
import { MemoryRouter } from "react-router";
import { StaticSiteTab } from "./StaticSiteTab";

const api = vi.hoisted(() => ({
  change: vi.fn(),
  releases: vi.fn(),
  open: vi.fn(),
  state: vi.fn(),
  activate: vi.fn(),
  remove: vi.fn(),
  disable: vi.fn(),
  upload: vi.fn(),
  list: vi.fn(),
}));
vi.mock("../../lib/api/static-sites", () => ({ staticSites: api }));
vi.mock("../../lib/api/account", () => ({ domains: { list: api.list } }));
vi.mock("@phpanel/core-shared/lib/api/static-deploys", () => ({ uploadStaticDeploy: api.upload }));
const initial = {
  available: true,
  enabled: true,
  spa_mode: "auto" as const,
  document_root: "public_html",
  live: null,
  settings: null,
  warning: "",
  unlinked_parked: ["extra.example"],
  limits: { archive_bytes: 100, extracted_bytes: 200, entries: 50, slice_bytes: 10 },
};
const version = { id: "v1", files: 3, bytes: 20, note: "First", created_at: "2026-03-15T12:00:00Z", live: true };
const changed = vi.fn();
function setup(props: Partial<React.ComponentProps<typeof StaticSiteTab>["status"]> = {}) {
  render(
    <MemoryRouter>
      <StaticSiteTab id="domain" status={{ ...initial, ...props }} onChange={changed} />
    </MemoryRouter>,
  );
}

beforeEach(() => {
  vi.clearAllMocks();
  api.list.mockResolvedValue({ data: [{ id: "extra", name: "extra.example", type: "parked" }] });
  api.releases.mockResolvedValue({ data: [] });
  api.open.mockResolvedValue({ data: { id: "upload" } });
  api.upload.mockResolvedValue({ id: "upload", state: "applying", notices: [] });
  api.disable.mockResolvedValue({ data: { releases_deleted: true } });
});

it("explains why an installed app blocks enabling the site", async () => {
  api.change.mockRejectedValue(new Error("Uninstall WordPress first"));
  setup({ enabled: false });
  fireEvent.click(screen.getByRole("button", { name: "Turn on static hosting" }));
  expect(await screen.findByText("Uninstall WordPress first")).toBeVisible();
});

it("keeps the previous site until the deploy is live and links unlinked parked domains", async () => {
  setup();
  expect(screen.getByText(/until the first successful deploy/i)).toBeVisible();
  expect(await screen.findByRole("link", { name: "extra.example" })).toHaveAttribute("href", "/domains/extra");
  api.state.mockResolvedValue({ data: { state: "active", notices: [] } });
  fireEvent.change(screen.getByLabelText("Site archive"), { target: { files: [new File(["abc"], "site.zip")] } });
  expect(await screen.findByText("Publishing...")).toBeVisible();
  expect(await screen.findByText("Version published", {}, { timeout: 4000 })).toBeVisible();
  expect(api.state).toHaveBeenCalledWith("domain", "upload");
  expect(changed).toHaveBeenCalled();
});

it("names the configuration line and the reason", async () => {
  setup();
  api.upload.mockResolvedValue({
    state: "failed",
    error: { code: "config_invalid", line: 7, message: "Bad source" },
    notices: [],
  });
  fireEvent.change(screen.getByLabelText("Site archive"), { target: { files: [new File(["abc"], "site.zip")] } });
  expect(await screen.findByText(/pidgin.toml.*7.*Bad source/)).toBeVisible();
});

it("respects file settings, and asks before activating, deleting or turning off", async () => {
  api.releases.mockResolvedValue({ data: [version, { ...version, id: "v2", live: false, note: "Second" }] });
  api.activate.mockResolvedValue({ data: version });
  api.remove.mockResolvedValue({});
  setup({
    live: version,
    settings: { spa: { source: "file", value: true }, has_file: true, redirects: 0, header_rules: 0, not_found: "" },
  });
  expect(screen.getByRole("combobox", { name: "Client-side routing" })).toBeDisabled();
  expect(screen.getByText(/pidgin.toml/)).toBeVisible();
  for (const [label, method] of [
    ["Make live", api.activate],
    ["Delete version", api.remove],
    ["Turn off static hosting", api.disable],
  ] as const) {
    fireEvent.click(await screen.findByRole("button", { name: label }));
    const modal = within(await screen.findByRole("alertdialog"));
    expect(method).not.toHaveBeenCalled();
    if (method === api.disable) fireEvent.click(modal.getByLabelText("Delete all versions"));
    fireEvent.click(modal.getByRole("button", { name: label }));
    expect(method).toHaveBeenCalledWith("domain", method === api.disable ? true : "v2");
  }
});

it("does not offer to turn off hosting on a static account", async () => {
  render(
    <MemoryRouter>
      <AccountKindContext value="static">
        <StaticSiteTab id="domain" status={{ ...initial, unlinked_parked: [] }} onChange={changed} />
      </AccountKindContext>
    </MemoryRouter>,
  );
  expect(await screen.findByText("No versions uploaded yet.")).toBeVisible();
  expect(screen.queryByRole("button", { name: "Turn off static hosting" })).not.toBeInTheDocument();
});
