/**
 * The stored clone URL is history, not the current remote on the node.
 */

import { describe, expect, it, vi, beforeEach } from "vitest";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { toast } from "sonner";

const { mockList, mockCreate, mockPull, mockDeploy, mockDelete } = vi.hoisted(() => ({
  mockList: vi.fn(), mockCreate: vi.fn(), mockPull: vi.fn(), mockDeploy: vi.fn(), mockDelete: vi.fn(),
}));

vi.mock("../../lib/api/account", () => ({
  gitRepositories: { list: mockList, create: mockCreate, pull: mockPull, deploy: mockDeploy, delete: mockDelete },
}));

vi.mock("sonner", () => ({
  toast: { success: vi.fn(), error: vi.fn() },
}));

import { TooltipProvider } from "@phpanel/ui/components/tooltip";
import i18n from "@phpanel/core-shared/i18n";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";
import { GitPage } from "./GitPage";

function renderPage() {
  return render(
    <TooltipProvider>
      <GitPage />
    </TooltipProvider>,
  );
}

function repo(id: string, name: string, cloneURL: string) {
  return {
    id, account_id: "a1", name, repo_path: `repositories/${name}`, clone_url: cloneURL,
    deploy_path: "", default_branch: "main", last_commit: "", last_commit_message: "",
    created_at: "2026-10-01T00:00:00Z", updated_at: "2026-10-01T00:00:00Z",
  };
}

beforeEach(() => {
  vi.clearAllMocks();
  mockList.mockResolvedValue({
    data: [
      repo("r1", "legacy", "git://example.com/legacy.git"),
      repo("r2", "site", "https://example.com/site.git"),
      repo("r3", "uppercase", "GIT://example.com/uppercase.git"),
      repo("r4", "local", ""),
    ],
  });
});

describe("GitPage remote transport notice", () => {
  it("identifies historical git:// clones without diagnosing the current remote", async () => {
    renderPage();

    await waitFor(() => expect(screen.getByText("repositories/site")).toBeInTheDocument());
    expect(screen.getAllByText("Originally cloned from git://")).toHaveLength(2);
    for (const name of ["legacy", "uppercase"]) {
      expect(screen.getByText(`repositories/${name}`).closest("td")).toHaveTextContent("Originally cloned from git://");
    }
    for (const name of ["site", "local"]) {
      expect(screen.getByText(`repositories/${name}`).closest("td")).not.toHaveTextContent("Originally cloned from git://");
    }
    expect(screen.queryByText("Pulls need an https:// remote")).not.toBeInTheDocument();
  });

  it("allows a repaired legacy repository to pull while retaining its clone history", async () => {
    const updated = { ...repo("r1", "legacy", "git://example.com/legacy.git"), last_commit: "abc1234" };
    mockPull.mockResolvedValue({ data: updated });
    renderPage();

    const row = (await screen.findByText("repositories/legacy")).closest("tr")!;
    await userEvent.click(within(row).getByRole("button", { name: "Pull" }));

    await waitFor(() => expect(mockPull).toHaveBeenCalledWith("r1"));
    expect(await within(row).findByText("abc1234")).toBeInTheDocument();
    expect(within(row).getByText("Originally cloned from git://")).toBeInTheDocument();
    expect(within(row).getByRole("button", { name: "Pull" })).toBeEnabled();
  });
});

