import type { MouseEvent, ReactNode } from "react";
import { act, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, expect, it, vi } from "vitest";
import { toast } from "sonner";
import type { EmailAccount } from "@phpanel/core-shared/lib/types";

const api = vi.hoisted(() => ({ importMailbox: vi.fn(), exportMailbox: vi.fn() }));

vi.mock("../../lib/api/account", () => ({ emailAccounts: api }));
vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }));
// The real confirmation animates out after it closes, which jsdom does not
// run. This stand-in stays mounted, so the test sees what a closing one shows.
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
    AlertDialogTitle: Box,
    AlertDialogDescription: Box,
    AlertDialogCancel: Closer,
    AlertDialogAction: Closer,
  };
});

import { MailboxBackupPanel } from "./MailboxBackupPanel";

const mailbox = { id: "m1", domain_id: "d1", local_part: "info", quota_mb: 500, used_mb: 4 } as EmailAccount;
const onChanged = vi.fn();

async function chooseArchive(user: ReturnType<typeof userEvent.setup>) {
  render(<MailboxBackupPanel mailbox={mailbox} address="info@first.test" onChanged={onChanged} />);
  const file = new File(["archive"], "info.maildir.tar.gz", { type: "application/gzip" });
  await user.upload(screen.getByLabelText("Import mailbox"), file);
  return { confirm: screen.getByTestId("confirm"), file };
}

beforeEach(() => {
  vi.clearAllMocks();
});

it("keeps the import confirmation open while the archive uploads, then keeps naming the file while it closes", async () => {
  const user = userEvent.setup();
  let finish!: (value: { data: { message: string } }) => void;
  api.importMailbox.mockReturnValue(new Promise((resolve) => { finish = resolve; }));
  const { confirm, file } = await chooseArchive(user);
  expect(confirm).toHaveAttribute("data-open", "true");
  expect(confirm).toHaveTextContent("info.maildir.tar.gz");

  await user.click(within(confirm).getByRole("button", { name: "Import" }));
  expect(api.importMailbox).toHaveBeenCalledWith("m1", file);
  expect(confirm).toHaveAttribute("data-open", "true");
  expect(within(confirm).getByRole("button", { name: "Importing..." })).toBeDisabled();
  expect(within(confirm).getByRole("button", { name: "Cancel" })).toBeDisabled();

  await act(async () => { finish({ data: { message: "Imported 12 messages" } }); });
  expect(confirm).toHaveAttribute("data-open", "false");
  expect(confirm).toHaveTextContent("info.maildir.tar.gz");
  // The server's own message is English only, so the panel's wording is shown.
  expect(toast.success).toHaveBeenCalledWith("Mailbox imported");
  expect(onChanged).toHaveBeenCalledTimes(1);
});

it("leaves the import confirmation open after a failure so it can be tried again", async () => {
  const user = userEvent.setup();
  api.importMailbox.mockRejectedValueOnce(new Error("The archive is damaged")).mockResolvedValueOnce({ data: { message: "" } });
  const { confirm } = await chooseArchive(user);
  await user.click(within(confirm).getByRole("button", { name: "Import" }));
  expect(toast.error).toHaveBeenCalledWith("The archive is damaged");
  expect(confirm).toHaveAttribute("data-open", "true");
  expect(onChanged).not.toHaveBeenCalled();

  await user.click(within(confirm).getByRole("button", { name: "Import" }));
  expect(api.importMailbox).toHaveBeenCalledTimes(2);
  expect(confirm).toHaveAttribute("data-open", "false");
  expect(onChanged).toHaveBeenCalledTimes(1);
});

it("asks again for the next archive after a cancelled import", async () => {
  const user = userEvent.setup();
  const { confirm } = await chooseArchive(user);
  await user.click(within(confirm).getByRole("button", { name: "Cancel" }));
  expect(confirm).toHaveAttribute("data-open", "false");
  expect(api.importMailbox).not.toHaveBeenCalled();

  const other = new File(["other"], "other.tar.gz", { type: "application/gzip" });
  await user.upload(screen.getByLabelText("Import mailbox"), other);
  expect(confirm).toHaveAttribute("data-open", "true");
  expect(confirm).toHaveTextContent("other.tar.gz");
});
