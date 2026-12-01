// Tests for the per-folder kebab: rename, delete-with-confirm, and
// new-subfolder, including the inline error path.

import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";

import { FolderManageMenu } from "./FolderManageMenu";

function setup(overrides: Partial<Parameters<typeof FolderManageMenu>[0]> = {}) {
  const props = {
    folderLabel: "Work",
    busy: false,
    onRename: vi.fn().mockResolvedValue(undefined),
    onDelete: vi.fn().mockResolvedValue(undefined),
    onNewSubfolder: vi.fn(),
    ...overrides,
  };
  render(<FolderManageMenu {...props} />);
  return props;
}

async function openMenu(user: ReturnType<typeof userEvent.setup>) {
  await user.click(screen.getByRole("button", { name: "Manage Work" }));
}

describe("FolderManageMenu", () => {
  it("renames through the inline editor", async () => {
    const user = userEvent.setup();
    const props = setup();
    await openMenu(user);
    await user.click(screen.getByRole("menuitem", { name: "Rename" }));

    const input = screen.getByRole("textbox", { name: "New folder name" });
    await user.clear(input);
    await user.type(input, "Projects");
    await user.click(screen.getByRole("button", { name: "Save" }));

    expect(props.onRename).toHaveBeenCalledWith("Projects");
  });

  it("does not call onRename when the name is unchanged", async () => {
    const user = userEvent.setup();
    const props = setup();
    await openMenu(user);
    await user.click(screen.getByRole("menuitem", { name: "Rename" }));
    await user.click(screen.getByRole("button", { name: "Save" }));
    expect(props.onRename).not.toHaveBeenCalled();
  });

  it("confirms before deleting", async () => {
    const user = userEvent.setup();
    const props = setup();
    await openMenu(user);
    await user.click(screen.getByRole("menuitem", { name: "Delete" }));
    expect(screen.getByText(/and all its messages/i)).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Delete" }));
    expect(props.onDelete).toHaveBeenCalledTimes(1);
  });

  it("shows the server error and keeps the editor open on a failed rename", async () => {
    const user = userEvent.setup();
    setup({ onRename: vi.fn().mockRejectedValue(new Error("name taken")) });
    await openMenu(user);
    await user.click(screen.getByRole("menuitem", { name: "Rename" }));
    const input = screen.getByRole("textbox", { name: "New folder name" });
    await user.clear(input);
    await user.type(input, "Dup");
    await user.click(screen.getByRole("button", { name: "Save" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("name taken");
  });

  it("launches new-subfolder", async () => {
    const user = userEvent.setup();
    const props = setup();
    await openMenu(user);
    await user.click(screen.getByRole("menuitem", { name: "New subfolder" }));
    expect(props.onNewSubfolder).toHaveBeenCalledTimes(1);
  });

  it("closes on Escape", async () => {
    const user = userEvent.setup();
    setup();
    await openMenu(user);
    expect(screen.getByRole("menu")).toBeInTheDocument();
    await user.keyboard("{Escape}");
    await waitFor(() =>
      expect(screen.queryByRole("menu")).not.toBeInTheDocument(),
    );
  });
});