describe("GitPage delete", () => {
  it.each(["Cancel", "Escape"])("returns focus to the repository after %s", async (dismiss) => {
    const user = userEvent.setup();
    renderPage();

    const row = (await screen.findByText("repositories/site")).closest("tr")!;
    const trigger = within(row).getByRole("button", { name: "Delete" });
    await user.click(trigger);
    const dialog = await screen.findByRole("alertdialog");
    await waitFor(() => expect(within(dialog).getByRole("button", { name: "Cancel" })).toHaveFocus());

    if (dismiss === "Cancel") {
      await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
    } else {
      await user.keyboard("{Escape}");
    }

    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    await waitFor(() => expect(trigger).toHaveFocus());
    expect(mockDelete).not.toHaveBeenCalled();
  });

  // Deleting removes the repository from the node, so one click must not do it.
  it("deletes a repository only after confirmation", async () => {
    const user = userEvent.setup();
    mockDelete.mockResolvedValue({});
    renderPage();

    const row = (await screen.findByText("repositories/site")).closest("tr")!;
    await user.click(within(row).getByRole("button", { name: "Delete" }));
    const dialog = await screen.findByRole("alertdialog");
    expect(dialog).toHaveTextContent("Delete repository site?");
    expect(mockDelete).not.toHaveBeenCalled();

    await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(mockDelete).not.toHaveBeenCalled();

    await user.click(within(row).getByRole("button", { name: "Delete" }));
    await user.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: "Delete" }));
    await waitFor(() => expect(mockDelete).toHaveBeenCalledExactlyOnceWith("r2"));
    await waitFor(() => expect(screen.queryByText("repositories/site")).not.toBeInTheDocument());
  });

  it("keeps a failed deletion available for another confirmed attempt", async () => {
    const user = userEvent.setup();
    mockDelete.mockRejectedValueOnce(new Error("Node unavailable")).mockResolvedValue({});
    renderPage();

    const row = (await screen.findByText("repositories/site")).closest("tr")!;
    await user.click(within(row).getByRole("button", { name: "Delete" }));
    await user.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: "Delete" }));

    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("Node unavailable"));
    expect(screen.getByText("repositories/site")).toBeInTheDocument();
    // The dialog stays open on a failure, so the retry is one click away.
    const retry = screen.getByRole("alertdialog");
    await waitFor(() => expect(within(retry).getByRole("button", { name: "Delete" })).toBeEnabled());
    expect(mockDelete).toHaveBeenCalledExactlyOnceWith("r2");
    await user.click(within(retry).getByRole("button", { name: "Delete" }));

    await waitFor(() => expect(screen.queryByText("repositories/site")).not.toBeInTheDocument());
    expect(mockDelete).toHaveBeenNthCalledWith(2, "r2");
    expect(screen.getByText("repositories/legacy")).toBeInTheDocument();
  });
});

describe("GitPage loading", () => {
  it("shows the error with a retry instead of an empty list", async () => {
    mockList.mockRejectedValueOnce(new Error("boom"));
    const user = userEvent.setup();
    renderPage();

    expect(await screen.findByRole("alert")).toHaveTextContent("boom");
    expect(screen.queryByText("No repositories yet")).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Retry" }));
    expect(await screen.findByText("repositories/site")).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("shows the empty state only once an empty list has loaded", async () => {
    let finish: (value: { data: never[] }) => void = () => {};
    mockList.mockReturnValue(new Promise((resolve) => { finish = resolve; }));
    renderPage();

    expect(screen.queryByText("No repositories yet")).not.toBeInTheDocument();
    finish({ data: [] });
    expect(await screen.findByText("No repositories yet")).toBeInTheDocument();
  });
});

describe("GitPage create form", () => {
  it("ties every label to its field and says which clone URLs are refused", async () => {
    renderPage();

    for (const label of ["Name", "Repository path", "Clone URL (optional)", "Branch (optional)", "Deploy path (optional)"]) {
      expect(screen.getByLabelText(label)).toBeInTheDocument();
    }
    expect(screen.getByText(/Only public https:\/\/ repositories can be cloned/)).toBeInTheDocument();
    expect(screen.getByRole("heading", { level: 2, name: "Git version control" })).toBeInTheDocument();
  });

  it("shows that a clone is running until it finishes", async () => {
    let finish: (value: { data: ReturnType<typeof repo> }) => void = () => {};
    mockCreate.mockReturnValue(new Promise((resolve) => { finish = resolve; }));
    const user = userEvent.setup();
    renderPage();

    await user.type(screen.getByLabelText("Name"), "blog");
    await user.type(screen.getByLabelText("Repository path"), "repositories/blog");
    await user.type(screen.getByLabelText("Clone URL (optional)"), "https://example.com/blog.git");
    await user.click(screen.getByRole("button", { name: "Create" }));

    expect(await screen.findByRole("button", { name: "Cloning..." })).toBeDisabled();
    finish({ data: repo("r9", "blog", "https://example.com/blog.git") });
    expect(await screen.findByRole("button", { name: "Create" })).toBeInTheDocument();
    expect(screen.getByText("repositories/blog")).toBeInTheDocument();
  });
});

describe("GitPage deploy", () => {
  it("asks for a deploy path when the repository has none and saves it", async () => {
    mockDeploy.mockResolvedValue({ data: { ...repo("r2", "site", "https://example.com/site.git"), deploy_path: "public_html" } });
    const user = userEvent.setup();
    renderPage();

    const row = (await screen.findByText("repositories/site")).closest("tr")!;
    await user.click(within(row).getByRole("button", { name: "Deploy" }));
    const dialog = await screen.findByRole("alertdialog");
    expect(dialog).toHaveTextContent("Deploy site?");
    expect(within(dialog).getByRole("button", { name: "Deploy" })).toBeDisabled();
    await user.type(within(dialog).getByLabelText("Deploy to"), "public_html");
    await user.click(within(dialog).getByRole("button", { name: "Deploy" }));

    await waitFor(() => expect(mockDeploy).toHaveBeenCalledExactlyOnceWith("r2", { deploy_path: "public_html" }));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(toast.success).toHaveBeenCalledWith("Repository deployed");
    expect(within(row).getByText("Deploys to public_html")).toBeInTheDocument();
  });

  it("names the target folder and deploys only after confirmation", async () => {
    const deployed = { ...repo("r5", "shop", ""), deploy_path: "public_html/shop" };
    mockList.mockResolvedValue({ data: [deployed] });
    mockDeploy.mockResolvedValue({ data: deployed });
    const user = userEvent.setup();
    renderPage();

    const row = (await screen.findByText("repositories/shop")).closest("tr")!;
    expect(within(row).getByText("Deploys to public_html/shop")).toBeInTheDocument();
    await user.click(within(row).getByRole("button", { name: "Deploy" }));
    const dialog = await screen.findByRole("alertdialog");
    expect(dialog).toHaveTextContent("public_html/shop");
    expect(dialog).toHaveTextContent("Files there with the same names are replaced.");
    expect(mockDeploy).not.toHaveBeenCalled();

    await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(mockDeploy).not.toHaveBeenCalled();

    await user.click(within(row).getByRole("button", { name: "Deploy" }));
    await user.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: "Deploy" }));
    await waitFor(() => expect(mockDeploy).toHaveBeenCalledExactlyOnceWith("r5", {}));
  });

  it("keeps the dialog open with the typed path when the deploy fails", async () => {
    mockDeploy.mockRejectedValue(new Error("Deploy path is not valid"));
    const user = userEvent.setup();
    renderPage();

    const row = (await screen.findByText("repositories/site")).closest("tr")!;
    await user.click(within(row).getByRole("button", { name: "Deploy" }));
    const dialog = await screen.findByRole("alertdialog");
    await user.type(within(dialog).getByLabelText("Deploy to"), "../etc");
    await user.click(within(dialog).getByRole("button", { name: "Deploy" }));

    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("Deploy path is not valid"));
    expect(within(dialog).getByLabelText("Deploy to")).toHaveValue("../etc");
    expect(within(dialog).getByRole("button", { name: "Deploy" })).toBeEnabled();
  });
});

