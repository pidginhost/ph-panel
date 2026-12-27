import { AccountKindContext } from "@phpanel/core-shared/lib/account-kind";
import { ApiError } from "@phpanel/core-shared/lib/api/client";
import i18n from "@phpanel/core-shared/i18n";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { MemoryRouter } from "react-router";
import { StaticSiteTab } from "./StaticSiteTab";

const api = vi.hoisted(() => ({
  change: vi.fn(),
  releases: vi.fn(),
  open: vi.fn(),
  state: vi.fn(),
  activate: vi.fn(),
  activateIncomplete: vi.fn(),
  earlierVersions: vi.fn(),
  keepEarlierVersions: vi.fn(),
  deleteEarlierVersions: vi.fn(),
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
const version = {
  id: "v1", files: 3, bytes: 20, note: "First", created_at: "2026-03-15T12:00:00Z",
  live: true, previous: false, stored_bytes: 0, incomplete: false,
};
const earlier = { ...version, id: "v2", live: false, note: "Second", stored_bytes: 2048 };
const on = { available: true, enabled: true, keep: 5, pending: false, versions: 12, bytes: 1048576 };
const off = { ...on, enabled: false, keep: 0, versions: 0, bytes: 0 };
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
  api.earlierVersions.mockResolvedValue({ data: off });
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

const setting = () => screen.findByRole("switch", { name: "Keep earlier versions" });

describe("earlier versions", () => {
  afterEach(() => {
    vi.useRealTimers();
  });

  it("offers the choice with the versions, for all sites of the subscription", async () => {
    api.keepEarlierVersions.mockResolvedValue({ data: { ...on, versions: 0, bytes: 0, pending: true } });
    setup();
    const choice = await setting();
    expect(choice).not.toBeChecked();
    expect(choice).toHaveAccessibleDescription(
      "Go back to one of the last 5 versions of each site without uploading it again. Earlier versions use the space of your subscription. Only files that changed are stored. The oldest are removed when space runs out. This does not replace a backup. This setting applies to all sites of the subscription.",
    );

    api.earlierVersions.mockResolvedValue({ data: { ...on, versions: 0, bytes: 0, pending: true } });
    fireEvent.click(choice);
    expect(await screen.findByText("The server has not confirmed this setting yet.")).toBeVisible();
    expect(await setting()).toBeChecked();
    expect(screen.getByText("No earlier versions yet. Each publish keeps the version it replaces.")).toBeVisible();
    expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument();
  });

  it("is not shown when the server does not keep versions", async () => {
    api.releases.mockResolvedValue({ data: [version] });
    api.earlierVersions.mockResolvedValue({
      data: { available: false, enabled: false, keep: 0, pending: false, versions: null, bytes: null },
    });
    setup();
    expect(await screen.findByText("First")).toBeVisible();
    await waitFor(() => expect(api.earlierVersions).toHaveBeenCalled());
    await act(async () => {});
    expect(screen.queryByText("Keep earlier versions")).not.toBeInTheDocument();
    expect(screen.queryByRole("switch")).not.toBeInTheDocument();
  });

  it("shows the versions when the choice cannot be loaded, and says so", async () => {
    api.releases.mockResolvedValue({ data: [version] });
    api.earlierVersions.mockRejectedValueOnce(new Error("down"));
    setup();
    expect(await screen.findByText("Could not load the setting for earlier versions.")).toBeVisible();
    expect(await screen.findByText("First")).toBeVisible();
    expect(screen.queryByRole("switch")).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    expect(await setting()).toBeVisible();
  });

  it("deletes the versions only after a confirmation with their number and space", async () => {
    api.earlierVersions.mockResolvedValue({ data: on });
    api.deleteEarlierVersions.mockResolvedValue({ data: { ...off, versions: 12, bytes: 1048576, pending: true } });
    setup();
    expect(await screen.findByText("12 earlier versions use 1 MB.")).toBeVisible();

    fireEvent.click(await setting());
    let modal = within(await screen.findByRole("alertdialog", { name: "Turn off earlier versions?" }));
    expect(modal.getByText("12 earlier versions are deleted and 1 MB of space is freed.")).toBeVisible();
    expect(modal.getByText(/applies to all sites of this subscription/)).toBeVisible();
    fireEvent.click(modal.getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(api.deleteEarlierVersions).not.toHaveBeenCalled();
    expect(await setting()).toBeChecked();

    fireEvent.click(await setting());
    modal = within(await screen.findByRole("alertdialog"));
    api.earlierVersions.mockResolvedValue({ data: { ...off, versions: 12, bytes: 1048576, pending: true } });
    fireEvent.click(modal.getByRole("button", { name: "Turn off and delete" }));
    expect(await screen.findByText("Earlier versions are still being deleted. Their space is freed when this is done.")).toBeVisible();
    expect(api.deleteEarlierVersions).toHaveBeenCalledTimes(1);
    expect(await setting()).not.toBeChecked();
  });

  it("says that all versions are deleted when their number is unknown", async () => {
    api.earlierVersions.mockResolvedValue({ data: { ...on, versions: null, bytes: null } });
    setup();
    expect(await screen.findByText("The number of earlier versions is not known right now.")).toBeVisible();
    fireEvent.click(await setting());
    const modal = within(await screen.findByRole("alertdialog"));
    expect(
      modal.getByText("All earlier versions of all sites of this subscription are deleted. We cannot show how many there are right now."),
    ).toBeVisible();
  });

  it.each([0, null])("does not speak of a deletion when off is not confirmed and the number is %s", async (versions) => {
    api.earlierVersions.mockResolvedValue({ data: { ...off, versions, bytes: versions, pending: true } });
    setup();
    expect(await screen.findByText("The server has not confirmed this setting yet.")).toBeVisible();
    expect(screen.queryByText(/being deleted/)).not.toBeInTheDocument();
  });

  it("confirms a deletion only with numbers read after it was asked for", async () => {
    api.earlierVersions.mockResolvedValue({ data: { ...on, versions: 0, bytes: 0 } });
    setup();
    const choice = await setting();
    let answer!: (value: unknown) => void;
    api.earlierVersions.mockReturnValue(new Promise((resolve) => { answer = resolve; }));
    fireEvent.click(choice);
    const modal = within(await screen.findByRole("alertdialog"));
    expect(modal.getByText(/^All earlier versions of all sites/)).toBeVisible();
    expect(modal.getByRole("button", { name: "Turn off and delete" })).toBeEnabled();

    await act(async () => answer({ data: on }));
    expect(modal.getByText("12 earlier versions are deleted and 1 MB of space is freed.")).toBeVisible();
  });

  it("says that versions made meanwhile are deleted too when there are none now", async () => {
    api.earlierVersions.mockResolvedValue({ data: { ...on, versions: 0, bytes: 0 } });
    setup();
    fireEvent.click(await setting());
    const modal = within(await screen.findByRole("alertdialog"));
    expect(
      await modal.findByText("There are no earlier versions right now. Any that exist when you confirm are deleted."),
    ).toBeVisible();
    expect(modal.getByRole("button", { name: "Turn off and delete" })).toBeEnabled();
  });

  it("says where versions are when hosting is off for the site", () => {
    setup({ enabled: false });
    expect(
      screen.getByText("Earlier versions of this site may still use space. Turn on static hosting to see or delete them."),
    ).toBeVisible();
  });

  it("does not show an old number in the confirmation", async () => {
    api.earlierVersions.mockResolvedValueOnce({ data: on });
    setup();
    await screen.findByText("12 earlier versions use 1 MB.");
    api.earlierVersions.mockRejectedValue(new Error("down"));
    fireEvent.click(await setting());
    const modal = within(await screen.findByRole("alertdialog"));
    expect(await modal.findByText(/^All earlier versions of all sites/)).toBeVisible();
  });

  it("names the reason when the choice is refused, and reads what is stored", async () => {
    api.keepEarlierVersions.mockRejectedValue(new ApiError("cannot serve static sites", "node_unsupported", 409));
    setup();
    const choice = await setting();
    api.earlierVersions.mockResolvedValue({ data: { ...off, available: false, versions: null, bytes: null } });
    fireEvent.click(choice);
    expect(await screen.findByText("This server cannot keep earlier versions yet.")).toBeVisible();
    await waitFor(() => expect(screen.queryByRole("switch")).not.toBeInTheDocument());
    expect(screen.getByText("This server cannot keep earlier versions yet.")).toBeVisible();
    expect(screen.queryByText("cannot serve static sites")).not.toBeInTheDocument();
  });

  it("asks less and less often until the server confirms, then reads the versions again", async () => {
    vi.useFakeTimers();
    const deleting = { ...off, versions: 3, bytes: 30, pending: true };
    api.earlierVersions.mockResolvedValue({ data: deleting });
    setup();
    await act(() => vi.advanceTimersByTimeAsync(0));
    expect(api.earlierVersions).toHaveBeenCalledTimes(1);
    await act(() => vi.advanceTimersByTimeAsync(4900));
    expect(api.earlierVersions).toHaveBeenCalledTimes(1);
    await act(() => vi.advanceTimersByTimeAsync(200));
    expect(api.earlierVersions).toHaveBeenCalledTimes(2);
    await act(() => vi.advanceTimersByTimeAsync(9000));
    expect(api.earlierVersions).toHaveBeenCalledTimes(2);
    await act(() => vi.advanceTimersByTimeAsync(10 * 60_000));
    const asked = api.earlierVersions.mock.calls.length;
    expect(asked).toBeGreaterThan(10);
    expect(asked).toBeLessThan(16);

    expect(api.releases).toHaveBeenCalledTimes(1);
    api.earlierVersions.mockResolvedValue({ data: off });
    await act(() => vi.advanceTimersByTimeAsync(60_000));
    expect(screen.queryByText(/still being deleted/)).not.toBeInTheDocument();
    expect(api.releases).toHaveBeenCalledTimes(2);
    const settled = api.earlierVersions.mock.calls.length;
    await act(() => vi.advanceTimersByTimeAsync(10 * 60_000));
    expect(api.earlierVersions).toHaveBeenCalledTimes(settled);
  });

  it("shows the space of each version and tells versions of one day apart", async () => {
    api.releases.mockResolvedValue({
      data: [version, { ...earlier, note: "", incomplete: true }, { ...earlier, id: "v3", note: "Old", stored_bytes: 0 }],
    });
    setup();
    const rows = await screen.findAllByRole("listitem");
    expect(rows[0]).not.toHaveTextContent("of your space");
    expect(rows[1]).toHaveTextContent("takes 2 KB of your space");
    expect(rows[1]).toHaveTextContent("Incomplete");
    expect(rows[1]).toHaveTextContent(
      new Date(version.created_at).toLocaleString("en", { dateStyle: "medium", timeStyle: "short" }),
    );
    // A server that does not store only the changes reports nothing for it.
    expect(rows[2]).not.toHaveTextContent("of your space");
    expect(rows[2]).not.toHaveTextContent("Incomplete");
  });

  it("lists what an incomplete version lacks and asks again before accepting it", async () => {
    const paths = ["<img src=x onerror=alert(1)>.html", "a\u202elmth.\u001b[31m"];
    api.releases.mockResolvedValue({ data: [version, { ...earlier, incomplete: true }] });
    api.activate.mockRejectedValue(
      new ApiError("Some files", "revision_incomplete", 422, undefined, { count: 23, paths, line: 0, message: "Some files are gone." }),
    );
    api.activateIncomplete.mockResolvedValue({ data: version });
    setup();
    async function refuse() {
      fireEvent.click(await screen.findByRole("button", { name: "Make live" }));
      const first = within(await screen.findByRole("alertdialog", { name: "Make live" }));
      expect(first.getByText(/'Second' is incomplete/)).toBeVisible();
      fireEvent.click(first.getByRole("button", { name: "Make live" }));
      return await screen.findByRole("alertdialog", { name: "Make an incomplete version live?" });
    }
    let modal = await refuse();
    expect(modal).toHaveTextContent("23 files are affected.");
    expect(within(modal).getAllByRole("listitem").map((row) => row.textContent)).toEqual([
      "<img src=x onerror=alert(1)>.html",
      "a\\u202elmth.\\u001b[31m",
      "and 21 more",
    ]);
    expect(modal.querySelector("img")).toBeNull();
    fireEvent.click(within(modal).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(api.activateIncomplete).not.toHaveBeenCalled();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();

    modal = await refuse();
    fireEvent.click(within(modal).getByRole("button", { name: "Make live anyway" }));
    await waitFor(() => expect(api.activateIncomplete).toHaveBeenCalledWith("domain", "v2"));
    expect(api.activateIncomplete).toHaveBeenCalledTimes(1);
  });

  it("asks again also when no file is named", async () => {
    api.releases.mockResolvedValue({ data: [version, earlier] });
    api.activate.mockRejectedValue(
      new ApiError("Some files", "revision_incomplete", 422, undefined, { count: 0, paths: [], line: 0, message: "Marked." }),
    );
    setup();
    fireEvent.click(await screen.findByRole("button", { name: "Make live" }));
    fireEvent.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: "Make live" }));
    const modal = await screen.findByRole("alertdialog", { name: "Make an incomplete version live?" });
    expect(modal).not.toHaveTextContent("affected");
    expect(within(modal).queryByRole("listitem")).not.toBeInTheDocument();
    expect(within(modal).getByRole("button", { name: "Make live anyway" })).toBeEnabled();
  });

  it("is translated, with the approved Romanian text", async () => {
    api.releases.mockResolvedValue({ data: [version, { ...earlier, incomplete: true }] });
    api.earlierVersions.mockResolvedValue({ data: { ...on, versions: 20 } });
    await i18n.changeLanguage("ro");
    try {
      setup({ unlinked_parked: [] });
      const choice = await screen.findByRole("switch", { name: "Păstrează versiunile anterioare" });
      expect(choice).toHaveAccessibleDescription(
        "Poți reveni la una dintre ultimele 5 versiuni ale fiecărui site fără să o încarci din nou. Versiunile anterioare folosesc spațiul abonamentului tău. Se păstrează doar fișierele modificate. Când spațiul se termină, cele mai vechi se șterg. Nu înlocuiesc un backup. Setarea se aplică tuturor site-urilor din abonament.",
      );
      expect(screen.getByText("20 de versiuni anterioare ocupă 1 MB.")).toBeVisible();
      expect(await screen.findByText("Incompletă")).toBeVisible();
      fireEvent.click(choice);
      expect(await screen.findByText("Se șterg 20 de versiuni anterioare și se eliberează 1 MB.")).toBeVisible();
      expect(rawKeys()).toEqual([]);
    } finally {
      await i18n.changeLanguage("en");
    }
  });
});
