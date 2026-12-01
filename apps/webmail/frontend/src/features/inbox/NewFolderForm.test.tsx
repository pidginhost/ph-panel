// Tests for the new-folder form: name + parent selection, validation,
// and the inline error path.

import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";

import { NewFolderForm } from "./NewFolderForm";
import type { MailboxSummary } from "./useInboxQuery";

const folders: MailboxSummary[] = [
  { id: "mbox-work", name: "Work", role: "", unread: 0, total: 0 },
  { id: "mbox-proj", name: "Projects", role: "", unread: 0, total: 0 },
];

function setup(overrides: Partial<Parameters<typeof NewFolderForm>[0]> = {}) {
  const props = {
    folders,
    busy: false,
    onCreate: vi.fn().mockResolvedValue(undefined),
    onCancel: vi.fn(),
    ...overrides,
  };
  render(<NewFolderForm {...props} />);
  return props;
}

describe("NewFolderForm", () => {
  it("creates a top-level folder by default", async () => {
    const user = userEvent.setup();
    const props = setup();
    await user.type(
      screen.getByRole("textbox", { name: "Folder name" }),
      "Tax",
    );
    await user.click(screen.getByRole("button", { name: "Create" }));
    expect(props.onCreate).toHaveBeenCalledWith("Tax", "");
  });

  it("creates under the chosen parent", async () => {
    const user = userEvent.setup();
    const props = setup();
    await user.type(
      screen.getByRole("textbox", { name: "Folder name" }),
      "2026",
    );
    await user.selectOptions(
      screen.getByRole("combobox", { name: "Parent folder" }),
      "mbox-work",
    );
    await user.click(screen.getByRole("button", { name: "Create" }));
    expect(props.onCreate).toHaveBeenCalledWith("2026", "mbox-work");
  });

  it("seeds the parent from initialParentId", async () => {
    const user = userEvent.setup();
    const props = setup({ initialParentId: "mbox-proj" });
    await user.type(screen.getByRole("textbox", { name: "Folder name" }), "Q1");
    await user.click(screen.getByRole("button", { name: "Create" }));
    expect(props.onCreate).toHaveBeenCalledWith("Q1", "mbox-proj");
  });

  it("updates the selected parent when the seed changes", async () => {
    const user = userEvent.setup();
    const props = {
      folders,
      busy: false,
      initialParentId: "mbox-work",
      onCreate: vi.fn().mockResolvedValue(undefined),
      onCancel: vi.fn(),
    };
    const { rerender } = render(<NewFolderForm {...props} />);
    rerender(<NewFolderForm {...props} initialParentId="mbox-proj" />);
    await user.type(screen.getByRole("textbox", { name: "Folder name" }), "Q2");
    await user.click(screen.getByRole("button", { name: "Create" }));
    expect(props.onCreate).toHaveBeenCalledWith("Q2", "mbox-proj");
  });

  it("blocks an empty name without calling onCreate", async () => {
    const user = userEvent.setup();
    const props = setup();
    await user.click(screen.getByRole("button", { name: "Create" }));
    expect(props.onCreate).not.toHaveBeenCalled();
    expect(screen.getByRole("alert")).toHaveTextContent(/enter a folder name/i);
  });

  it("surfaces a rejected create inline", async () => {
    const user = userEvent.setup();
    setup({ onCreate: vi.fn().mockRejectedValue(new Error("over quota")) });
    await user.type(screen.getByRole("textbox", { name: "Folder name" }), "X");
    await user.click(screen.getByRole("button", { name: "Create" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("over quota");
  });
});