describe("GitPage delete dialog", () => {
  it("stays open and busy until the repository is deleted", async () => {
    let finish: (value: object) => void = () => {};
    mockDelete.mockReturnValue(new Promise((resolve) => { finish = resolve; }));
    const user = userEvent.setup();
    renderPage();

    const row = (await screen.findByText("repositories/site")).closest("tr")!;
    await user.click(within(row).getByRole("button", { name: "Delete" }));
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Delete" }));

    expect(await within(dialog).findByRole("button", { name: "Deleting..." })).toBeDisabled();
    expect(within(dialog).getByRole("button", { name: "Cancel" })).toBeDisabled();
    finish({});
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(toast.success).toHaveBeenCalledWith("Repository deleted");
  });

  it("explains the icon-only delete button on hover", async () => {
    const user = userEvent.setup();
    renderPage();

    const row = (await screen.findByText("repositories/site")).closest("tr")!;
    await user.hover(within(row).getByRole("button", { name: "Delete" }));
    expect(await screen.findByRole("tooltip")).toHaveTextContent("Delete");
  });
});

describe("GitPage wording", () => {
  it("heads the table columns without the form's optional hints", async () => {
    renderPage();

    await screen.findByText("repositories/site");
    for (const name of ["Name", "Path", "Branch", "Last commit"]) {
      expect(screen.getByRole("columnheader", { name })).toBeInTheDocument();
    }
  });

  it("reads in Romanian", async () => {
    await i18n.changeLanguage("ro");
    try {
      renderPage();

      const row = (await screen.findByText("repositories/site")).closest("tr")!;
      expect(within(row).getByRole("button", { name: "Publicați" })).toBeInTheDocument();
      expect(screen.getByRole("heading", { level: 2, name: "Control de versiuni Git" })).toBeInTheDocument();
      expect(screen.getByLabelText("Calea depozitului")).toBeInTheDocument();
      expect(screen.getByRole("columnheader", { name: "Ramură" })).toBeInTheDocument();
      expect(screen.getAllByText("Clonat inițial prin git://")).toHaveLength(2);
      expect(screen.getByText("Clonați, actualizați și publicați depozite Git în contul dumneavoastră.")).toBeInTheDocument();
      expect(rawKeys()).toEqual([]);
    } finally {
      await i18n.changeLanguage("en");
    }
  });
});
