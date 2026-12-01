import type { MouseEvent, ReactNode } from "react";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, expect, it, vi } from "vitest";
import { toast } from "sonner";
import type { EmailAccount } from "@phpanel/core-shared/lib/types";

const api = vi.hoisted(() => ({ usage: vi.fn(), cleanup: vi.fn() }));

vi.mock("../../lib/api/account", () => ({ emailAccounts: api }));
vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }));
// The real dialog animates out after it closes, which jsdom does not run.
// This stand-in stays mounted, so the test sees what a closing dialog shows.
vi.mock("@phpanel/ui/components/alert-dialog", async () => {
  const { createContext, useContext } = await import("react");
  const Close = createContext<() => void>(() => {});
  function Box({ children }: { children?: ReactNode }) {
    return <div>{children}</div>;
  }
  function AlertDialog({ open, onOpenChange, children }: { open: boolean; onOpenChange: (open: boolean) => void; children?: ReactNode }) {
    return (
      <Close.Provider value={() => onOpenChange(false)}>
        <div data-testid="confirm" data-open={String(open)}>{children}</div>
      </Close.Provider>
    );
  }
  function AlertDialogTitle({ children }: { children?: ReactNode }) {
    return <h2>{children}</h2>;
  }
  // Like the real cancel and action: a click closes unless the handler prevents it.
  function Closer({ children, disabled, onClick }: { children?: ReactNode; disabled?: boolean; onClick?: (event: MouseEvent<HTMLButtonElement>) => void }) {
    const close = useContext(Close);
    return (
      <button type="button" disabled={disabled} onClick={(event) => { onClick?.(event); if (!event.defaultPrevented) close(); }}>
        {children}
      </button>
    );
  }
  return {
    AlertDialog,
    AlertDialogContent: Box,
    AlertDialogHeader: Box,
    AlertDialogFooter: Box,
    AlertDialogDescription: Box,
    AlertDialogTitle,
    AlertDialogCancel: Closer,
    AlertDialogAction: Closer,
  };
});

import { MailboxStoragePanel } from "./MailboxStoragePanel";

const mailbox = { id: "m1", domain_id: "d1", local_part: "info", quota_mb: 500, used_mb: 4 } as EmailAccount;
const usage = {
  total_bytes: 3 * 1024 * 1024,
  total_messages: 9,
  folders: [{ folder: "Inbox", display_name: "Inbox", bytes: 3 * 1024 * 1024, messages: 9 }],
};

beforeEach(() => {
  vi.clearAllMocks();
  api.usage.mockResolvedValue({ data: usage });
  api.cleanup.mockResolvedValue({ data: { message: "Removed 4 messages", removed_messages: 4, usage } });
});

function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (reason: Error) => void;
  const promise = new Promise<T>((res, rej) => { resolve = res; reject = rej; });
  return { promise, resolve, reject };
}

it("keeps the confirmation open until the cleanup ends, then keeps naming the folder and age while it closes", async () => {
  const user = userEvent.setup();
  const request = deferred<{ data: { message: string; removed_messages: number; usage: typeof usage } }>();
  api.cleanup.mockReturnValue(request.promise);
  render(<MailboxStoragePanel mailbox={mailbox} onChanged={vi.fn()} />);
  const inbox = await screen.findByRole("listitem", { name: "Inbox" });
  await user.click(within(inbox).getByRole("button", { name: "Delete older than 30 days" }));
  const confirm = screen.getByTestId("confirm");
  expect(confirm).toHaveAttribute("data-open", "true");
  expect(within(confirm).getByRole("heading")).toHaveTextContent("Delete messages older than 30 days from Inbox?");

  await user.click(within(confirm).getByRole("button", { name: "Delete messages" }));
  expect(api.cleanup).toHaveBeenCalledWith("m1", { action: "delete_older_than", folder: "Inbox", older_than_days: 30 });
  expect(confirm).toHaveAttribute("data-open", "true");
  expect(within(confirm).getByRole("button", { name: "Deleting..." })).toBeDisabled();
  expect(within(confirm).getByRole("button", { name: "Cancel" })).toBeDisabled();

  await act(async () => { request.resolve({ data: { message: "Removed 4 messages", removed_messages: 4, usage } }); });
  expect(confirm).toHaveAttribute("data-open", "false");
  expect(within(confirm).getByRole("heading")).toHaveTextContent("Delete messages older than 30 days from Inbox?");
  // The server's own message is English only, so the count is put in the panel's wording.
  expect(toast.success).toHaveBeenCalledWith("4 messages deleted");
});

it("counts one deleted message in the singular", async () => {
  const user = userEvent.setup();
  api.cleanup.mockResolvedValue({ data: { message: "Removed 1 messages", removed_messages: 1, usage } });
  render(<MailboxStoragePanel mailbox={mailbox} onChanged={vi.fn()} />);
  const inbox = await screen.findByRole("listitem", { name: "Inbox" });
  await user.click(within(inbox).getByRole("button", { name: "Delete older than 30 days" }));
  await user.click(within(screen.getByTestId("confirm")).getByRole("button", { name: "Delete messages" }));
  await waitFor(() => expect(toast.success).toHaveBeenCalledWith("1 message deleted"));
});

it("leaves the confirmation open after a failed cleanup so it can be tried again", async () => {
  const user = userEvent.setup();
  api.cleanup.mockRejectedValueOnce(new Error("Mailbox is locked")).mockResolvedValueOnce({ data: { message: "", usage } });
  render(<MailboxStoragePanel mailbox={mailbox} onChanged={vi.fn()} />);
  const inbox = await screen.findByRole("listitem", { name: "Inbox" });
  await user.click(within(inbox).getByRole("button", { name: "Delete older than 30 days" }));
  const confirm = screen.getByTestId("confirm");
  await user.click(within(confirm).getByRole("button", { name: "Delete messages" }));
  await waitFor(() => expect(toast.error).toHaveBeenCalledWith("Mailbox is locked"));
  expect(confirm).toHaveAttribute("data-open", "true");

  await user.click(within(confirm).getByRole("button", { name: "Delete messages" }));
  await waitFor(() => expect(confirm).toHaveAttribute("data-open", "false"));
  expect(api.cleanup).toHaveBeenCalledTimes(2);
});

it("runs one cleanup when the confirm button is clicked twice", async () => {
  const user = userEvent.setup();
  api.cleanup.mockReturnValue(new Promise(() => {}));
  render(<MailboxStoragePanel mailbox={mailbox} onChanged={vi.fn()} />);
  const inbox = await screen.findByRole("listitem", { name: "Inbox" });
  await user.click(within(inbox).getByRole("button", { name: "Delete older than 30 days" }));
  const confirm = screen.getByTestId("confirm");
  await user.click(within(confirm).getByRole("button", { name: "Delete messages" }));
  await user.click(within(confirm).getByRole("button", { name: "Deleting..." }));
  expect(api.cleanup).toHaveBeenCalledTimes(1);
});
