// Tests for the bulk action bar: Archive / Delete / Move-to menu.

import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";

import { SelectionActions } from "./SelectionActions";
import type { MailboxSummary } from "./useInboxQuery";

function mbox(
  id: string,
  role: string,
  name = id,
): MailboxSummary {
  return { id, name, role, unread: 0, total: 0 };
}

const folders: MailboxSummary[] = [
  mbox("mbox-inbox", "inbox", "INBOX"),
  mbox("mbox-archive", "archive", "Archive"),
  mbox("mbox-work", "", "Work"),
];

function setup(overrides: Partial<Parameters<typeof SelectionActions>[0]> = {}) {
  const props = {
    selectedCount: 2,
    allSelected: false,
    onToggleAll: vi.fn(),
    onClear: vi.fn(),
    folders,
    currentMailboxId: "mbox-inbox",
    busy: false,
    onDelete: vi.fn(),
    onArchive: vi.fn(),
    onMove: vi.fn(),
    ...overrides,
  };
  render(<SelectionActions {...props} />);
  return props;
}

describe("SelectionActions", () => {
  it("fires delete and archive", async () => {
    const user = userEvent.setup();
    const props = setup();
    await user.click(screen.getByRole("button", { name: "Delete" }));
    await user.click(screen.getByRole("button", { name: "Archive" }));
    expect(props.onDelete).toHaveBeenCalledTimes(1);
    expect(props.onArchive).toHaveBeenCalledTimes(1);
  });

  it("opens the move menu and moves to the chosen folder, excluding the current one", async () => {
    const user = userEvent.setup();
    const props = setup();
    await user.click(screen.getByRole("button", { name: "Move to folder" }));
    // The current mailbox must not appear as a move target.
    expect(
      screen.queryByRole("menuitem", { name: "Inbox" }),
    ).not.toBeInTheDocument();
    await user.click(screen.getByRole("menuitem", { name: "Work" }));
    expect(props.onMove).toHaveBeenCalledWith("mbox-work");
  });

  it("hides Archive when no archive folder exists", () => {
    setup({ folders: [mbox("mbox-inbox", "inbox"), mbox("mbox-work", "")] });
    expect(
      screen.queryByRole("button", { name: "Archive" }),
    ).not.toBeInTheDocument();
  });

  it("disables actions while busy", () => {
    setup({ busy: true });
    expect(screen.getByRole("button", { name: "Delete" })).toBeDisabled();
    expect(
      screen.getByRole("button", { name: "Move to folder" }),
    ).toBeDisabled();
  });

  it("disables Move when there is no other folder to move to", () => {
    setup({ folders: [mbox("mbox-inbox", "inbox")] });
    expect(
      screen.getByRole("button", { name: "Move to folder" }),
    ).toBeDisabled();
  });

  it("closes the move menu on Escape", async () => {
    const user = userEvent.setup();
    setup();
    await user.click(screen.getByRole("button", { name: "Move to folder" }));
    expect(screen.getByRole("menu")).toBeInTheDocument();
    await user.keyboard("{Escape}");
    await waitFor(() =>
      expect(screen.queryByRole("menu")).not.toBeInTheDocument(),
    );
  });
});
